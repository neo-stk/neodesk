package tickets

import (
	"context"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/ticketsync"
)

// Origins of a ticket change in the integrations' events. Ticket sync
// (integrations part 3) writes its own origin, so a change that came from
// an outside system isn't sent back to it.
const (
	originConsole = "console"
	originDevice  = "device"
)

// emit queues a ticket event for the integrations: the ticket as it is
// now, what changed and, for a comment, the comment. Internal comments
// carry internal: true; receivers decide what to do with them.
func (h *handlers) emit(r *http.Request, ty integrations.Type, id jsbind.Value, origin string, extra map[string]any) {
	h.emitCtx(r.Context(), ty, id, origin, extra)
}

// emitCtx is emit for a change no request made (a mail).
func (h *handlers) emitCtx(ctx context.Context, ty integrations.Type, id jsbind.Value, origin string, extra map[string]any) {
	if h.d.Integrations == nil {
		return
	}
	ev, ok, err := h.ticketEvent(ctx, ty, id, origin, extra)
	if err != nil {
		h.log.Error("Ticket "+id.ToString()+" not read, "+string(ty)+" not sent:", err)
	}
	if ok {
		h.d.Integrations.Emit(ctx, ev)
	}
}

// ticketEvent is the event of a ticket as it is now; ok is false when
// the ticket is gone.
func (h *handlers) ticketEvent(ctx context.Context, ty integrations.Type, id jsbind.Value, origin string, extra map[string]any) (integrations.Event, bool, error) {
	t, err := ticketByID(ctx, h.db, id)
	if err != nil || t == nil {
		return integrations.Event{}, false, err
	}
	data := map[string]any{
		"id": number(t.ID), "title": t.Title, "description": t.Description.String, "status": t.Status.String,
		"priority": t.Priority.String, "category": t.Category.String, "assigned_to": t.AssignedTo.String,
		"created_by": t.CreatedBy, "source": t.Source, "reporter": t.Reporter.String, "origin": origin,
	}
	for k, v := range extra {
		data[k] = v
	}
	ev := integrations.Event{Type: ty, Subject: t.Title, Link: integrations.TicketLink(number(t.ID)), Data: data}
	if t.DeviceID.String != "" {
		ev.Device = &integrations.Device{ID: t.DeviceID.String}
	}
	return ev, true, nil
}

// emitFile tells the ticket sync of a file on a ticket; nobody else hears of
// files.
func (h *handlers) emitFile(ctx context.Context, ticket jsbind.Value, origin string, file jsbind.Cell, name, mimetype string, size int, by string) {
	if h.d.Integrations == nil || h.d.TicketSync == nil {
		return
	}
	ev, ok, err := h.ticketEvent(ctx, integrations.TicketChanged, ticket, origin, map[string]any{
		"changed":    []string{"attachments"},
		"attachment": map[string]any{"id": number(file), "filename": name, "mimetype": mimetype, "size_bytes": size, "uploaded_by": by},
	})
	if err == nil && ok {
		ev.Only = ticketsync.SinkName
		h.d.Integrations.Emit(ctx, ev)
	}
}

// statusEvent is the event of a change: ticket.closed when the status
// became resolved or closed, ticket.changed otherwise.
func statusEvent(old, now string) integrations.Type {
	if old != now && (now == "resolved" || now == "closed") {
		return integrations.TicketClosed
	}
	return integrations.TicketChanged
}
