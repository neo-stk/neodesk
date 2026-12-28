package ticketsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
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
		if ev.Type == integrations.TicketCreated {
			return "create_ticket", link.RemoteID, "created " + link.RemoteID, nil
		}
	}

	switch ev.Type {
	case integrations.TicketCreated:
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
	link, err := linkByTicket(ctx, s.o.DB, c.ID, ticketID)
	if err != nil {
		return nil, err
	}
	if link == nil {
		link, err = s.createRemoteTicket(ctx, conn, cc, t, SourceManual)
		if err != nil {
			s.noteOutcome(ctx, c.ID, false, err.Error(), disableReasonOf(err))
			s.recordLog(ctx, c.ID, DirOut, SourceManual, "create_ticket", ticketID, "", OutcomeFailed, err.Error())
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
	if settingBool(c.Settings, "sync_attachments", true) {
		if metas, err := s.o.Tickets.TicketAttachments(ctx, t.ID); err == nil {
			for _, m := range metas {
				if m.CommentID != 0 || m.SizeBytes > MaxAttachmentSize {
					continue
				}
				already, _ := hasLocalAttachment(ctx, s.o.DB, c.ID, m.ID)
				if already {
					continue
				}
				att, err := s.o.Tickets.ReadAttachment(ctx, m.ID)
				if err != nil || att == nil || len(att.Data) == 0 || len(att.Data) > MaxAttachmentSize {
					continue
				}
				req.Attachments = append(req.Attachments, AttachmentData{
					LocalID: m.ID,
					Name:    att.Filename,
					Type:    att.Mimetype,
					Data:    att.Data,
				})
			}
		}
	}

	rt, err := conn.CreateTicket(ctx, cc, req)
	if err != nil {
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
		RemoteUpdatedAt:    rt.UpdatedAt,
		CreatedMS:          now,
		UpdatedMS:          now,
	}
	if link.RemoteURL == "" {
		link.RemoteURL = conn.TicketURL(c, link.RemoteID)
	}
	if err := insertLink(context.WithoutCancel(ctx), s.o.DB, link); err != nil {
		return nil, err
	}
	if rt.InitialRemoteCommentID != "" {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, 0, rt.InitialRemoteCommentID, DirOut, now)
	}
	for _, ref := range rt.Attachments {
		_ = recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, ref.LocalID, ref.RemoteID, DirOut, now)
	}
	s.recordLog(ctx, c.ID, DirOut, source, "create_ticket", t.ID, link.RemoteID, OutcomeOK, "linked to #"+link.RemoteNumber)
	return link, nil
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
		if *req.AssignedTo == "" {
			link.LastRemoteOwner = ""
		} else if state.Owner != "" {
			link.LastRemoteOwner = state.Owner
		} else {
			link.LastRemoteOwner = req.AssigneeEmail
		}
	}
	if state.Title != "" {
		link.LastRemoteTitle = state.Title
	} else if req.Title != nil {
		link.LastRemoteTitle = *req.Title
	}
	if state.UpdatedAt != "" {
		link.RemoteUpdatedAt = state.UpdatedAt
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
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeSkipped, "already synced")
			return "comment", link.RemoteID, "skipped", nil
		}
	}
	internal, _ := cm["internal"].(bool)
	if internal {
		switch c.Mapping.InternalNotes {
		case InternalOff:
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeSkipped, "internal notes disabled")
			return "comment", link.RemoteID, "skipped", nil
		case InternalPublic:
			internal = false
		}
	}
	author := eventString(cm, "author")
	if author != "" && !strings.HasPrefix(author, "agent:") {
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
	if commentID > 0 && settingBool(c.Settings, "sync_attachments", true) {
		if metas, err := s.o.Tickets.TicketAttachments(ctx, t.ID); err == nil {
			for _, m := range metas {
				if m.CommentID != commentID || m.SizeBytes > MaxAttachmentSize {
					continue
				}
				already, _ := hasLocalAttachment(ctx, s.o.DB, c.ID, m.ID)
				if already {
					continue
				}
				att, err := s.o.Tickets.ReadAttachment(ctx, m.ID)
				if err != nil || att == nil || len(att.Data) == 0 || len(att.Data) > MaxAttachmentSize {
					continue
				}
				req.Attachments = append(req.Attachments, AttachmentData{
					LocalID: m.ID,
					Name:    att.Filename,
					Type:    att.Mimetype,
					Data:    att.Data,
				})
			}
		}
	}
	rc, err := conn.AddComment(ctx, cc, link.RemoteID, req)
	if err != nil {
		return "comment", link.RemoteID, "", err
	}
	now := s.o.Now().UnixMilli()
	_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, commentID, rc.RemoteCommentID, DirOut, now)
	for _, ref := range rc.Attachments {
		_ = recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, ref.LocalID, ref.RemoteID, DirOut, now)
	}
	s.recordLog(ctx, c.ID, DirOut, SourceEvent, "comment", t.ID, link.RemoteID, OutcomeOK, "comment posted")
	return "comment", link.RemoteID, "commented " + link.RemoteID, nil
}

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
	ra, err := conn.AddAttachment(ctx, cc, link.RemoteID, AddAttachmentRequest{
		UploadedBy: att.UploadedBy,
		Attachment: AttachmentData{
			LocalID: att.ID,
			Name:    att.Filename,
			Type:    att.Mimetype,
			Data:    att.Data,
		},
	})
	if err != nil {
		return "attachment", "", err
	}
	now := s.o.Now().UnixMilli()
	if ra.RemoteCommentID != "" {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, 0, ra.RemoteCommentID, DirOut, now)
	}
	_ = recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, t.ID, att.ID, ra.RemoteAttachmentID, DirOut, now)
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
	cc, err := s.clientContext(c)
	if err != nil {
		return PollResult{}, err
	}
	links, err := linksOfConnection(ctx, s.o.DB, c.ID)
	if err != nil {
		return PollResult{}, err
	}
	since := time.UnixMilli(c.CreatedMS)
	if c.LastPollMS > 0 {
		since = time.UnixMilli(c.LastPollMS).Add(-2 * time.Minute)
	}
	pollStarted := s.o.Now().UnixMilli()
	changes, err := conn.PollChanges(ctx, cc, links, since)
	if err != nil {
		_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE ticketsync_connections SET last_poll_ms = ?, last_error = ? WHERE id = ?`,
			pollStarted, clip(err.Error(), 300), c.ID)
		s.recordLog(ctx, c.ID, DirIn, SourcePoll, "poll", 0, "", OutcomeFailed, err.Error())
		return PollResult{}, err
	}
	res := s.applyChanges(ctx, conn, cc, changes, SourcePoll)
	_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE ticketsync_connections SET last_poll_ms = ?, last_ok_ms = ?, last_error = '' WHERE id = ?`,
		pollStarted, s.o.Now().UnixMilli(), c.ID)
	return res, nil
}

// HandleWebhook validates the signature and applies incoming changes for
// connection connID. Unknown connection IDs return ErrWebhookUnauthorized
// so callers cannot enumerate connection IDs.
func (s *Service) HandleWebhook(ctx context.Context, connID string, req WebhookRequest) (PollResult, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if errors.Is(err, ErrNotFound) {
		return PollResult{}, ErrWebhookUnauthorized
	}
	if err != nil {
		return PollResult{}, err
	}
	if !c.Enabled {
		return PollResult{}, nil
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return PollResult{}, ErrWebhookUnauthorized
	}
	cc, err := s.clientContext(c)
	if err != nil {
		return PollResult{}, err
	}
	changes, err := conn.ParseWebhook(ctx, cc, req)
	if err != nil {
		return PollResult{}, err
	}
	res := s.applyChanges(ctx, conn, cc, changes, SourceWebhook)
	nowMS := s.o.Now().UnixMilli()
	_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE ticketsync_connections SET last_sync_ms = ?, last_ok_ms = ?, last_error = '' WHERE id = ?`,
		nowMS, nowMS, c.ID)
	return res, nil
}

func (s *Service) applyChanges(ctx context.Context, conn Connector, cc ClientContext, changes []RemoteChange, source string) PollResult {
	var res PollResult
	for _, ch := range changes {
		res.Checked++
		if err := s.applyOneChange(ctx, conn, cc, ch, source, &res); err != nil {
			res.Failed++
			s.recordLog(ctx, cc.Connection.ID, DirIn, source, "sync_in", 0, ch.RemoteID, OutcomeFailed, err.Error())
		}
	}
	return res
}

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
		if !settingBool(c.Settings, "import_new", false) {
			res.Skipped++
			s.recordLog(ctx, c.ID, DirIn, source, "import", 0, ch.RemoteID, OutcomeSkipped, "not linked")
			return nil
		}
		if err := s.importRemoteTicket(ctx, conn, cc, ch, source, res); err != nil {
			return err
		}
		return nil
	}

	// Also serialize on the local ticket ID to wait for any in-flight outbound push.
	unlockLocal := s.lockKey("ticket:" + c.ID + ":" + strconv.FormatInt(link.TicketID, 10))
	defer unlockLocal()

	t, err := s.o.Tickets.Find(ctx, link.TicketID)
	if err != nil {
		return err
	}
	if t == nil {
		_ = deleteLink(ctx, s.o.DB, c.ID, link.TicketID)
		res.Skipped++
		return nil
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
	if source == SourcePoll && ch.UpdatedAt != "" && ch.UpdatedAt != link.RemoteUpdatedAt {
		link.RemoteUpdatedAt = ch.UpdatedAt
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

	s.applyIncomingComments(ctx, conn, cc, t.ID, ch, source, origin, res)
	return nil
}

func (s *Service) importRemoteTicket(ctx context.Context, conn Connector, cc ClientContext, ch RemoteChange, source string, res *PollResult) error {
	c := cc.Connection
	targetGroup := settingString(c.Settings, "group")
	if ch.Group != "" && targetGroup != "" && !strings.EqualFold(ch.Group, targetGroup) {
		res.Skipped++
		s.recordLog(ctx, c.ID, DirIn, source, "import", 0, ch.RemoteID, OutcomeSkipped, "group mismatch")
		return nil
	}
	// Skip tickets that were created by NeoDesk itself (marker check).
	if strings.Contains(ch.Description, "NeoDesk ticket #") {
		res.Skipped++
		s.recordLog(ctx, c.ID, DirIn, source, "import", 0, ch.RemoteID, OutcomeSkipped, "originated from NeoDesk")
		return nil
	}
	title := strings.TrimSpace(ch.Title)
	if title == "" {
		title = "Ticket " + ch.RemoteNumber
	}
	title = clip(title, 200)
	desc := ch.Description
	if len(ch.Comments) > 0 && desc == "" {
		desc = ch.Comments[0].Body
	}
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
	remoteURL := ch.RemoteURL
	if remoteURL == "" {
		remoteURL = conn.TicketURL(c, ch.RemoteID)
	}
	now := s.o.Now().UnixMilli()
	origin := Origin(c.ID)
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
			return insertLink(ctx, s.o.DB, &Link{
				ID:                 "tlk_" + uuid.NewString(),
				ConnectionID:       c.ID,
				TicketID:           id,
				RemoteID:           ch.RemoteID,
				RemoteNumber:       ch.RemoteNumber,
				RemoteURL:          remoteURL,
				LastRemoteState:    ch.State,
				LastRemotePriority: ch.Priority,
				LastRemoteOwner:    ch.Owner,
				LastRemoteTitle:    ch.Title,
				RemoteUpdatedAt:    ch.UpdatedAt,
				CreatedMS:          now,
				UpdatedMS:          now,
			})
		},
	})
	if err != nil {
		return err
	}
	res.Imported++
	s.recordLog(ctx, c.ID, DirIn, source, "import", localID, ch.RemoteID, OutcomeOK, "imported remote ticket")

	// Mark the first article as already represented by the ticket description,
	// while still importing its attachments and all subsequent articles.
	for i, cm := range ch.Comments {
		if i == 0 && cm.Body == desc {
			_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, localID, 0, cm.RemoteCommentID, DirIn, now)
			s.importAttachments(ctx, conn, cc, localID, 0, ch.RemoteID, cm, source, origin, res)
			continue
		}
		s.applyOneComment(ctx, conn, cc, localID, ch.RemoteID, cm, source, origin, res)
	}
	return nil
}

func (s *Service) applyIncomingComments(ctx context.Context, conn Connector, cc ClientContext, ticketID int64, ch RemoteChange, source, origin string, res *PollResult) {
	for _, cm := range ch.Comments {
		s.applyOneComment(ctx, conn, cc, ticketID, ch.RemoteID, cm, source, origin, res)
	}
}

func (s *Service) applyOneComment(ctx context.Context, conn Connector, cc ClientContext, ticketID int64, remoteTicketID string, cm RemoteCommentChange, source, origin string, res *PollResult) {
	c := cc.Connection
	if cm.RemoteCommentID == "" {
		return
	}
	seen, err := hasRemoteComment(ctx, s.o.DB, c.ID, cm.RemoteCommentID)
	if err != nil {
		s.logError("Checking comment ledger:", err)
		return
	}
	if seen {
		// Layer 2 loop guard: already synced (either our own outbound write or seen earlier).
		res.Skipped++
		return
	}
	internal := cm.Internal
	if internal {
		switch c.Mapping.InternalNotes {
		case InternalOff:
			_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, 0, cm.RemoteCommentID, DirIn, s.o.Now().UnixMilli())
			res.Skipped++
			s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeSkipped, "internal notes disabled")
			return
		case InternalPublic:
			internal = false
		}
	}
	body := strings.TrimSpace(cm.Body)
	if body == "" && len(cm.Attachments) == 0 {
		_ = recordCommentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, 0, cm.RemoteCommentID, DirIn, s.o.Now().UnixMilli())
		return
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
	commentID, err := s.o.Tickets.AddComment(ctx, NewLocalComment{
		TicketID: ticketID,
		Author:   clip(author, 200),
		Body:     body,
		Internal: internal,
		Origin:   origin,
		Linked: func(ctx context.Context, id int64) error {
			return recordCommentLink(ctx, s.o.DB, c.ID, ticketID, id, cm.RemoteCommentID, DirIn, now)
		},
	})
	if err != nil {
		res.Failed++
		s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeFailed, err.Error())
		return
	}
	res.Comments++
	s.recordLog(ctx, c.ID, DirIn, source, "comment", ticketID, remoteTicketID, OutcomeOK, "comment synced")
	s.importAttachments(ctx, conn, cc, ticketID, commentID, remoteTicketID, cm, source, origin, res)
}

func (s *Service) importAttachments(ctx context.Context, conn Connector, cc ClientContext, ticketID, commentID int64, remoteTicketID string, cm RemoteCommentChange, source, origin string, res *PollResult) {
	c := cc.Connection
	if !settingBool(c.Settings, "sync_attachments", true) {
		return
	}
	for _, meta := range cm.Attachments {
		if meta.RemoteID == "" {
			continue
		}
		seen, err := hasRemoteAttachment(ctx, s.o.DB, c.ID, meta.RemoteID)
		if err != nil || seen {
			continue
		}
		if meta.Size > MaxAttachmentSize {
			res.Skipped++
			s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeSkipped, meta.Name+" exceeds 25 MB limit")
			continue
		}
		data, err := conn.DownloadAttachment(ctx, cc, remoteTicketID, cm.RemoteCommentID, meta.RemoteID)
		if err != nil {
			res.Failed++
			s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeFailed, fmt.Sprintf("%s: %s", meta.Name, err.Error()))
			continue
		}
		if len(data.Data) == 0 || len(data.Data) > MaxAttachmentSize {
			res.Skipped++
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
		attID, err := s.o.Tickets.Attach(ctx, ticketID, commentID, clip(by, 200), data, origin)
		if err != nil {
			res.Failed++
			s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeFailed, err.Error())
			continue
		}
		_ = recordAttachmentLink(context.WithoutCancel(ctx), s.o.DB, c.ID, ticketID, attID, meta.RemoteID, DirIn, s.o.Now().UnixMilli())
		res.Files++
		s.recordLog(ctx, c.ID, DirIn, source, "attachment", ticketID, remoteTicketID, OutcomeOK, "downloaded "+data.Name)
	}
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
