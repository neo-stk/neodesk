package tickets

import (
	"context"
	"errors"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
)

// Mail is the mail intake's door into the tickets (mailintake.Tickets):
// a mail to a mailbox opens a ticket with the source "mail", and a reply
// becomes a public comment from "mail". Such a ticket keeps the sender's
// name as its reporter and their address as requester_email; created_by
// is "mail:" and the address.
//
// What a mail does is written as the events of the integrations with the
// origin the intake names ("mail:<mailbox id>"), and to the audit log as
// the server's own entry, since no account did it.
type Mail struct{ h *handlers }

// NewMail returns the door. push reaches the computers' chat sockets, as
// for Register.
func NewMail(d *kit.Deps, push Push) *Mail {
	h := newHandlers(d)
	h.push = push
	return &Mail{h: h}
}

// mailCreator is created_by of a ticket a mail opened.
func mailCreator(address string) string { return "mail:" + address }

func idValue(id int64) jsbind.Value { return jsbind.Number(float64(id)) }

func idOf(cell jsbind.Cell) int64 {
	n, _ := strconv.ParseInt(number(cell), 10, 64)
	return n
}

// systemAudit writes an audit entry of the server's own.
func (m *Mail) systemAudit(ctx context.Context, action, details string) {
	if m.h.d.Audit != nil {
		_ = m.h.d.Audit.Write(ctx, 0, action, details, "")
	}
}

// Find gives the ticket, nil when there is none.
func (m *Mail) Find(ctx context.Context, id int64) (*mailintake.Ticket, error) {
	if id <= 0 || id > maxID {
		return nil, nil
	}
	t, err := ticketByID(ctx, m.h.db, idValue(id))
	if err != nil || t == nil {
		return nil, err
	}
	return &mailintake.Ticket{ID: id, Title: t.Title, Status: t.Status.String, Email: t.RequesterEmail.String, Reporter: t.Reporter.String}, nil
}

// Open makes the ticket of a mail and answers its number.
func (m *Mail) Open(ctx context.Context, n mailintake.NewTicket) (int64, error) {
	h := m.h
	priority := n.Priority
	if _, known := slaHours[priority]; !known {
		priority = "medium"
	}
	category := n.Category
	if !oneOf(jsbind.String(category), validCategories) {
		category = "general"
	}
	cell, err := createTicket(ctx, h.db, newTicket{
		Title:          jsbind.String(n.Title),
		Description:    jsbind.String(n.Description),
		Priority:       jsbind.String(priority),
		Category:       jsbind.String(category),
		DeviceID:       jsbind.Null,
		CreatedBy:      jsbind.String(mailCreator(n.Email)),
		AssignedTo:     jsbind.Null,
		SLADueAt:       jsbind.String(h.slaDue(priority)),
		Source:         sourceMail,
		Reporter:       jsbind.String(n.Reporter),
		RequesterEmail: jsbind.String(n.Email),
	})
	if err != nil {
		return 0, err
	}
	id := idOf(cell)
	if n.Linked != nil {
		if err := n.Linked(ctx, id); err != nil {
			// A ticket nothing knows of would be opened again by the next
			// poll: take it back
			_ = deleteTicket(ctx, h.db, cell.Value())
			return 0, err
		}
	}
	m.systemAudit(ctx, "ticket_created", "Ticket #"+number(cell)+": "+n.Title+" (by mail from "+n.Email+")")
	h.emitCtx(ctx, integrations.TicketCreated, cell.Value(), n.Origin, nil)
	h.log.Info("#" + number(cell) + " opened by a mail from " + n.Email)
	return id, nil
}

var errTicketGone = errors.New("the ticket is gone")

// Reply adds a mail to its ticket as a public comment. A ticket that was
// resolved or closed is open again after it; reopened says so.
func (m *Mail) Reply(ctx context.Context, r mailintake.Reply) (int64, bool, error) {
	h := m.h
	t, err := ticketByID(ctx, h.db, idValue(r.TicketID))
	if err != nil {
		return 0, false, err
	}
	if t == nil {
		return 0, false, errTicketGone
	}
	cell, err := addComment(ctx, h.db, t.id(), r.Author, r.Body, false, sourceMail)
	if err == nil && r.Linked != nil {
		err = r.Linked(ctx, idOf(cell))
	}
	if err != nil {
		// The next poll writes the comment again: take this one back
		_ = deleteComment(ctx, h.db, cell.Value(), t.id())
		return 0, false, err
	}
	h.emitCtx(ctx, integrations.TicketCommented, t.id(), r.Origin, map[string]any{
		"comment": map[string]any{"id": number(cell), "author": r.Author, "body": r.Body, "internal": false},
	})
	previous := t.Status.String
	reopened := closedStatus(previous)
	if reopened {
		reopened, err = reopenTicket(ctx, h.db, t.id(), "open", h.slaDue(t.Priority.String), httpx.ISOTime(h.now()))
		if err != nil {
			// the comment stands; staff see it on the closed ticket
			h.log.Error("Reopen #"+number(t.ID)+" after a mail:", err)
			return idOf(cell), false, nil
		}
	}
	if reopened {
		m.systemAudit(ctx, "ticket_reopened", "Ticket #"+number(t.ID)+" reopened (was "+previous+") by a mail from "+r.Email)
		h.emitCtx(ctx, integrations.TicketChanged, t.id(), r.Origin, map[string]any{
			"changed": []string{"status"}, "previous_status": previous, "reopened": true,
		})
		h.log.Info("#" + number(t.ID) + " reopened by a mail from " + r.Email)
	}
	return idOf(cell), reopened, nil
}

// Attach keeps a file of a mail with its ticket, under the rules of an
// upload: the cleaned name, 25 MB at most.
func (m *Mail) Attach(ctx context.Context, ticket, comment int64, by string, f mailintake.File) error {
	t, err := ticketByID(ctx, m.h.db, idValue(ticket))
	if err != nil {
		return err
	}
	if t == nil {
		return errTicketGone
	}
	if len(f.Data) == 0 || len(f.Data) > maxAttachmentSize {
		return errors.New("the file is empty or larger than " + humanize.System(time.UTC).Bytes(mailintake.MaxFileSize))
	}
	commentID := jsbind.Undefined
	if comment > 0 {
		commentID = idValue(comment)
	}
	name := safeName(f.Name)
	cell, err := m.h.keepFile(ctx, t, name, f.Type, f.Data, by, commentID)
	if err == nil {
		m.h.emitCtx(ctx, integrations.TicketChanged, t.id(), "mail", map[string]any{
			"changed": []string{"attachments"},
			"attachment": map[string]any{
				"id": number(cell), "filename": name, "mimetype": f.Type, "size_bytes": len(f.Data), "uploaded_by": by,
			},
		})
	}
	return err
}
