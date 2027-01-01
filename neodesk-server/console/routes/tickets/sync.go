package tickets

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// Sync is the ticket sync service's door into the tickets
// (ticketsync.Tickets). Writes made through it emit integration events
// with the caller-provided origin ("sync:<connection id>") so the sync
// loop guard never echoes them back to the originating connection.
type Sync struct{ h *handlers }

// NewSync returns the ticket sync bridge. push reaches the computers'
// chat sockets, as for Register.
func NewSync(d *kit.Deps, push Push) *Sync {
	h := newHandlers(d)
	h.push = push
	return &Sync{h: h}
}

func (s *Sync) systemAudit(ctx context.Context, action, details string) {
	if s.h.d.Audit != nil {
		_ = s.h.d.Audit.Write(ctx, 0, action, details, "")
	}
}

func (s *Sync) Find(ctx context.Context, id int64) (*ticketsync.LocalTicket, error) {
	if id <= 0 || id > maxID {
		return nil, nil
	}
	t, err := ticketByID(ctx, s.h.db, idValue(id))
	if err != nil || t == nil {
		return nil, err
	}
	nameDevices(ctx, s.h.db, t)
	return &ticketsync.LocalTicket{
		ID:             id,
		Title:          t.Title,
		Description:    t.Description.String,
		Status:         t.Status.String,
		Priority:       t.Priority.String,
		Category:       t.Category.String,
		DeviceID:       t.DeviceID.String,
		DeviceName:     t.DeviceName,
		CreatedBy:      t.CreatedBy,
		AssignedTo:     t.AssignedTo.String,
		Source:         t.Source,
		Reporter:       t.Reporter.String,
		RequesterEmail: t.RequesterEmail.String,
	}, nil
}

// Open makes a ticket of an external one. Its description is as long as a
// mail's at most.
func (s *Sync) Open(ctx context.Context, req ticketsync.NewLocalTicket) (int64, error) {
	h := s.h
	req.Description = mailintake.CutText(req.Description)
	priority := req.Priority
	if _, known := slaHours[priority]; !known {
		priority = "medium"
	}
	category := req.Category
	if !oneOf(jsbind.String(category), validCategories) {
		category = "general"
	}
	status := req.Status
	if !oneOf(jsbind.String(status), validStatuses) {
		status = "open"
	}
	createdBy := "sync"
	if connID, ok := ticketsync.SyncOrigin(req.Origin); ok && connID != "" {
		createdBy = "sync:" + connID
	}
	assigned := jsbind.Null
	if req.AssignedTo != "" {
		assigned = jsbind.String(req.AssignedTo)
	}
	reporter := jsbind.Null
	if req.Reporter != "" {
		reporter = jsbind.String(req.Reporter)
	}
	email := jsbind.Null
	if req.RequesterEmail != "" {
		email = jsbind.String(req.RequesterEmail)
	}
	cell, err := createTicket(ctx, h.db, newTicket{
		Title:          jsbind.String(req.Title),
		Description:    jsbind.String(req.Description),
		Priority:       jsbind.String(priority),
		Category:       jsbind.String(category),
		DeviceID:       jsbind.Null,
		CreatedBy:      jsbind.String(createdBy),
		AssignedTo:     assigned,
		SLADueAt:       jsbind.String(h.slaDue(priority)),
		Source:         sourceSync,
		Reporter:       reporter,
		RequesterEmail: email,
	})
	if err != nil {
		return 0, err
	}
	if status != "open" {
		_ = updateTicket(ctx, h.db, cell.Value(), []change{{column: "status", value: jsbind.String(status)}})
	}
	id := idOf(cell)
	if req.Linked != nil {
		if err := req.Linked(ctx, id); err != nil {
			_ = deleteTicket(context.WithoutCancel(ctx), h.db, cell.Value())
			return 0, err
		}
	}
	s.systemAudit(ctx, "ticket_created", "Ticket #"+number(cell)+": "+req.Title+" (via ticket sync)")
	h.emitCtx(ctx, integrations.TicketCreated, cell.Value(), req.Origin, nil)
	return id, nil
}

func (s *Sync) Update(ctx context.Context, id int64, patch ticketsync.LocalTicketPatch, origin string) error {
	h := s.h
	t, err := ticketByID(ctx, h.db, idValue(id))
	if err != nil {
		return err
	}
	if t == nil {
		return errTicketGone
	}
	previous := t.Status.String
	var changes []change
	var cols []string
	reopening := false

	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title != "" && jsreq.Length(title) <= maxTitle && title != t.Title {
			changes = append(changes, change{column: "title", value: jsbind.String(title)})
			cols = append(cols, "title")
		}
	}
	if patch.Priority != nil && oneOf(jsbind.String(*patch.Priority), validPriorities) && *patch.Priority != t.Priority.String {
		changes = append(changes, change{column: "priority", value: jsbind.String(*patch.Priority)})
		cols = append(cols, "priority")
	}
	if patch.AssignedTo != nil {
		if *patch.AssignedTo == "" && t.AssignedTo.String != "" {
			changes = append(changes, change{column: "assigned_to", value: jsbind.Null})
			cols = append(cols, "assigned_to")
		} else if *patch.AssignedTo != "" && *patch.AssignedTo != t.AssignedTo.String {
			var n int
			if err := h.db.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, *patch.AssignedTo).Scan(&n); err == nil && n > 0 {
				changes = append(changes, change{column: "assigned_to", value: jsbind.String(*patch.AssignedTo)})
				cols = append(cols, "assigned_to")
			}
		}
	}
	newStatus := previous
	if patch.Status != nil && oneOf(jsbind.String(*patch.Status), validStatuses) && *patch.Status != previous {
		newStatus = *patch.Status
		if closedStatus(previous) && !closedStatus(newStatus) {
			reopening, err = reopenTicket(ctx, h.db, t.id(), newStatus, h.slaDue(t.Priority.String), httpx.ISOTime(h.now()))
			if err != nil {
				return err
			}
			cols = append(cols, "status")
		} else {
			changes = append(changes, change{column: "status", value: jsbind.String(newStatus)})
			cols = append(cols, "status")
		}
	}
	if len(changes) > 0 {
		if err := updateTicket(ctx, h.db, t.id(), changes); err != nil {
			return err
		}
	}
	if len(cols) == 0 {
		return nil
	}
	if newStatus != previous && t.fromDevice() {
		s.tellDeviceCtx(ctx, t, newStatus)
	}
	extra := map[string]any{"changed": cols, "previous_status": previous}
	if reopening {
		s.systemAudit(ctx, "ticket_reopened", "Ticket #"+number(t.ID)+" reopened (was "+previous+") via ticket sync")
		extra["reopened"] = true
	} else {
		s.systemAudit(ctx, "ticket_updated", "Ticket #"+number(t.ID)+" updated via ticket sync: "+strings.Join(cols, ", "))
	}
	h.emitCtx(ctx, statusEvent(previous, newStatus), t.id(), origin, extra)
	return nil
}

// AddComment writes a comment of the external system, as long as a mail's
// text at most.
func (s *Sync) AddComment(ctx context.Context, req ticketsync.NewLocalComment) (int64, error) {
	h := s.h
	req.Body = mailintake.CutText(req.Body)
	t, err := ticketByID(ctx, h.db, idValue(req.TicketID))
	if err != nil {
		return 0, err
	}
	if t == nil {
		return 0, errTicketGone
	}
	from := sourceSync
	if !req.FromAgent {
		from = sourceSyncOther
	}
	cell, err := addComment(ctx, h.db, t.id(), req.Author, req.Body, req.Internal, from)
	if err == nil && req.Linked != nil {
		err = req.Linked(ctx, idOf(cell))
	}
	if err != nil {
		if cell.Value().Truthy() {
			_ = deleteComment(context.WithoutCancel(ctx), h.db, cell.Value(), t.id())
		}
		return 0, err
	}
	forRequester := req.ForRequester && !req.Internal
	if forRequester && t.fromDevice() {
		s.tellDeviceCtx(ctx, t, t.Status.String)
	}
	h.emitCtx(ctx, integrations.TicketCommented, t.id(), req.Origin, map[string]any{
		"comment": map[string]any{"id": number(cell), "author": req.Author, "body": req.Body, "internal": req.Internal, "for_requester": forRequester, "already_mailed": forRequester && req.Mailed},
	})
	return idOf(cell), nil
}

func (s *Sync) Attach(ctx context.Context, ticketID, commentID int64, by string, f ticketsync.AttachmentData, origin string, linked func(ctx context.Context, id int64) error) (int64, error) {
	h := s.h
	t, err := ticketByID(ctx, h.db, idValue(ticketID))
	if err != nil {
		return 0, err
	}
	if t == nil {
		return 0, errTicketGone
	}
	if len(f.Data) == 0 || len(f.Data) > maxAttachmentSize {
		return 0, errors.New("attachment is empty or exceeds 25 MB")
	}
	cid := jsbind.Undefined
	if commentID > 0 {
		cid = idValue(commentID)
	}
	name := httpx.SafeFileName(f.Name)
	cell, err := h.keepFile(ctx, t, name, f.Type, f.Data, by, cid)
	if err != nil {
		return 0, err
	}
	id := idOf(cell)
	if err := linked(ctx, id); err != nil {
		h.takeBackFile(context.WithoutCancel(ctx), cell.Value())
		return 0, err
	}
	h.emitFile(ctx, t.id(), origin, cell, name, f.Type, len(f.Data), by)
	return id, nil
}

func (s *Sync) ReadAttachment(ctx context.Context, attachmentID int64) (*ticketsync.LocalAttachment, error) {
	a, err := attachmentByID(ctx, s.h.db, idValue(attachmentID))
	if err != nil || a == nil {
		return nil, err
	}
	path, err := s.h.confined(a.StoragePath)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // the row is there, the file isn't: nothing to send
	}
	if err != nil {
		return nil, err
	}
	cid := int64(0)
	if a.CommentID.Value().IsNumber() {
		cid = idOf(a.CommentID)
	}
	size := int64(len(data))
	internal := true
	if t, err := ticketByID(ctx, s.h.db, a.TicketID.Value()); err != nil {
		return nil, err
	} else if t != nil {
		if internal, err = s.staffOnly(ctx, t, *a); err != nil {
			return nil, err
		}
	}
	return &ticketsync.LocalAttachment{
		LocalAttachmentMeta: ticketsync.LocalAttachmentMeta{
			ID:         idOf(a.ID),
			CommentID:  cid,
			Filename:   a.Filename,
			Mimetype:   a.Mimetype.String,
			SizeBytes:  size,
			UploadedBy: a.UploadedBy,
			Internal:   internal,
		},
		Data: data,
	}, nil
}

func (s *Sync) TicketAttachments(ctx context.Context, ticketID int64) ([]ticketsync.LocalAttachmentMeta, error) {
	rows, err := ticketAttachments(ctx, s.h.db, idValue(ticketID))
	if err != nil {
		return nil, err
	}
	out := make([]ticketsync.LocalAttachmentMeta, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	t, err := ticketByID(ctx, s.h.db, idValue(ticketID))
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errTicketGone
	}
	for _, a := range rows {
		cid := int64(0)
		if a.CommentID.Value().IsNumber() {
			cid = idOf(a.CommentID)
		}
		sz, _ := strconv.ParseInt(number(a.SizeBytes), 10, 64)
		internal, err := s.staffOnly(ctx, t, a)
		if err != nil {
			return nil, err
		}
		out = append(out, ticketsync.LocalAttachmentMeta{
			ID:         idOf(a.ID),
			CommentID:  cid,
			Filename:   a.Filename,
			Mimetype:   a.Mimetype.String,
			SizeBytes:  sz,
			UploadedBy: a.UploadedBy,
			Internal:   internal,
		})
	}
	return out, nil
}

// staffOnly reports whether the person who asked for help doesn't get to see
// a file: one of an internal note, or one on the ticket itself that neither
// their computer nor their mail brought. A file staff put on the ticket itself
// stays with staff (deviceSees).
func (s *Sync) staffOnly(ctx context.Context, t *ticket, a attachment) (bool, error) {
	if a.CommentID.Value().IsNumber() {
		var public int
		err := s.h.db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_comments WHERE id = ? AND `+s.h.db.Pick("COALESCE(is_internal, 0) = 0", "NOT COALESCE(is_internal, FALSE)"),
			idOf(a.CommentID)).Scan(&public)
		return public == 0, err
	}
	if t.DeviceID.String != "" && a.UploadedBy == agentName(t.DeviceID.String) {
		return false, nil
	}
	if t.Source != sourceMail || !t.Reporter.Valid || a.UploadedBy != t.Reporter.String {
		return true, nil
	}
	// A sender may call themselves like an account here
	var accounts int
	err := s.h.db.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, a.UploadedBy).Scan(&accounts)
	return accounts > 0, err
}

func (s *Sync) UserByEmail(ctx context.Context, email string) (string, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", nil
	}
	var username string
	err := s.h.db.QueryRow(ctx, `SELECT username FROM users WHERE LOWER(email) = LOWER(?) LIMIT 1`, email).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return username, err
}

func (s *Sync) UserEmail(ctx context.Context, username string) (string, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return "", nil
	}
	var email sql.NullString
	err := s.h.db.QueryRow(ctx, `SELECT email FROM users WHERE username = ? LIMIT 1`, username).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(email.String), err
}

func (s *Sync) UserDisplayName(ctx context.Context, username string) string {
	username = strings.TrimSpace(username)
	if username == "" {
		return ""
	}
	var first, last sql.NullString
	if err := s.h.db.QueryRow(ctx, `SELECT first_name, last_name FROM users WHERE username = ? LIMIT 1`, username).Scan(&first, &last); err != nil {
		return username
	}
	return people.Name(first.String, last.String, username)
}

func (s *Sync) tellDeviceCtx(ctx context.Context, t *ticket, status string) {
	if err := markDeviceRead(ctx, s.h.db, t.id(), false); err != nil {
		s.h.log.Error("Mark ticket #"+number(t.ID)+" unread for its device:", err)
	}
	if s.h.push != nil && t.DeviceID.String != "" {
		s.h.push(t.DeviceID.String, "ticket.updated", map[string]any{"ticket_id": t.ID, "status": status, "unread": true})
	}
}

// MayRead reports whether the request's account may read the ticket; false
// also when there is none.
func MayRead(d *kit.Deps, r *http.Request, id int64) (bool, error) {
	if id <= 0 || id > maxID {
		return false, nil
	}
	h := &handlers{d: d, db: d.Store}
	t, err := h.readable(r, idValue(id))
	return t != nil, err
}
