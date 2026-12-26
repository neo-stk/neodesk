package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// What an alert raised from Wazuh still has to send is work (W72): one
// row of alert_work per step, written in the transaction that makes the
// step necessary, so nothing is lost to a crash and each step is done
// once:
//
//	event         an event into the integrations' queue; its key makes a
//	              second hand-in a no-op
//	ticket        the ticket on the device the imported alert's row names
//	              when it is opened (Options.DeviceNow), with its key
//	              alert_history.ticket_id; the same transaction queues the
//	              ticket's event and audit entry
//	ticket_event  ticket.created of that ticket, by its key
//	audit         an audit entry; one with the same action and details
//	              is not written again
//
// A job of its own works through the work (RunWazuhWorkOnce, under the
// lease wazuh-sync), so switching every import off strands nothing. A
// step is claimed before it is done, so two workers never do one step at
// once. A step that fails is tried again later, up to workTries times
// with a growing pause; then it is marked failed, kept and counted (the
// import's state shows it), and never holds up the others.

// The kinds of work.
const (
	workEvent       = "event"
	workTicket      = "ticket"
	workTicketEvent = "ticket_event"
	workAudit       = "audit"
	// workResponse is a response action of the rule on the alert's device
	workResponse = "response"
)

// workTries is how often a step is tried before it is marked failed;
// workClaim is how long a claimed step is someone's.
const (
	workTries = 8
	workClaim = time.Minute
)

// workBackoff is the pause after the n-th failed try: 5 s, doubled each
// time, at most 10 minutes. Tests lower it.
var workBackoff = func(n int) time.Duration {
	d := 5 * time.Second << min(n-1, 7)
	return min(d, 10*time.Minute)
}

// workEventBody is an event to queue: its JSON leaves the key out, so it
// is kept apart. Source "wazuh" marks what follows from a Wazuh alert.
type workEventBody struct {
	Event  *integrations.Event `json:"event"`
	Key    string              `json:"key"`
	Source string              `json:"source,omitempty"`
}

// workTicketEventBody names a ticket an alert opened.
type workTicketEventBody struct {
	TicketID int64 `json:"ticket_id"`
}

// workAuditBody is an audit entry of the server's own.
type workAuditBody struct {
	Action  string `json:"action"`
	Details string `json:"details"`
	Source  string `json:"source,omitempty"`
}

// RuleResponse is a response action a "Wazuh alert" rule takes on the
// alert's device, as the account that saved the rule's actions last.
type RuleResponse struct {
	RuleID     string `json:"rule_id"`
	RuleName   string `json:"rule_name"`
	Action     string `json:"action"`
	DryRun     bool   `json:"dry_run,omitempty"`
	UntilHours int    `json:"until_hours,omitempty"`
	Account    string `json:"account"`
	// WazuhRow is the imported alert's row, whose device is read again
	// when the action is taken; DeviceID is the device then
	WazuhRow int64  `json:"wazuh_row"`
	DeviceID string `json:"device_id,omitempty"`
	// Alert names the alert in the audit entry
	Alert string `json:"alert"`
	// RuleConnection is the connection the rule names, "" for a rule on
	// every connection (only an account of the whole server makes one);
	// OrgID is its organization when the action is taken, "" for a
	// connection of the server: the device must then be one of that
	// organization's (W102)
	RuleConnection string `json:"rule_connection,omitempty"`
	OrgID          string `json:"org_id,omitempty"`
}

// enqueueWork queues a step of an alert in the caller's transaction.
func enqueueWork(ctx context.Context, tx *store.Tx, alertID int64, connectionID, kind string, body any) error {
	if b, ok := body.(workEventBody); ok && b.Event != nil {
		b.Key = b.Event.Key
		body = b
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO alert_work (alert_id, kind, body, connection_id, created_ms) VALUES (?, ?, ?, ?, ?)`,
		alertID, kind, string(raw), connectionID, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("queue what the alert has to send: %w", err)
	}
	return nil
}

// workItem is a row of alert_work.
type workItem struct {
	id, alertID  int64
	kind, body   string
	connectionID string
	tries        int
	next         int64
}

// RunWazuhWorkOnce does the steps that are due, oldest first, at most
// 100, and answers how many it took. Each is claimed first; a step that
// fails is tried again later or, after its tries, marked failed. The
// error is the first step's that failed.
func (e *Engine) RunWazuhWorkOnce(ctx context.Context) (int, error) {
	db := e.opts.DB
	now := time.Now().UnixMilli()
	rows, err := db.Query(ctx, `SELECT id, alert_id, kind, body, connection_id, tries, next_ms FROM alert_work
		WHERE failed_ms = 0 AND next_ms <= ? ORDER BY id LIMIT 100`, now)
	if err != nil {
		return 0, err
	}
	var items []workItem
	for rows.Next() {
		var it workItem
		if err := rows.Scan(&it.id, &it.alertID, &it.kind, &it.body, &it.connectionID, &it.tries, &it.next); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var first error
	taken := 0
	for _, it := range items {
		// The claim: whoever moves next_ms on does the step
		res, err := db.Exec(ctx, `UPDATE alert_work SET next_ms = ? WHERE id = ? AND next_ms = ? AND failed_ms = 0`,
			time.Now().Add(workClaim).UnixMilli(), it.id, it.next)
		if err != nil {
			return taken, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		taken++
		if err := e.doWork(ctx, it); err != nil {
			if first == nil {
				first = err
			}
			e.failWork(ctx, it, err)
			continue
		}
		if _, err := db.Exec(ctx, `DELETE FROM alert_work WHERE id = ?`, it.id); err != nil && first == nil {
			first = err
		}
	}
	return taken, first
}

// failWork counts a failed try and sets the next, or marks the step
// failed after its tries.
func (e *Engine) failWork(ctx context.Context, it workItem, cause error) {
	tries := it.tries + 1
	msg := cause.Error()
	if len(msg) > 300 {
		// Cut between two characters: PostgreSQL refuses half a one
		msg = strings.ToValidUTF8(msg[:300], "")
	}
	now := time.Now()
	if tries >= workTries {
		_, _ = e.opts.DB.Exec(ctx, `UPDATE alert_work SET tries = ?, failed_ms = ?, error = ? WHERE id = ?`, tries, now.UnixMilli(), msg, it.id)
		e.log.Error("Wazuh alert #" + strconv.FormatInt(it.alertID, 10) + ": " + it.kind + " gave up after " + strconv.Itoa(tries) + " tries: " + msg)
		return
	}
	_, _ = e.opts.DB.Exec(ctx, `UPDATE alert_work SET tries = ?, next_ms = ?, error = ? WHERE id = ?`, tries, now.Add(workBackoff(tries)).UnixMilli(), msg, it.id)
}

// doWork does one step.
func (e *Engine) doWork(ctx context.Context, it workItem) error {
	switch it.kind {
	case workEvent:
		var b workEventBody
		if err := json.Unmarshal([]byte(it.body), &b); err != nil || b.Event == nil {
			return errors.New("the queued event can't be read")
		}
		if e.opts.Integrations == nil {
			return nil
		}
		ev := *b.Event
		ev.Key = b.Key
		return e.opts.Integrations.EmitChecked(auditlog.WithSource(ctx, b.Source), ev)
	case workTicket:
		var tk WazuhTicket
		if err := json.Unmarshal([]byte(it.body), &tk); err != nil {
			return errors.New("the queued ticket can't be read")
		}
		return e.openTicket(auditlog.WithSource(ctx, SourceWazuh), it, tk)
	case workTicketEvent:
		var b workTicketEventBody
		if err := json.Unmarshal([]byte(it.body), &b); err != nil {
			return errors.New("the queued ticket event can't be read")
		}
		if e.opts.TicketEvent == nil {
			return nil
		}
		return e.opts.TicketEvent(auditlog.WithSource(ctx, SourceWazuh), b.TicketID)
	case workResponse:
		var b RuleResponse
		if err := json.Unmarshal([]byte(it.body), &b); err != nil {
			return errors.New("the queued response action can't be read")
		}
		return e.respond(ctx, b)
	case workAudit:
		var b workAuditBody
		if err := json.Unmarshal([]byte(it.body), &b); err != nil {
			return errors.New("the queued audit entry can't be read")
		}
		return e.auditOnce(auditlog.WithSource(ctx, b.Source), b)
	}
	return errors.New("unknown work " + it.kind)
}

// openTicket opens the ticket of a step on the device the imported
// alert's row names now; none when that row or its link went. The ticket,
// its key and its follow-up steps are one transaction (Options.Ticket).
func (e *Engine) openTicket(ctx context.Context, it workItem, tk WazuhTicket) error {
	if e.opts.Ticket == nil || e.opts.DeviceNow == nil {
		return nil
	}
	device, ok, err := e.opts.DeviceNow(ctx, tk.WazuhRow)
	if err != nil {
		return err
	}
	if !ok {
		e.log.Info("Wazuh alert #" + strconv.FormatInt(tk.AlertID, 10) + ": no ticket, its device is no longer linked")
		return nil
	}
	_, err = e.opts.Ticket(ctx, tk, device, func(tx *store.Tx, ticketID int64) error {
		if err := enqueueWork(ctx, tx, tk.AlertID, it.connectionID, workTicketEvent, workTicketEventBody{TicketID: ticketID}); err != nil {
			return err
		}
		details := "Ticket #" + strconv.FormatInt(ticketID, 10) + ": " + tk.Title + " (by alert #" + strconv.FormatInt(tk.AlertID, 10) +
			" of rule #" + tk.RuleID + " " + tk.RuleName + ")"
		return enqueueWork(ctx, tx, tk.AlertID, it.connectionID, workAudit, workAuditBody{Action: "ticket_created", Details: details, Source: SourceWazuh})
	})
	return err
}

// auditOnce writes an audit entry of the server's own unless one with the
// same action and details is there: a step repeated after a crash writes
// it once.
func (e *Engine) auditOnce(ctx context.Context, b workAuditBody) error {
	if e.opts.Audit == nil {
		return nil
	}
	var n int
	if err := e.opts.DB.QueryRow(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND details = ?`, b.Action, b.Details).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	return e.opts.Audit(ctx, b.Action, b.Details)
}

// WazuhWork is what the raised alerts of a connection still have to send
// and what gave up.
type WazuhWork struct {
	Waiting, Failed int64
}

// WazuhWorkOf counts the work of a connection's alerts.
func WazuhWorkOf(ctx context.Context, q store.Querier, connectionID string) (WazuhWork, error) {
	var w WazuhWork
	err := q.QueryRow(ctx, `SELECT COALESCE(SUM(CASE WHEN failed_ms = 0 THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN failed_ms > 0 THEN 1 ELSE 0 END), 0)
		FROM alert_work WHERE connection_id = ?`, connectionID).Scan(&w.Waiting, &w.Failed)
	return w, err
}

// RunWazuhWork does the work every few seconds while lease says this
// instance does it, until ctx ends: all that is due, then a pause.
func (e *Engine) RunWazuhWork(ctx context.Context, every time.Duration, lease func() bool) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if lease == nil || lease() {
			for ctx.Err() == nil {
				n, err := e.RunWazuhWorkOnce(ctx)
				if n == 0 || err != nil {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// respond takes a rule's response action on the device the imported
// alert's row names now. It is tried once: what became of it (taken,
// refused, skipped, capped) is in the log of automatic responses.
func (e *Engine) respond(ctx context.Context, b RuleResponse) error {
	if e.opts.Respond == nil || e.opts.DeviceNow == nil {
		return nil
	}
	device, ok, err := e.opts.DeviceNow(ctx, b.WazuhRow)
	if err != nil {
		return err
	}
	if !ok {
		e.log.Info("Wazuh alert rule #" + b.RuleID + ": no " + b.Action + ", the alert's device is no longer linked")
		return nil
	}
	b.DeviceID = device
	if b.RuleConnection != "" && e.opts.ConnectionOrg != nil {
		org, found, err := e.opts.ConnectionOrg(ctx, b.RuleConnection)
		if err != nil {
			return err
		}
		if !found {
			e.log.Info("Wazuh alert rule #" + b.RuleID + ": no " + b.Action + ", the rule's connection is gone")
			return nil
		}
		b.OrgID = org
	}
	e.opts.Respond(ctx, b)
	return nil
}
