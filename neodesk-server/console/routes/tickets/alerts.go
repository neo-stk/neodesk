package tickets

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// AlertTickets is the alert rules' door into the tickets: a rule that
// asks for it opens a ticket on the device of an alert it sent (a Wazuh
// alert rule, package alerts). The ticket is the staff's, created by
// "alert #<alert>". Its key is alert_history.ticket_id: an alert and rule
// open one ticket, also when two workers try at once. Its event and audit
// entry are steps of the rules' own work, queued in the same transaction,
// so a crash after the ticket is there still sends them.
type AlertTickets struct{ h *handlers }

// NewAlertTickets returns the door. push reaches the computers' chat
// sockets, as for Register.
func NewAlertTickets(d *kit.Deps, push Push) *AlertTickets {
	h := newHandlers(d)
	h.push = push
	return &AlertTickets{h: h}
}

// AlertTicket is the ticket of an alert: the alert (its row in
// alert_history), the rule, the device, the title, the text and the
// priority (low, medium, high, critical; medium for anything else).
type AlertTicket struct {
	AlertID                                        int64
	RuleID, DeviceID, Title, Description, Priority string
}

// alertCreator is created_by of the ticket an alert opened.
func alertCreator(alertID int64) string { return "alert #" + strconv.FormatInt(alertID, 10) }

// errTicketThere ends the transaction of a ticket the alert opened
// before.
var errTicketThere = errors.New("the alert opened its ticket before")

// Open makes the ticket, sets it as the alert's (alert_history.ticket_id)
// and calls after, all in one transaction, and answers the ticket's id. A
// ticket the alert opened before is answered again, and nothing else
// happens: the transaction that opened it queued its event and audit
// entry.
func (a *AlertTickets) Open(ctx context.Context, t AlertTicket, after func(tx *store.Tx, ticketID int64) error) (int64, error) {
	h := a.h
	priority := t.Priority
	if _, known := slaHours[priority]; !known {
		priority = "medium"
	}
	var device any
	if t.DeviceID != "" {
		device = t.DeviceID
	}
	var id int64
	err := h.db.InTx(ctx, func(tx *store.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO tickets (title, description, priority, category, device_id, created_by, assigned_to, sla_due_at)
			VALUES (?, ?, ?, 'general', ?, ?, NULL, ?) RETURNING id`, t.Title, t.Description, priority, device, alertCreator(t.AlertID),
			h.slaDue(priority)).Scan(&id); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, `UPDATE alert_history SET ticket_id = ? WHERE id = ? AND ticket_id IS NULL`, id, t.AlertID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errTicketThere
		}
		if after != nil {
			return after(tx, id)
		}
		return nil
	})
	if errors.Is(err, errTicketThere) {
		var existing sql.NullInt64
		if err := h.db.QueryRow(ctx, `SELECT ticket_id FROM alert_history WHERE id = ?`, t.AlertID).Scan(&existing); err != nil {
			return 0, err
		}
		return existing.Int64, nil
	}
	if err != nil {
		return 0, err
	}
	h.log.Info("#" + strconv.FormatInt(id, 10) + " opened by alert rule #" + t.RuleID)
	return id, nil
}

// CreatedEvent queues ticket.created of a ticket an alert opened, once:
// its key makes a second hand-in a no-op. ctx carries the alert's source
// (auditlog.WithSource), which the event carries too.
func (a *AlertTickets) CreatedEvent(ctx context.Context, ticketID int64) error {
	h := a.h
	if h.d.Integrations == nil {
		return nil
	}
	ev, ok, err := h.ticketEvent(ctx, integrations.TicketCreated, jsbind.Number(float64(ticketID)), "alert", nil)
	if err != nil || !ok {
		return err
	}
	ev.Key = "ticket.created:" + strconv.FormatInt(ticketID, 10)
	return h.d.Integrations.EmitChecked(ctx, ev)
}
