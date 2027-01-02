package ticketsync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/humanize"
)

// ErrBusy reports that a poll for the connection is already running.
var ErrBusy = errors.New("ticketsync: poll already running")

// PollResult summarizes a manual or scheduled poll.
type PollResult struct {
	Checked  int `json:"checked"`
	Imported int `json:"imported"`
	Updated  int `json:"updated"`
	Comments int `json:"comments"`
	Files    int `json:"files"`
	Skipped  int `json:"skipped"`
	Failed   int `json:"failed"`
}

// pushEvent pushes a single ticket event (or creates the remote ticket if
// not yet linked). Returns action, remoteID, excerpt ("skipped" if no-op).
func (s *Service) pushEvent(ctx context.Context, conn Connector, cc ClientContext, ticketID int64, ev integrations.Event) (string, string, string, error) {
	c := cc.Connection
	if s.o.Tickets == nil {
		return "push", "", "", errors.New("tickets bridge not configured")
	}
	t, err := s.o.Tickets.Find(ctx, ticketID)
	if err != nil {
		return "push", "", "", err
	}
	if t == nil {
		return "push", "", "skipped", nil
	}

	link, err := linkByTicket(ctx, s.o.DB, c.ID, ticketID)
	if err != nil {
		return "push", "", "", err
	}

	// Ensure a remote ticket exists before pushing updates/comments/attachments.
	if link == nil {
		created, err := s.createRemoteTicket(ctx, conn, cc, t, SourceEvent)
		if err != nil {
			return "create_ticket", "", "", err
		}
		link = created
		if err := s.pushFiles(ctx, conn, cc, t, link, 0, SourceEvent); err != nil {
			return "attachment", link.RemoteID, "", err
		}
		if ev.Type == integrations.TicketCreated {
			return "create_ticket", link.RemoteID, "created " + link.RemoteID, nil
		}
	}

	if link.RemoteGone {
		return "push", link.RemoteID, "skipped", nil
	}
	action, remoteID, excerpt, err := s.pushToLink(ctx, conn, cc, t, link, ev)
	if err != nil && s.goneRemotely(ctx, conn, cc, link, err) {
		return action, remoteID, "skipped", nil
	}
	return action, remoteID, excerpt, err
}

// goneRemotely reports whether a push failed because the external ticket was
// deleted, and notes that on the link. It is a matter of this ticket, not a
// failure of the connection.
func (s *Service) goneRemotely(ctx context.Context, conn Connector, cc ClientContext, link *Link, err error) bool {
	var perm *ErrPermanent
	if !errors.As(err, &perm) || perm.Status != http.StatusNotFound {
		return false
	}
	if _, err := conn.FetchTicket(ctx, cc, link.RemoteID); !errors.Is(err, ErrRemoteGone) {
		return false
	}
	s.markGone(ctx, link)
	return true
}

func (s *Service) markGone(ctx context.Context, link *Link) {
	ctx = context.WithoutCancel(ctx)
	link.RemoteGone = true
	if _, err := s.o.DB.Exec(ctx, `UPDATE ticketsync_links SET remote_gone = 1, updated_ms = ? WHERE id = ?`, s.o.Now().UnixMilli(), link.ID); err != nil {
		s.logError("Noting a deleted external ticket:", err)
	}
	s.recordLog(ctx, link.ConnectionID, DirIn, SourceEvent, "gone", max(link.TicketID, 0), link.RemoteID, OutcomeSkipped, "deleted in the external system")
}

// pushToLink pushes an event to the external ticket it belongs to.
func (s *Service) pushToLink(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, link *Link, ev integrations.Event) (string, string, string, error) {
	c, ticketID := cc.Connection, t.ID
	switch ev.Type {
	case integrations.TicketCreated:
		// A retry after the ticket went through and a file didn't
		if err := s.pushFiles(ctx, conn, cc, t, link, 0, SourceEvent); err != nil {
			return "attachment", link.RemoteID, "", err
		}
		s.recordLog(ctx, c.ID, DirOut, SourceEvent, "create_ticket", ticketID, link.RemoteID, OutcomeSkipped, "already linked")
		return "create_ticket", link.RemoteID, "skipped", nil

	case integrations.TicketCommented:
		return s.pushComment(ctx, conn, cc, t, link, ev)

	case integrations.TicketChanged, integrations.TicketClosed:
		changed := eventChanged(ev)
		if containsString(changed, "attachments") {
			attMap, _ := ev.Data["attachment"].(map[string]any)
			attID := parseAnyInt64(attMap["id"])
			if attID > 0 {
				action, excerpt, err := s.pushAttachment(ctx, conn, cc, t, link, attID, SourceEvent)
				if err != nil || len(changed) == 1 {
					return action, link.RemoteID, excerpt, err
				}
			}
		}
		return s.pushTicketUpdate(ctx, conn, cc, t, link, changed)
	}
	return "push", link.RemoteID, "skipped", nil
}

// SyncTicket explicitly creates or pushes a single NeoDesk ticket to the
// given connection.
func (s *Service) SyncTicket(ctx context.Context, connID string, ticketID int64) (*ExternalLink, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return nil, Invalid("kind", "Unknown connector: "+c.Kind)
	}
	cc, err := s.clientContext(c)
	if err != nil {
		return nil, err
	}
	if s.o.Tickets == nil {
		return nil, errors.New("tickets bridge not configured")
	}
	unlock := s.lockKey("ticket:" + c.ID + ":" + strconv.FormatInt(ticketID, 10))
	defer unlock()

	t, err := s.o.Tickets.Find(ctx, ticketID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, ErrNotFound
	}
	if s.o.Queue != nil {
		fits, err := s.o.Queue.TicketInScope(ctx, c.ScopeType, c.ScopeID, t.DeviceID)
		if err != nil {
			return nil, err
		}
		if !fits {
			return nil, Invalid("ticket", "The ticket is outside the connection's scope.")
		}
	}
	link, err := linkByTicket(ctx, s.o.DB, c.ID, ticketID)
	if err != nil {
		return nil, err
	}
	if link != nil && link.RemoteGone {
		// Asked for by hand: a new external ticket in the place of the deleted one
		if err := deleteLink(ctx, s.o.DB, link); err != nil {
			return nil, err
		}
		link = nil
	}
	if link == nil {
		link, err = s.createRemoteTicket(ctx, conn, cc, t, SourceManual)
		if err != nil {
			s.noteOutcome(ctx, c.ID, false, err.Error(), disableReasonOf(err))
			s.recordLog(ctx, c.ID, DirOut, SourceManual, "create_ticket", ticketID, "", OutcomeFailed, err.Error())
			return nil, err
		}
		if err := s.pushFiles(ctx, conn, cc, t, link, 0, SourceManual); err != nil {
			s.noteOutcome(ctx, c.ID, false, err.Error(), disableReasonOf(err))
			s.recordLog(ctx, c.ID, DirOut, SourceManual, "attachment", ticketID, link.RemoteID, OutcomeFailed, err.Error())
			return nil, err
		}
	} else {
		if _, _, _, err := s.pushTicketUpdate(ctx, conn, cc, t, link, []string{"title", "status", "priority", "assigned_to"}); err != nil {
			s.noteOutcome(ctx, c.ID, false, err.Error(), disableReasonOf(err))
			s.recordLog(ctx, c.ID, DirOut, SourceManual, "update_ticket", ticketID, link.RemoteID, OutcomeFailed, err.Error())
			return nil, err
		}
	}
	s.noteOutcome(ctx, c.ID, true, "", "")
	return &ExternalLink{
		ConnectionID:   c.ID,
		ConnectionName: c.Name,
		Kind:           c.Kind,
		RemoteID:       link.RemoteID,
		RemoteNumber:   link.RemoteNumber,
		RemoteURL:      link.RemoteURL,
	}, nil
}

func disableReasonOf(err error) string {
	var perm *ErrPermanent
	if errors.As(err, &perm) && perm.Disable {
		return "gone"
	}
	return ""
}

func (s *Service) createRemoteTicket(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, source string) (*Link, error) {
	c := cc.Connection
	localURL := ""
	if base := strings.TrimSuffix(s.o.BaseURL(), "/"); base != "" {
		localURL = base + integrations.TicketLink(strconv.FormatInt(t.ID, 10))
	}
	req := CreateTicketRequest{
		LocalID:        t.ID,
		LocalURL:       localURL,
		Title:          t.Title,
		Description:    t.Description,
		Status:         c.Mapping.RemoteStatus(t.Status),
		Priority:       c.Mapping.RemotePriority(t.Priority),
		Category:       t.Category,
		DeviceID:       t.DeviceID,
		DeviceName:     t.DeviceName,
		Reporter:       t.Reporter,
		RequesterEmail: t.RequesterEmail,
		Creator:        t.CreatedBy,
		AssignedTo:     t.AssignedTo,
	}
	if req.Creator != "" && !strings.HasPrefix(req.Creator, "agent:") && !strings.HasPrefix(req.Creator, "mail:") && !strings.HasPrefix(req.Creator, "alert #") {
		if email, err := s.o.Tickets.UserEmail(ctx, req.Creator); err == nil {
			req.CreatorEmail = email
		}
	}
	if t.AssignedTo != "" {
		req.AssigneeEmail = s.resolveRemoteAssignee(ctx, c, t.AssignedTo)
	}
	files, err := s.filesFor(ctx, c, t.ID, 0)
	if err != nil {
		return nil, err
	}
	req.Attachments = files

	maybeSent, err := begin(ctx, s.o.DB, c.ID, pendingTicket, t.ID, t.ID, conn.TicketText(req), s.o.Now())
	if err != nil {
		return nil, err
	}
	var rt RemoteTicket
	if maybeSent {
		var found *RemoteTicket
		if found, err = conn.FindTicket(ctx, cc, req); found != nil {
			rt = *found
		}
	}
	if err == nil && rt.RemoteID == "" {
		rt, err = conn.CreateTicket(ctx, cc, req)
	}
	if err != nil {
		end(ctx, s.o.DB, c.ID, pendingTicket, t.ID, err)
		return nil, err
	}
	now := s.o.Now().UnixMilli()
	link := &Link{
		ID:                 "tlk_" + uuid.NewString(),
		ConnectionID:       c.ID,
		TicketID:           t.ID,
		RemoteID:           rt.RemoteID,
		RemoteNumber:       rt.RemoteNumber,
		RemoteURL:          rt.RemoteURL,
		LastRemoteState:    rt.State,
		LastRemotePriority: rt.Priority,
		LastRemoteOwner:    rt.Owner,
		LastRemoteTitle:    rt.Title,
		CreatedMS:          now,
		UpdatedMS:          now,
	}
	if link.RemoteURL == "" {
		link.RemoteURL = conn.TicketURL(c, link.RemoteID)
	}
	if err := insertLink(context.WithoutCancel(ctx), s.o.DB, link); err != nil {
		end(ctx, s.o.DB, c.ID, pendingTicket, t.ID, errUnnoted)
		return nil, err
	}
	if rt.InitialRemoteCommentID != "" {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, 0, rt.InitialRemoteCommentID, DirOut, now)
	}
	s.noteSent(ctx, c.ID, t.ID, req.Attachments, rt.Attachments, rt.InitialRemoteCommentID)
	end(ctx, s.o.DB, c.ID, pendingTicket, t.ID, nil)
	s.recordLog(ctx, c.ID, DirOut, source, "create_ticket", t.ID, link.RemoteID, OutcomeOK, "linked to #"+link.RemoteNumber)
	return link, nil
}

// noteSent notes the files that went with an article. One whose ID over there
// isn't known is noted all the same, or it would go again.
func (s *Service) noteSent(ctx context.Context, connID string, ticketID int64, files []AttachmentData, refs []SyncedAttachmentRef, articleID string) {
	ids := map[int64]string{}
	for _, ref := range refs {
		ids[ref.LocalID] = ref.RemoteID
	}
	for _, f := range files {
		id := ids[f.LocalID]
		if id == "" {
			id = "article:" + articleID + ":" + strconv.FormatInt(f.LocalID, 10)
		}
		if err := recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, connID, ticketID, f.LocalID, id, DirOut, s.o.Now().UnixMilli()); err != nil {
			s.logError("Noting a sent file:", err)
		}
	}
}

// errUnnoted ends an attempt that went through and couldn't be noted: the next
// one has to look.
var errUnnoted = errors.New("sent, but not noted")

// filesOf are the files of a comment, or with commentID 0 of the ticket itself:
// as many as go to the external system together (MaxDeliveryFiles), and the
// others.
func (s *Service) filesOf(ctx context.Context, ticketID, commentID int64) (files, over []LocalAttachmentMeta, err error) {
	metas, err := s.o.Tickets.TicketAttachments(ctx, ticketID)
	if err != nil {
		return nil, nil, err
	}
	var total int64
	for _, m := range metas {
		switch {
		case m.CommentID != commentID:
		case total+m.SizeBytes > MaxDeliveryFiles:
			over = append(over, m)
		default:
			total += m.SizeBytes
			files = append(files, m)
		}
	}
	return files, over, nil
}

// filesFor reads the files of a comment, or with commentID 0 the public ones of
// the ticket itself, that aren't sent yet: as many as fit into one request of
// MaxAttachmentSize. The others follow one by one (pushFiles).
func (s *Service) filesFor(ctx context.Context, c *Connection, ticketID, commentID int64) ([]AttachmentData, error) {
	if !settingBool(c.Settings, "sync_attachments", true) {
		return nil, nil
	}
	metas, _, err := s.filesOf(ctx, ticketID, commentID)
	if err != nil {
		return nil, err
	}
	var out []AttachmentData
	var total int64
	for _, m := range metas {
		if commentID == 0 && m.Internal || total+m.SizeBytes > MaxAttachmentSize {
			continue
		}
		if already, err := hasLocalAttachment(ctx, s.o.DB, c.ID, m.ID); err != nil {
			return nil, err
		} else if already {
			continue
		}
		att, err := s.o.Tickets.ReadAttachment(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		if att == nil || len(att.Data) == 0 || total+int64(len(att.Data)) > MaxAttachmentSize {
			continue
		}
		total += int64(len(att.Data))
		out = append(out, AttachmentData{LocalID: m.ID, Name: att.Filename, Type: att.Mimetype, Data: att.Data})
	}
	return out, nil
}

// findArticle looks for an article with this text that the ledger doesn't know,
// after an attempt without a clear answer.
func (s *Service) findArticle(ctx context.Context, conn Connector, cc ClientContext, remoteID, text string, files []AttachmentData) (*RemoteComment, error) {
	ch, err := conn.FetchTicket(ctx, cc, remoteID)
	if errors.Is(err, ErrRemoteGone) {
		return nil, nil // the request that follows says so
	}
	if err != nil {
		return nil, err
	}
	want := textHash(text)
	for _, cm := range ch.Comments {
		if textHash(cm.Body) != want {
			continue
		}
		if _, _, seen, err := remoteComment(ctx, s.o.DB, cc.Connection.ID, cm.RemoteCommentID); err != nil {
			return nil, err
		} else if seen {
			continue
		}
		out := &RemoteComment{RemoteCommentID: cm.RemoteCommentID}
		for i, a := range cm.Attachments {
			if i < len(files) {
				out.Attachments = append(out.Attachments, SyncedAttachmentRef{LocalID: files[i].LocalID, RemoteID: a.RemoteID})
			}
		}
		return out, nil
	}
	return nil, nil
}

func (s *Service) pushTicketUpdate(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, link *Link, changed []string) (string, string, string, error) {
	c := cc.Connection
	wants := func(field string) bool {
		return len(changed) == 0 || containsString(changed, field)
	}
	var req UpdateTicketRequest
	anyChange := false

	if wants("status") {
		remoteState := c.Mapping.RemoteStatus(t.Status)
		if remoteState != "" && !strings.EqualFold(remoteState, link.LastRemoteState) {
			req.Status = &remoteState
			anyChange = true
		}
	}
	if wants("priority") {
		remotePrio := c.Mapping.RemotePriority(t.Priority)
		if remotePrio != "" && !strings.EqualFold(remotePrio, link.LastRemotePriority) {
			req.Priority = &remotePrio
			anyChange = true
		}
	}
	if wants("title") {
		if t.Title != "" && t.Title != link.LastRemoteTitle {
			title := t.Title
			req.Title = &title
			anyChange = true
		}
	}
	if wants("assigned_to") {
		if t.AssignedTo == "" {
			if link.LastRemoteOwner != "" {
				empty := ""
				req.AssignedTo = &empty
				anyChange = true
			}
		} else {
			ext := s.resolveRemoteAssignee(ctx, c, t.AssignedTo)
			if ext != "" && !strings.EqualFold(ext, link.LastRemoteOwner) {
				user := t.AssignedTo
				req.AssignedTo = &user
				req.AssigneeEmail = ext
				anyChange = true
			}
		}
	}

	if !anyChange {
		s.recordLog(ctx, c.ID, DirOut, SourceEvent, "update_ticket", t.ID, link.RemoteID, OutcomeSkipped, "no mapped changes")
		return "update_ticket", link.RemoteID, "skipped", nil
	}

	state, err := conn.UpdateTicket(ctx, cc, link.RemoteID, req)
	if err != nil {
		return "update_ticket", link.RemoteID, "", err
	}
	if state.State != "" {
		link.LastRemoteState = state.State
	} else if req.Status != nil {
		link.LastRemoteState = *req.Status
	}
	if state.Priority != "" {
		link.LastRemotePriority = state.Priority
	} else if req.Priority != nil {
		link.LastRemotePriority = *req.Priority
	}
	if req.AssignedTo != nil {
		switch {
		case *req.AssignedTo == "":
			link.LastRemoteOwner = ""
		case state.Owner != "":
			link.LastRemoteOwner = state.Owner
		default:
			// The owner over there stayed: noting the one asked for would make
			// the next read look like somebody unassigned the ticket
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, "update_ticket", t.ID, link.RemoteID, OutcomeSkipped, "no agent for "+req.AssigneeEmail)
		}
	}
	if state.Title != "" {
		link.LastRemoteTitle = state.Title
	} else if req.Title != nil {
		link.LastRemoteTitle = *req.Title
	}
	// The time of this state, for deliveries that are older. What others wrote
	// up to then isn't read yet.
	if state.UpdatedAt != "" && !link.newerThan(state.UpdatedAt, s.o.Now()) {
		link.RemoteUpdatedAt = unread + state.UpdatedAt
	}
	link.UpdatedMS = s.o.Now().UnixMilli()
	if err := updateLinkState(context.WithoutCancel(ctx), s.o.DB, link); err != nil {
		return "update_ticket", link.RemoteID, "", err
	}
	s.recordLog(ctx, c.ID, DirOut, SourceEvent, "update_ticket", t.ID, link.RemoteID, OutcomeOK, "updated remote ticket")
	return "update_ticket", link.RemoteID, "updated " + link.RemoteID, nil
}

func (s *Service) pushComment(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, link *Link, ev integrations.Event) (string, string, string, error) {
	c := cc.Connection
	cm, _ := ev.Data["comment"].(map[string]any)
	if cm == nil {
		return "comment", link.RemoteID, "skipped", nil
	}
	commentID := parseAnyInt64(cm["id"])
	if commentID > 0 {
		exists, err := hasLocalComment(ctx, s.o.DB, c.ID, t.ID, commentID)
		if err != nil {
			return "comment", link.RemoteID, "", err
		}
		if exists {
			// A retry after the comment went through and a file didn't
			if err := s.pushFiles(ctx, conn, cc, t, link, commentID, SourceEvent); err != nil {
				return "attachment", link.RemoteID, "", err
			}
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeSkipped, "already synced")
			return "comment", link.RemoteID, "skipped", nil
		}
	}
	internal, _ := cm["internal"].(bool)
	if internal {
		if c.Mapping.InternalNotes == InternalOff {
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeSkipped, "internal notes disabled")
			return "comment", link.RemoteID, "skipped", nil
		}
	}
	author := eventString(cm, "author")
	if _, synced := SyncOrigin(eventString(ev.Data, "origin")); synced {
		// The name another system gave: no account and no computer of ours
	} else if author != "" && !strings.HasPrefix(author, "agent:") {
		if display := s.o.Tickets.UserDisplayName(ctx, author); display != "" {
			author = display
		}
	} else if strings.HasPrefix(author, "agent:") && t.Reporter != "" {
		author = t.Reporter
	}
	body := eventString(cm, "body")
	req := AddCommentRequest{
		Author:   author,
		Body:     body,
		Internal: internal,
	}
	if commentID > 0 {
		files, err := s.filesFor(ctx, c, t.ID, commentID)
		if err != nil {
			return "comment", link.RemoteID, "", err
		}
		req.Attachments = files
	}
	text := conn.CommentText(req)
	maybeSent, err := begin(ctx, s.o.DB, c.ID, pendingComment, commentID, t.ID, text, s.o.Now())
	if err != nil {
		return "comment", link.RemoteID, "", err
	}
	var rc RemoteComment
	if maybeSent {
		var found *RemoteComment
		if found, err = s.findArticle(ctx, conn, cc, link.RemoteID, text, req.Attachments); found != nil {
			rc = *found
		}
	}
	if err == nil && rc.RemoteCommentID == "" {
		rc, err = conn.AddComment(ctx, cc, link.RemoteID, req)
	}
	if err != nil {
		end(ctx, s.o.DB, c.ID, pendingComment, commentID, err)
		return "comment", link.RemoteID, "", err
	}
	now := s.o.Now().UnixMilli()
	if err := recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, commentID, rc.RemoteCommentID, DirOut, now); err != nil && !errors.Is(err, errKnown) {
		end(ctx, s.o.DB, c.ID, pendingComment, commentID, errUnnoted)
		return "comment", link.RemoteID, "", err
	}
	s.noteSent(ctx, c.ID, t.ID, req.Attachments, rc.Attachments, rc.RemoteCommentID)
	end(ctx, s.o.DB, c.ID, pendingComment, commentID, nil)
	if commentID > 0 {
		if err := s.pushFiles(ctx, conn, cc, t, link, commentID, SourceEvent); err != nil {
			return "attachment", link.RemoteID, "", err
		}
	}
	s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeOK, "comment posted")
	return "comment", link.RemoteID, "commented " + link.RemoteID, nil
}

// pushFiles sends the files of a comment, or with commentID 0 of the ticket
// itself, that aren't there yet, each in an article of its own.
func (s *Service) pushFiles(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, link *Link, commentID int64, source string) error {
	if !settingBool(cc.Connection.Settings, "sync_attachments", true) {
		return nil
	}
	files, over, err := s.filesOf(ctx, t.ID, commentID)
	if err != nil {
		return err
	}
	if len(over) > 0 {
		names := make([]string, 0, len(over))
		for _, m := range over {
			names = append(names, m.Filename)
		}
		s.recordLog(ctx, cc.Connection.ID, DirOut, source, "attachment", t.ID, link.RemoteID, OutcomeSkipped,
			"not sent, over "+sizeText(MaxDeliveryFiles)+" together: "+strings.Join(names, ", "))
	}
	for _, m := range files {
		already, err := hasLocalAttachment(ctx, s.o.DB, cc.Connection.ID, m.ID)
		if err != nil {
			return err
		}
		if already {
			continue
		}
		if _, _, err := s.pushAttachment(ctx, conn, cc, t, link, m.ID, source); err != nil {
			return err
		}
	}
	return nil
}

// pushAttachment sends one file. A file the requester doesn't see in NeoDesk
// becomes an internal article, and stays here when internal notes are off.
func (s *Service) pushAttachment(ctx context.Context, conn Connector, cc ClientContext, t *LocalTicket, link *Link, attID int64, source string) (string, string, error) {
	c := cc.Connection
	if !settingBool(c.Settings, "sync_attachments", true) {
		return "attachment", "skipped", nil
	}
	already, err := hasLocalAttachment(ctx, s.o.DB, c.ID, attID)
	if err != nil {
		return "attachment", "", err
	}
	if already {
		s.recordLog(ctx, c.ID, DirOut, source, "attachment", t.ID, link.RemoteID, OutcomeSkipped, "already synced")
		return "attachment", "skipped", nil
	}
	att, err := s.o.Tickets.ReadAttachment(ctx, attID)
	if err != nil || att == nil {
		return "attachment", "skipped", err
	}
	if len(att.Data) == 0 || len(att.Data) > MaxAttachmentSize {
		s.recordLog(ctx, c.ID, DirOut, source, "attachment", t.ID, link.RemoteID, OutcomeSkipped, "attachment too large or empty")
		return "attachment", "skipped", nil
	}
	if att.Internal && c.Mapping.InternalNotes == InternalOff {
		s.recordLog(ctx, c.ID, DirOut, source, "attachment", t.ID, link.RemoteID, OutcomeSkipped, "internal notes disabled")
		return "attachment", "skipped", nil
	}
	req := AddAttachmentRequest{
		UploadedBy: att.UploadedBy,
		Internal:   att.Internal,
		Attachment: AttachmentData{
			LocalID: att.ID,
			Name:    att.Filename,
			Type:    att.Mimetype,
			Data:    att.Data,
		},
	}
	text := conn.AttachmentText(req)
	maybeSent, err := begin(ctx, s.o.DB, c.ID, pendingFile, attID, t.ID, text, s.o.Now())
	if err != nil {
		return "attachment", "", err
	}
	var ra RemoteAttachment
	if maybeSent {
		var found *RemoteComment
		if found, err = s.findArticle(ctx, conn, cc, link.RemoteID, text, []AttachmentData{req.Attachment}); found != nil {
			ra.RemoteCommentID = found.RemoteCommentID
			if len(found.Attachments) > 0 {
				ra.RemoteAttachmentID = found.Attachments[0].RemoteID
			}
		}
	}
	if err == nil && ra.RemoteCommentID == "" {
		ra, err = conn.AddAttachment(ctx, cc, link.RemoteID, req)
	}
	if err != nil {
		end(ctx, s.o.DB, c.ID, pendingFile, attID, err)
		return "attachment", "", err
	}
	now := s.o.Now().UnixMilli()
	if ra.RemoteCommentID != "" {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, 0, ra.RemoteCommentID, DirOut, now)
	}
	if ra.RemoteAttachmentID == "" {
		// It is there; without an ID of its own the ledger still has to say so
		ra.RemoteAttachmentID = "article:" + ra.RemoteCommentID
	}
	if err := recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, att.ID, ra.RemoteAttachmentID, DirOut, now); err != nil {
		end(ctx, s.o.DB, c.ID, pendingFile, attID, errUnnoted)
		return "attachment", "", err
	}
	end(ctx, s.o.DB, c.ID, pendingFile, attID, nil)
	s.recordLog(ctx, c.ID, DirOut, source, "attachment", t.ID, link.RemoteID, OutcomeOK, "uploaded "+att.Filename)
	return "attachment", "attached " + att.Filename, nil
}

func (s *Service) resolveRemoteAssignee(ctx context.Context, c *Connection, username string) string {
	if mapped := c.Mapping.RemoteAssignee(username); mapped != "" {
		return mapped
	}
	if c.Mapping.MatchAssigneeByEmail && s.o.Tickets != nil {
		if email, err := s.o.Tickets.UserEmail(ctx, username); err == nil && email != "" {
			return email
		}
	}
	return ""
}

func (s *Service) resolveLocalAssignee(ctx context.Context, c *Connection, remoteOwner string) string {
	if mapped := c.Mapping.LocalAssignee(remoteOwner); mapped != "" {
		return mapped
	}
	if c.Mapping.MatchAssigneeByEmail && s.o.Tickets != nil && strings.Contains(remoteOwner, "@") {
		if user, err := s.o.Tickets.UserByEmail(ctx, remoteOwner); err == nil && user != "" {
			return user
		}
	}
	return ""
}

// answers reports whether the external system takes requests again after failed
// polls. That it sends webhooks doesn't say so: the token may be refused. It is
// asked once a minute at most.
func (s *Service) answers(ctx context.Context, conn Connector, cc ClientContext) bool {
	if !s.firstIn(time.Minute, "answers", cc.Connection.ID) {
		return false
	}
	test, err := conn.Test(ctx, cc.Connection, cc.Secrets, cc.HTTP)
	return err == nil && test.OK
}

// SyncNow is PollNow asked for by a person: what waits for its next try is read
// now too.
func (s *Service) SyncNow(ctx context.Context, connID string) (PollResult, error) {
	if err := retryNow(ctx, s.o.DB, connID, s.o.Now().UnixMilli()); err != nil {
		return PollResult{}, err
	}
	return s.PollNow(ctx, connID)
}

// PollNow polls a connection immediately for changes and returns counts.
func (s *Service) PollNow(ctx context.Context, connID string) (PollResult, error) {
	s.mu.Lock()
	if s.polling[connID] {
		s.mu.Unlock()
		return PollResult{}, ErrBusy
	}
	s.polling[connID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.polling, connID)
		s.mu.Unlock()
	}()

	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return PollResult{}, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return PollResult{}, Invalid("kind", "Unknown connector: "+c.Kind)
	}
	started := s.o.Now().UnixMilli()
	var res PollResult
	cc, err := s.clientContext(c)
	if err == nil {
		res, err = s.poll(ctx, conn, cc)
	}
	if err != nil {
		// The cursor stays: what changed meanwhile comes with the next poll
		s.pollFailed(ctx, c, started, err)
		return res, err
	}
	s.polled(c, nil)
	// A poll that works says nothing about pushes that keep failing
	_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE ticketsync_connections SET last_poll_ms = ?, last_ok_ms = ? WHERE id = ?`,
		started, s.o.Now().UnixMilli(), c.ID)
	s.clearPollError(ctx, c.ID)
	return res, nil
}

// pollFailed notes a failed poll. It never counts towards switching the
// connection off: nothing is lost by it, and the polls go on with longer pauses.
// Only a system that says it is gone (410) is switched off.
func (s *Service) pollFailed(ctx context.Context, c *Connection, startedMS int64, err error) {
	if ctx.Err() != nil {
		return // the server stops, or whoever asked for the poll went away
	}
	ctx = context.WithoutCancel(ctx)
	s.polled(c, err)
	_, _ = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET last_poll_ms = ?, last_error = ? WHERE id = ?`,
		startedMS, clip(pollError+err.Error(), 300), c.ID)
	s.recordLog(ctx, c.ID, DirIn, SourcePoll, "poll", 0, "", OutcomeFailed, err.Error())
	if reason := disableReasonOf(err); reason != "" {
		s.switchOff(ctx, c.ID, reason)
	}
}

func (s *Service) clearPollError(ctx context.Context, connID string) {
	_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE ticketsync_connections SET last_error = '' WHERE id = ? AND last_error LIKE ?`, connID, pollError+"%")
}

// pollError starts the error of a failed poll in a connection's last error.
const pollError = "Poll: "

// poll reads the tickets that failed before and then every ticket changed since
// the last poll. It saves how far it came after each page.
func (s *Service) poll(ctx context.Context, conn Connector, cc ClientContext) (PollResult, error) {
	var res PollResult
	c := cc.Connection
	if err := s.fetchPending(ctx, conn, cc, &res); err != nil {
		return res, err
	}
	links, err := linksOfConnection(ctx, s.o.DB, c.ID)
	if err != nil {
		return res, err
	}
	if len(links) == 0 && !importsNew(c) {
		return res, nil
	}
	byRemote := make(map[string]Link, len(links))
	for _, l := range links {
		byRemote[l.RemoteID] = l
	}
	waiting, err := notDue(ctx, s.o.DB, c.ID, s.o.Now().UnixMilli())
	if err != nil {
		return res, err
	}
	req := PollRequest{Waiting: waiting, Cursor: c.PollCursor, Since: time.UnixMilli(c.CreatedMS), First: true, Links: byRemote,
		ImportNew: importsNew(c), ImportSince: importSince(c)}
	for range maxPollPages {
		page, err := conn.PollChanges(ctx, cc, req)
		if err != nil {
			return res, err
		}
		s.applyChanges(ctx, conn, cc, page.Changes, SourcePoll, &res)
		for remoteID, err := range page.Failed {
			res.Failed++
			s.readLater(ctx, c.ID, remoteID, SourcePoll, err)
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if _, err := s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET poll_cursor = ? WHERE id = ?`, page.Cursor, c.ID); err != nil {
			return res, err
		}
		if !page.More {
			break
		}
		req.Cursor, req.First = page.Cursor, false
	}
	return res, nil
}

// fetchAgain reads the tickets that failed, for a connection without polling.
func (s *Service) fetchAgain(ctx context.Context, c *Connection) {
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return
	}
	cc, err := s.clientContext(c)
	if err == nil {
		var res PollResult
		err = s.fetchPending(ctx, conn, cc, &res)
	}
	if err != nil {
		s.pollFailed(ctx, c, s.o.Now().UnixMilli(), err)
		s.logError("Reading failed tickets of "+c.Name+" again:", err)
		return
	}
	s.polled(c, nil)
	s.clearPollError(ctx, c.ID)
}

// fetchPending reads the tickets again that couldn't be read whole. An error
// that may be the external system's (ofTheSystem) counts for a ticket only when
// the system answers otherwise: it does so for another ticket, or for the
// connection test. Else the tickets keep their tries and the error is returned.
func (s *Service) fetchPending(ctx context.Context, conn Connector, cc ClientContext, res *PollResult) error {
	full, err := s.ticketsFull(ctx, cc.Connection.ID)
	if err != nil {
		return err
	}
	refs, err := pendingFetches(ctx, s.o.DB, cc.Connection.ID, full, maxFetches, s.o.Now().UnixMilli())
	if err != nil {
		return err
	}
	type failed struct {
		ref string
		err error
	}
	var held []failed
	answers := false
	for _, ref := range refs {
		if !answers && len(held) >= 3 {
			break
		}
		ch, err := conn.FetchTicket(ctx, cc, ref)
		if err != nil && ofTheSystem(err) {
			held = append(held, failed{ref, err})
			continue
		}
		answers = true
		switch {
		case errors.Is(err, ErrRemoteGone):
			if link, lerr := linkByRemote(ctx, s.o.DB, cc.Connection.ID, ref); lerr == nil && link != nil {
				s.markGone(ctx, link)
			}
			_ = dropPending(ctx, s.o.DB, cc.Connection.ID, pendingFetch, ref)
			continue
		case err != nil:
			res.Failed++
			s.readLater(ctx, cc.Connection.ID, ref, SourcePoll, err)
			continue
		}
		s.applyChanges(ctx, conn, cc, []RemoteChange{ch}, SourcePoll, res)
	}
	if len(held) == 0 {
		return nil
	}
	if !answers {
		if test, err := conn.Test(ctx, cc.Connection, cc.Secrets, cc.HTTP); err != nil || !test.OK {
			return held[0].err
		}
	}
	for _, f := range held {
		res.Failed++
		s.readLater(ctx, cc.Connection.ID, f.ref, SourcePoll, f.err)
	}
	return ctx.Err()
}

// readLater notes that a remote ticket has to be read again, and gives up on
// one that failed too often.
func (s *Service) readLater(ctx context.Context, connID, remoteID, source string, cause error) {
	ctx = context.WithoutCancel(ctx)
	tries, again, err := fetchLater(ctx, s.o.DB, connID, remoteID, s.o.Now().UnixMilli())
	if err != nil {
		s.logError("Noting an external ticket to read again:", err)
		return
	}
	// The first failure and then one a day
	if s.firstIn(24*time.Hour, "ticket "+remoteID, connID) || tries == 1 {
		s.recordLog(ctx, connID, DirIn, source, "sync_in", 0, remoteID, OutcomeFailed, cause.Error())
	}
	if !again {
		_ = dropPending(ctx, s.o.DB, connID, pendingFetch, remoteID)
		s.recordLog(ctx, connID, DirIn, source, "sync_in", 0, remoteID, OutcomeFailed, "given up until it changes again")
	}
}

// HandleWebhook validates the signature and applies incoming changes for
// connection connID. Unknown connection IDs return ErrWebhookUnauthorized
// so callers cannot enumerate connection IDs. A connection that is off
// checks the signature too, and then takes nothing.
func (s *Service) HandleWebhook(ctx context.Context, connID string, req WebhookRequest) (PollResult, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if errors.Is(err, ErrNotFound) {
		return PollResult{}, ErrWebhookUnauthorized
	}
	if err != nil {
		return PollResult{}, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return PollResult{}, ErrWebhookUnauthorized
	}
	cc, err := s.clientContext(c)
	if err != nil {
		return PollResult{}, err
	}
	if err := conn.VerifyWebhook(cc, req); err != nil {
		s.refusedHook(c)
		return PollResult{}, err
	}
	if !c.Enabled {
		return PollResult{}, nil
	}
	changes, err := conn.ParseWebhook(ctx, cc, req)
	if err != nil {
		return PollResult{}, err
	}
	// The caller hangs up after a while (Zammad: 30 seconds) and calls again.
	// What was begun is finished all the same, or it would come in twice.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookTime)
	defer cancel()
	var res PollResult
	s.applyChanges(ctx, conn, cc, changes, SourceWebhook, &res)
	nowMS := s.o.Now().UnixMilli()
	if strings.HasPrefix(c.LastError, pollError) && !s.answers(ctx, conn, cc) {
		_, _ = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET last_sync_ms = ? WHERE id = ?`, nowMS, c.ID)
		return res, nil
	}
	_, _ = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET last_sync_ms = ?, last_ok_ms = ?, last_error = '' WHERE id = ?`,
		nowMS, nowMS, c.ID)
	return res, nil
}

func (s *Service) applyChanges(ctx context.Context, conn Connector, cc ClientContext, changes []RemoteChange, source string, res *PollResult) {
	for _, ch := range changes {
		res.Checked++
		if err := s.applyOneChange(ctx, conn, cc, ch, source, res); err != nil {
			res.Failed++
			s.readLater(ctx, cc.Connection.ID, ch.RemoteID, source, err)
		}
	}
}

// errIncomplete is a change of which a comment or a file didn't go in; the log
// has the reason.
var errIncomplete = errors.New("not everything of the ticket was taken over")

func (s *Service) applyOneChange(ctx context.Context, conn Connector, cc ClientContext, ch RemoteChange, source string, res *PollResult) error {
	c := cc.Connection
	if ch.RemoteID == "" || s.o.Tickets == nil {
		return nil
	}
	// Serialize with any outbound delivery touching this remote ticket.
	unlockRemote := s.lockKey("remote:" + c.ID + ":" + ch.RemoteID)
	defer unlockRemote()

	link, err := linkByRemote(ctx, s.o.DB, c.ID, ch.RemoteID)
	if err != nil {
		return err
	}

	if link == nil {
		if !importsNew(c) {
			res.Skipped++
			return dropPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID)
		}
		return s.importRemoteTicket(ctx, conn, cc, ch, source, res)
	}
	if source == SourceWebhook && len(ch.Comments) == 0 && !ch.ReadWhole {
		// The ticket changed, so what waits for its next try is worth one now
		if ch.ReadWhole, err = isPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID); err != nil {
			return err
		}
	}
	if ch.ReadWhole && !link.Deleted() {
		whole, err := conn.FetchTicket(ctx, cc, ch.RemoteID)
		if err != nil && !errors.Is(err, ErrRemoteGone) {
			return err
		}
		if err == nil {
			ch = whole
		}
	}
	if link.Deleted() {
		res.Skipped++
		return dropPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID)
	}

	// Also serialize on the local ticket ID to wait for any in-flight outbound push.
	unlockLocal := s.lockKey("ticket:" + c.ID + ":" + strconv.FormatInt(link.TicketID, 10))
	defer unlockLocal()

	t, err := s.o.Tickets.Find(ctx, link.TicketID)
	if err != nil {
		return err
	}
	if t == nil {
		res.Skipped++
		return forgetTicket(ctx, s.o.DB, link.TicketID)
	}
	if ch.TooLarge {
		// Its state is taken over; it is read again once it changes
		res.Skipped++
		s.recordLog(ctx, c.ID, DirIn, source, "comment", t.ID, ch.RemoteID, OutcomeSkipped, tooLarge)
	}

	origin := Origin(c.ID)
	var patch LocalTicketPatch
	patched := false
	stateChanged := false

	if ch.RemoteNumber != "" && ch.RemoteNumber != link.RemoteNumber {
		link.RemoteNumber = ch.RemoteNumber
		stateChanged = true
	}
	if ch.RemoteURL != "" && ch.RemoteURL != link.RemoteURL {
		link.RemoteURL = ch.RemoteURL
		stateChanged = true
	}
	if link.newerThan(ch.UpdatedAt, s.o.Now()) {
		// Sent again, or overtaken by a later change: only its comments
		// can still be new
		ch.HasState, ch.HasPriority, ch.HasTitle, ch.HasOwner = false, false, false, false
	} else if at := s.stateTime(ch.UpdatedAt); at != "" && at != link.RemoteUpdatedAt {
		link.RemoteUpdatedAt = at
		stateChanged = true
	}

	// Layer 3 loop guard: compare mapped remote values against both
	// link.LastRemote* and the current local ticket.
	if ch.HasState && ch.State != "" && !strings.EqualFold(ch.State, link.LastRemoteState) {
		if localStatus := c.Mapping.LocalStatus(ch.State); localStatus != "" && localStatus != t.Status {
			patch.Status = &localStatus
			patched = true
		}
		link.LastRemoteState = ch.State
		stateChanged = true
	}
	if ch.HasPriority && ch.Priority != "" && !strings.EqualFold(ch.Priority, link.LastRemotePriority) {
		if localPrio := c.Mapping.LocalPriority(ch.Priority); localPrio != "" && localPrio != t.Priority {
			patch.Priority = &localPrio
			patched = true
		}
		link.LastRemotePriority = ch.Priority
		stateChanged = true
	}
	if ch.HasTitle && ch.Title != "" && ch.Title != link.LastRemoteTitle {
		if ch.Title != t.Title {
			title := clip(ch.Title, 200)
			patch.Title = &title
			patched = true
		}
		link.LastRemoteTitle = ch.Title
		stateChanged = true
	}
	if ch.HasOwner && !strings.EqualFold(ch.Owner, link.LastRemoteOwner) {
		if ch.Owner == "" {
			if t.AssignedTo != "" {
				empty := ""
				patch.AssignedTo = &empty
				patched = true
			}
			link.LastRemoteOwner = ""
			stateChanged = true
		} else {
			if localUser := s.resolveLocalAssignee(ctx, c, ch.Owner); localUser != "" && localUser != t.AssignedTo {
				patch.AssignedTo = &localUser
				patched = true
			}
			link.LastRemoteOwner = ch.Owner
			stateChanged = true
		}
	}

	if patched {
		if err := s.o.Tickets.Update(ctx, t.ID, patch, origin); err != nil {
			return err
		}
		res.Updated++
		s.recordLog(ctx, c.ID, DirIn, source, "update_ticket", t.ID, ch.RemoteID, OutcomeOK, "updated from remote")
	}
	if stateChanged {
		link.UpdatedMS = s.o.Now().UnixMilli()
		if err := updateLinkState(context.WithoutCancel(ctx), s.o.DB, link); err != nil {
			return err
		}
	}

	// A reply written together with the closing still goes out: the ticket
	// was open until this change.
	open := !closedStatus(t.Status) || patch.Status != nil && !closedStatus(*patch.Status)
	email := t.RequesterEmail
	if email == "" {
		// A computer's ticket has no address: over there its customer stands for
		// the person, and an agent's mail to the customer is the answer
		if ch.CustomerEmail == "" && !ch.Whole && slices.ContainsFunc(ch.Comments, func(cm RemoteCommentChange) bool {
			return cm.ByMail && cm.FromAgent && !cm.Internal
		}) {
			whole, err := conn.FetchTicket(ctx, cc, ch.RemoteID)
			if err != nil {
				return err
			}
			ch.CustomerEmail = whole.CustomerEmail
		}
		email = ch.CustomerEmail
	}
	return s.applyArticles(ctx, conn, cc, link, ch, t.Description, asker{open: open, email: email, linkedMS: link.CreatedMS}, source, origin, res)
}

// describes reports whether an article is a ticket's description, which may be
// cut (mailintake.CutText).
func describes(body, description string) bool {
	if head, cut := strings.CutSuffix(description, "\n[…]"); cut {
		return strings.HasPrefix(body, head)
	}
	return strings.TrimSpace(body) == strings.TrimSpace(description)
}

const tooLarge = "its comments are too large to read (more than 8 MB together)"

// closedStatus reports whether a NeoDesk status ends a ticket.
func closedStatus(status string) bool { return status == "resolved" || status == "closed" }

// stateTime is the RemoteUpdatedAt of a state of the time at, "" for a time that
// can't be read or lies a day ahead: nothing after it would count as new. Its
// comments count as unread until applyArticles took them all.
func (s *Service) stateTime(at string) string {
	if t, err := time.Parse(time.RFC3339Nano, at); err != nil || t.After(s.o.Now().Add(24*time.Hour)) {
		return ""
	}
	return unread + at
}

// clockSlack is how far the external system's clock may be behind this one.
const clockSlack = 5 * time.Minute

// asker is the person who asked for help with a ticket: whether an agent's
// comment still goes on to them, and the address NeoDesk knows of them, or else
// the external ticket's customer has.
type asker struct {
	open  bool
	email string
	// linkedMS is when the two tickets were linked
	linkedMS int64
}

// notMeant says why an agent's comment isn't for them, "" for one that is. A
// mail has to go to their address, because agents also write to others from a
// ticket. A comment older than the link wasn't an answer to this ticket:
// merging tickets in the external system moves such ones here.
func (a asker) notMeant(cm RemoteCommentChange) string {
	at, err := time.Parse(time.RFC3339Nano, cm.CreatedAt)
	switch {
	case err != nil:
		return "nothing says when it was written"
	case at.Add(clockSlack).UnixMilli() < a.linkedMS:
		return "it is older than the link of the tickets"
	case cm.ByMail && (a.email == "" || !slices.ContainsFunc(cm.MailedTo, func(to string) bool {
		return strings.EqualFold(to, strings.TrimSpace(a.email))
	})):
		return "a mail that didn't go to the requester's address"
	}
	return ""
}

// applyArticles takes the articles over that aren't here yet. The one that is
// the ticket's description becomes no comment. who.open says the ticket is, or
// was until this change, neither resolved nor closed: only then a public
// comment of an agent goes on to the requester. Only when all articles are in, and it was
// all of the ticket, is the link read up to the ticket's time: a poll skips a
// ticket whose time it knows.
func (s *Service) applyArticles(ctx context.Context, conn Connector, cc ClientContext, link *Link, ch RemoteChange, description string, who asker, source, origin string, res *PollResult) error {
	// Notes before the ledger (pending.go)
	underway, err := sending(ctx, s.o.DB, link.ConnectionID, link.TicketID)
	if err != nil {
		return err
	}
	// Another instance may have opened the ticket a moment ago
	described, err := hasDescription(ctx, s.o.DB, link.ConnectionID, link.TicketID)
	if err != nil {
		return err
	}
	complete, waiting, noRoom := true, false, false
	for _, cm := range ch.Comments {
		if _, ours := underway[textHash(cm.Body)]; ours {
			// Whoever sends it notes its ID, or finds it at the next attempt
			if _, _, seen, err := remoteComment(ctx, s.o.DB, link.ConnectionID, cm.RemoteCommentID); err != nil || !seen {
				res.Skipped++
				waiting = true
				continue
			}
		}
		if !described && !cm.Internal && describes(cm.Body, description) {
			described = true
			_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, link.ConnectionID, link.TicketID, 0, cm.RemoteCommentID, DirIn, s.o.Now().UnixMilli())
			err = s.importAttachments(ctx, conn, cc, link.TicketID, 0, ch.RemoteID, cm, source, origin, res)
		} else {
			err = s.applyOneComment(ctx, conn, cc, link.TicketID, ch.RemoteID, cm, who, source, origin, res)
		}
		switch err {
		case nil:
		case errNoRoom:
			noRoom = true
		default:
			complete = false
		}
	}
	if !complete {
		return errIncomplete
	}
	if noRoom {
		return fetchWaiting(ctx, s.o.DB, link.ConnectionID, ch.RemoteID, s.o.Now().UnixMilli())
	}
	if waiting {
		_, _, err := fetchLater(ctx, s.o.DB, link.ConnectionID, ch.RemoteID, s.o.Now().UnixMilli())
		return err
	}
	if !ch.Whole {
		return nil
	}
	if !link.newerThan(ch.UpdatedAt, s.o.Now()) {
		if err := markRead(ctx, s.o.DB, link, ch.UpdatedAt); err != nil {
			return err
		}
	}
	return dropPending(ctx, s.o.DB, link.ConnectionID, pendingFetch, ch.RemoteID)
}

func (s *Service) importRemoteTicket(ctx context.Context, conn Connector, cc ClientContext, ch RemoteChange, source string, res *PollResult) error {
	c := cc.Connection
	targetGroup := settingString(c.Settings, "group")
	skip := func(why string) error {
		res.Skipped++
		s.recordLog(ctx, c.ID, DirIn, source, "import", 0, ch.RemoteID, OutcomeSkipped, why)
		return dropPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID)
	}
	otherGroup := func() bool { return targetGroup != "" && !strings.EqualFold(ch.Group, targetGroup) }
	if ch.Group != "" && otherGroup() {
		return skip("group mismatch")
	}
	noRoom := func() (bool, error) {
		full, err := s.ticketsFull(ctx, c.ID)
		if err != nil || !full {
			return false, err
		}
		res.Skipped++
		s.logWaiting(ctx, c.ID, source, "import", fmt.Sprintf("%d tickets were imported within an hour; the others wait for a later poll", s.o.PerHour.Tickets))
		return true, fetchWaiting(ctx, s.o.DB, c.ID, ch.RemoteID, s.o.Now().UnixMilli())
	}
	if full, err := noRoom(); full || err != nil {
		return err
	}
	// Skip tickets that were created by NeoDesk itself, here or through
	// another connection to the same system.
	if own, err := conn.MadeByNeoDesk(ctx, cc, ch.RemoteID); err != nil {
		return err
	} else if own {
		return skip("originated from NeoDesk")
	}
	if !ch.Whole {
		// A webhook brings one article, the newest
		whole, err := conn.FetchTicket(ctx, cc, ch.RemoteID)
		if errors.Is(err, ErrRemoteGone) {
			return dropPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID)
		}
		if err != nil {
			return err
		}
		ch = whole
	}
	if created, err := time.Parse(time.RFC3339Nano, ch.CreatedAt); err == nil && created.Before(importSince(c)) {
		res.Skipped++
		return dropPending(ctx, s.o.DB, c.ID, pendingFetch, ch.RemoteID)
	}
	if otherGroup() {
		if ch.Group == "" {
			return skip("group unknown")
		}
		return skip("group mismatch")
	}
	if ch.TooLarge {
		return skip("not imported: " + tooLarge)
	}
	unlock := sync.OnceFunc(s.lockKey("import:" + c.ID))
	defer unlock()
	if full, err := noRoom(); full || err != nil {
		return err
	}
	title := strings.TrimSpace(ch.Title)
	if title == "" {
		title = "Ticket " + ch.RemoteNumber
	}
	title = clip(title, 200)
	desc := ch.Description
	status := c.Mapping.LocalStatus(ch.State)
	if status == "" {
		status = "open"
	}
	priority := c.Mapping.LocalPriority(ch.Priority)
	if priority == "" {
		priority = "medium"
	}
	assigned := ""
	if ch.Owner != "" {
		assigned = s.resolveLocalAssignee(ctx, c, ch.Owner)
	}
	reporter := strings.TrimSpace(ch.CustomerName)
	if reporter == "" {
		reporter = strings.TrimSpace(ch.CustomerEmail)
	}
	reporter = clip(reporter, 200)
	remoteURL := ch.RemoteURL
	if remoteURL == "" {
		remoteURL = conn.TicketURL(c, ch.RemoteID)
	}
	now := s.o.Now().UnixMilli()
	origin := Origin(c.ID)
	link := &Link{
		ID:                 "tlk_" + uuid.NewString(),
		ConnectionID:       c.ID,
		RemoteID:           ch.RemoteID,
		RemoteNumber:       ch.RemoteNumber,
		RemoteURL:          remoteURL,
		LastRemoteState:    ch.State,
		LastRemotePriority: ch.Priority,
		LastRemoteOwner:    ch.Owner,
		LastRemoteTitle:    ch.Title,
		CreatedMS:          now,
		UpdatedMS:          now,
	}
	localID, err := s.o.Tickets.Open(ctx, NewLocalTicket{
		Title:          title,
		Description:    desc,
		Status:         status,
		Priority:       priority,
		Category:       "general",
		Reporter:       reporter,
		RequesterEmail: ch.CustomerEmail,
		AssignedTo:     assigned,
		Origin:         origin,
		Linked: func(ctx context.Context, id int64) error {
			link.TicketID = id
			return insertLink(ctx, s.o.DB, link)
		},
	})
	if errors.Is(err, errKnown) {
		// Another instance was faster; Open took this ticket back
		res.Skipped++
		return nil
	}
	if err != nil {
		return err
	}
	res.Imported++
	s.recordLog(ctx, c.ID, DirIn, source, "import", localID, ch.RemoteID, OutcomeOK, "imported remote ticket")
	unlock()

	// The first public article is the ticket's description already: only its
	// files are missing. Every other article follows as a comment.
	return s.applyArticles(ctx, conn, cc, link, ch, desc, asker{open: !closedStatus(status), email: ch.CustomerEmail, linkedMS: link.CreatedMS}, source, origin, res)
}

// errNoRoom is a file that waits because of PerHour.
var errNoRoom = errors.New("the file waits for a later poll")

// applyOneComment takes an article and its files over; errIncomplete or
// errNoRoom when something of it has to be tried again.
func (s *Service) applyOneComment(ctx context.Context, conn Connector, cc ClientContext, ticketID int64, remoteTicketID string, cm RemoteCommentChange, who asker, source, origin string, res *PollResult) error {
	c := cc.Connection
	if cm.RemoteCommentID == "" {
		return nil
	}
	known, direction, seen, err := remoteComment(ctx, s.o.DB, c.ID, cm.RemoteCommentID)
	if err != nil {
		s.logError("Checking comment ledger:", err)
		return errIncomplete
	}
	if seen {
		// Layer 2 loop guard: already synced (either our own outbound write or
		// seen earlier). Of one that came in, a file may still be missing.
		res.Skipped++
		if direction != DirIn {
			return nil
		}
		return s.importAttachments(ctx, conn, cc, ticketID, known, remoteTicketID, cm, source, origin, res)
	}
	internal := cm.Internal
	if internal && c.Mapping.InternalNotes == InternalOff {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, 0, cm.RemoteCommentID, dirLeft, s.o.Now().UnixMilli())
		res.Skipped++
		s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeSkipped, "internal notes disabled")
		return nil
	}
	body := strings.TrimSpace(cm.Body)
	if body == "" && len(cm.Attachments) == 0 {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, 0, cm.RemoteCommentID, dirLeft, s.o.Now().UnixMilli())
		return nil
	}
	if body == "" && len(cm.Attachments) > 0 {
		names := make([]string, 0, len(cm.Attachments))
		for _, a := range cm.Attachments {
			names = append(names, a.Name)
		}
		body = "Attached: " + strings.Join(names, ", ")
	}
	author := strings.TrimSpace(cm.Author)
	if author == "" {
		author = c.Name
	}
	now := s.o.Now().UnixMilli()
	detail := "comment synced"
	why := who.notMeant(cm)
	switch {
	case internal:
	case cm.FromAgent && why != "":
		detail += ", kept in the console: " + why
	case !cm.FromAgent:
		detail += ", kept in the console: no agent wrote it"
	case !who.open:
		detail += ", kept in the console: the ticket is resolved or closed"
	case cm.ByMail:
		detail += ", already mailed by " + conn.Label()
	}
	commentID, err := s.o.Tickets.AddComment(ctx, NewLocalComment{
		TicketID:     ticketID,
		Author:       clip(author, 200),
		Body:         body,
		Internal:     internal,
		FromAgent:    cm.FromAgent && why == "",
		ForRequester: cm.FromAgent && why == "" && !internal && who.open,
		Mailed:       cm.ByMail,
		Origin:       origin,
		Linked: func(ctx context.Context, id int64) error {
			return recordCommentLink(ctx, s.o.DB, c.ID, ticketID, id, cm.RemoteCommentID, DirIn, now)
		},
	})
	if errors.Is(err, errKnown) {
		// Another instance was faster; AddComment took this one back
		res.Skipped++
		return nil
	}
	if err != nil {
		res.Failed++
		s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeFailed, err.Error())
		return errIncomplete
	}
	res.Comments++
	s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeOK, detail)
	return s.importAttachments(ctx, conn, cc, ticketID, commentID, remoteTicketID, cm, source, origin, res)
}

// importAttachments takes the files of an article over that aren't here yet;
// errIncomplete when one has to be tried again, errNoRoom when it has to wait.
func (s *Service) importAttachments(ctx context.Context, conn Connector, cc ClientContext, ticketID, commentID int64, remoteTicketID string, cm RemoteCommentChange, source, origin string, res *PollResult) error {
	c := cc.Connection
	if !settingBool(c.Settings, "sync_attachments", true) {
		return nil
	}
	complete := true
	// leave notes a file that is never taken, so it isn't looked at again
	leave := func(remoteID, why string) {
		res.Skipped++
		_ = recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, -parseAnyInt64(remoteID), remoteID, dirLeft, s.o.Now().UnixMilli())
		s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeSkipped, why)
	}
	for _, meta := range cm.Attachments {
		if meta.RemoteID == "" {
			continue
		}
		seen, err := hasRemoteAttachment(ctx, s.o.DB, c.ID, meta.RemoteID)
		if err != nil {
			complete = false
			continue
		}
		if seen {
			continue
		}
		if meta.Size > MaxAttachmentSize {
			leave(meta.RemoteID, meta.Name+" exceeds 25 MB limit")
			continue
		}
		if s.filesFull(c.ID) {
			res.Skipped++
			s.logWaiting(ctx, c.ID, source, "attachment", "files of "+sizeText(s.o.PerHour.Bytes)+" were downloaded within an hour; the others wait for a later poll")
			return errNoRoom
		}
		data, err := conn.DownloadAttachment(ctx, cc, remoteTicketID, cm.RemoteCommentID, meta.RemoteID)
		var perm *ErrPermanent
		if errors.As(err, &perm) && !ofTheSystem(err) {
			leave(meta.RemoteID, fmt.Sprintf("%s: %s", meta.Name, err.Error()))
			continue
		}
		if err != nil {
			res.Failed++
			complete = false
			s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeFailed, fmt.Sprintf("%s: %s", meta.Name, err.Error()))
			continue
		}
		s.noteDownload(c.ID, len(data.Data))
		if len(data.Data) == 0 {
			leave(meta.RemoteID, meta.Name+" is empty")
			continue
		}
		if data.Name == "" {
			data.Name = meta.Name
		}
		if data.Type == "" {
			data.Type = meta.Type
		}
		by := strings.TrimSpace(cm.Author)
		if by == "" {
			by = c.Name
		}
		_, err = s.o.Tickets.Attach(ctx, ticketID, commentID, clip(by, 200), data, origin, func(ctx context.Context, id int64) error {
			return linkFile(ctx, s.o.DB, c.ID, ticketID, id, meta.RemoteID, s.o.Now().UnixMilli())
		})
		if errors.Is(err, errKnown) {
			// Another instance was faster; Attach took this file back
			res.Skipped++
			continue
		}
		if err != nil {
			res.Failed++
			complete = false
			s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeFailed, err.Error())
			continue
		}
		res.Files++
		s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeOK, "downloaded "+data.Name)
	}
	if !complete {
		return errIncomplete
	}
	return nil
}

func parseAnyInt64(v any) int64 {
	switch x := v.(type) {
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

// sizeText writes a size for the sync log, which is in English.
func sizeText(n int64) string { return humanize.System(time.UTC).Bytes(n) }
