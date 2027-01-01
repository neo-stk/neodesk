package console

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/chat"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/tickets"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securityalerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// wazuhRaiser hands the alerts the Wazuh reader imported to the alert
// rules (wazuh.AlertRaiser), makes the default rule with the first
// import, and counts what the raised alerts still have to send.
type wazuhRaiser struct{ s *Server }

func (r wazuhRaiser) RaiseWazuh(ctx context.Context, list []wazuh.ImportedAlert) (int, map[int64]wazuh.HeldBack, error) {
	if r.s.deps.Alerts == nil {
		return 0, nil, nil
	}
	out := make([]alerts.WazuhAlert, 0, len(list))
	for _, a := range list {
		out = append(out, alerts.WazuhAlert{RowID: a.RowID, Feed: a.Feed, ConnectionID: a.ConnectionID, ConnectionName: a.ConnectionName,
			Manager: a.Manager, AlertID: a.AlertID, TimeMS: a.TimeMS, AgentID: a.AgentID, AgentName: a.AgentName, DeviceID: a.DeviceID, DeviceName: a.DeviceName,
			OrgID: a.OrgID, Level: a.Level, RuleID: a.RuleID, Description: a.Description, Groups: a.Groups, MITRE: a.MITRE,
			AboutNeoDesk: a.AboutNeoDesk, ServerConnection: a.ServerConnection, Late: a.Late})
	}
	n, held, err := r.s.deps.Alerts.RaiseWazuhHeld(ctx, out)
	var rows map[int64]wazuh.HeldBack
	for row, h := range held {
		if rows == nil {
			rows = map[int64]wazuh.HeldBack{}
		}
		rows[row] = wazuh.HeldBack{RuleName: h.RuleName, AfterMS: h.AfterMS, RaisedBy: h.RaisedBy}
	}
	return n, rows, err
}

// ImportSwitchedOn runs with every poll: it makes the default rule the
// first time.
func (r wazuhRaiser) ImportSwitchedOn(ctx context.Context) error {
	id, err := alerts.EnsureDefaultWazuhRule(ctx, r.s.deps.Store)
	if err != nil || id == 0 {
		return err
	}
	if r.s.deps.Audit != nil {
		_ = r.s.deps.Audit.Write(ctx, 0, "alert_rule_created", "Rule: "+alerts.DefaultWazuhRuleName+
			" (#"+strconv.FormatInt(id, 10)+", made when the first Wazuh connection started reading alerts)", "")
	}
	return nil
}

// WorkOf counts what a connection's raised alerts still have to send.
func (r wazuhRaiser) WorkOf(ctx context.Context, connectionID string) (wazuh.AlertWork, error) {
	w, err := alerts.WazuhWorkOf(ctx, r.s.deps.Store, connectionID)
	return wazuh.AlertWork{Waiting: w.Waiting, Failed: w.Failed}, err
}

// openAlertTicket opens the ticket of a Wazuh alert rule that asks for
// one on the device, once per alert and rule.
func (s *Server) openAlertTicket(ctx context.Context, t alerts.WazuhTicket, deviceID string, after func(tx *store.Tx, ticketID int64) error) (int64, error) {
	door := tickets.NewAlertTickets(s.deps, chat.HubOf(s.deps).ToDevice)
	return door.Open(ctx, tickets.AlertTicket{AlertID: t.AlertID, RuleID: t.RuleID, RuleName: t.RuleName, DeviceID: deviceID,
		Title: t.Title, Description: wazuhTicketText(s.deps.Bundle(), t), Priority: t.Priority}, after)
}

// wazuhTicketText writes the text of a ticket a Wazuh alert opened. A
// ticket is one text for everyone who reads it, so it is written in the
// server's default language (DEFAULT_LANGUAGE), as a channel without a
// language of its own is, with the time in the server's time zone; the
// English text without language files or with a queued ticket from
// before the parts were sent.
func wazuhTicketText(b *i18n.Bundle, t alerts.WazuhTicket) string {
	if b == nil || t.WazuhRule == "" || t.TimeMS == 0 {
		return t.Description
	}
	lang := b.DefaultLang
	reader := humanize.ForAccount(humanize.Account{Language: lang})
	key := "wazuh_alerts.ticket_text"
	text := b.Translate(lang, key, i18n.Vars{{Name: "rule", Value: t.WazuhRule}, {Name: "level", Value: reader.Number(float64(t.Level), 0)},
		{Name: "device", Value: t.Where}, {Name: "time", Value: reader.DateTimeZone(time.UnixMilli(t.TimeMS))},
		{Name: "description", Value: t.WazuhText}, {Name: "name", Value: t.RuleName}})
	if text == key {
		return t.Description
	}
	return text
}

// alertTicketEvent queues ticket.created of a ticket an alert opened.
func (s *Server) alertTicketEvent(ctx context.Context, ticketID int64) error {
	return tickets.NewAlertTickets(s.deps, chat.HubOf(s.deps).ToDevice).CreatedEvent(ctx, ticketID)
}

// wazuhDeviceNow reads the device of an imported Wazuh alert as it is
// now.
func (s *Server) wazuhDeviceNow(ctx context.Context, row int64) (string, bool, error) {
	device, _, ok, err := s.deps.Wazuh.AlertDeviceNow(ctx, row)
	return device, ok, err
}

// wazuhConnectionOrg reads a Wazuh connection's organization for a rule's
// automatic actions: "" for a connection of the server, found false for
// one that is gone.
func (s *Server) wazuhConnectionOrg(ctx context.Context, connID string) (string, bool, error) {
	if s.deps.Wazuh == nil {
		return "", false, nil
	}
	c, err := s.deps.Wazuh.Connection(ctx, connID)
	if errors.Is(err, wazuh.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if c.Scope != wazuh.ScopeOrganization {
		return "", true, nil
	}
	return c.OrgID, true, nil
}

// alertRulePaused hears that the brake paused a rule: the maintenance
// gate reads its pauses again.
func (s *Server) alertRulePaused(context.Context, int64) {
	if s.deps.Maintenance != nil {
		s.deps.Maintenance.Invalidate()
	}
}

// serverAudit writes an audit entry of the server itself.
func (s *Server) serverAudit(ctx context.Context, action, details string) error {
	if s.deps.Audit == nil {
		return nil
	}
	return s.deps.Audit.Write(ctx, 0, action, details, "")
}

// noteAudit is serverAudit for entries whose failure changes nothing.
func (s *Server) noteAudit(ctx context.Context, action, details string) {
	_ = s.serverAudit(ctx, action, details)
}

// wazuhRolloutNotice raises the NeoDesk alert of a Wazuh agent rollout
// that stopped, in the console's default language, under the hidden rule
// of its kind (alerts.RuleTypeWazuhRollout): it shows on the Alerts tab
// with the security alerts.
func wazuhRolloutNotice(s *Server) func(ctx context.Context, n wazuh.RolloutNotice) error {
	texts := securityalerts.DefaultTexts(s.deps)
	return func(ctx context.Context, n wazuh.RolloutNotice) error {
		t, _ := texts()
		name := t("wazuh_rollout.alert_rule", nil)
		// The reason in words, never the code
		reason := t("wazuh_rollout.code_"+n.Stop.Code, nil)
		if reason == "wazuh_rollout.code_"+n.Stop.Code {
			reason = t("wazuh_rollout.code_other", nil)
		}
		message := t("wazuh_rollout.alert_message", map[string]any{"connection": n.ConnectionName, "failed": n.Stop.Failed,
			"finished": n.Stop.Finished, "reason": reason})
		if n.Stop.Finished == 0 {
			message = t("wazuh_rollout.alert_message_account", map[string]any{"connection": n.ConnectionName, "reason": reason})
		}
		return s.deps.Store.InTx(ctx, func(tx *store.Tx) error {
			var id sql.NullInt64
			if err := tx.QueryRow(ctx, `SELECT MIN(id) FROM alert_rules WHERE condition_type = ?`, alerts.RuleTypeWazuhRollout).Scan(&id); err != nil {
				return err
			}
			ruleID := id.Int64
			if !id.Valid {
				var err error
				ruleID, err = tx.Insert(ctx, `INSERT INTO alert_rules (name, description, enabled, condition_type, condition_op,
					condition_value, severity, cooldown_secs, notify_emails, created_by)
					VALUES (?, '', `+tx.Pick("0", "FALSE")+`, ?, 'gt', 0, 'warning', 300, '', 'system')`, name, alerts.RuleTypeWazuhRollout)
				if err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, `UPDATE alert_rules SET name = ? WHERE id = ? AND name <> ?`, name, ruleID, name); err != nil {
				return err
			}
			_, err := alerts.CreateAlert(ctx, tx, alerts.NewAlert{RuleID: jsbind.Number(float64(ruleID)), Severity: jsbind.String("warning"),
				Message: jsbind.String(message), TriggeredAt: jsbind.String(time.UnixMilli(int64(n.Stop.At)).UTC().Format("2006-01-02T15:04:05.000Z")),
				OrgID: n.OrgID})
			return err
		})
	}
}
