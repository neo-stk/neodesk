package integrations

import (
	"context"
	"errors"
	"strings"
	"time"

	"database/sql"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Many alerts of one rule within a short time are collected: CollectAfter
// of them within CollectWindow go out one by one, and what comes on top is
// listed in one message once the first of it has waited CollectWindow. The
// alert mails (console/alerts) count by the same two numbers.
const (
	CollectAfter  = 10
	CollectWindow = 5 * time.Minute
	// CollectListed is how many alerts a list for a channel names; the
	// rest are counted.
	CollectListed = 20
)

// Alerts are collected per notification channel, after Targets decided
// which alerts the channel gets: so a list never holds one that the channel
// wouldn't get alone. Webhooks and the other sinks, which programs read,
// and the workflows get every alert by itself.
//
// A row of integration_collected stands for the delivery of an alert to a
// channel. One that waits is a pending delivery like any other, due when
// its time to wait is over. The first that is due takes the others of its
// rule and channel along (leader) and sends the list; they end as skipped.
// The list is made from the rows, so a retry sends the same one.

// collectRule is the rule an event is collected by, "" for an event that
// always goes out by itself. Alerts from another system (Wazuh) have a
// brake of their own.
func collectRule(ev Event) string {
	if ev.Type != AlertRaised || ev.Source != "" {
		return ""
	}
	rule, _ := ev.Data["rule_id"].(string)
	return rule
}

// collect notes the delivery of an alert to a channel and answers when it
// is due: now, or when its list goes out.
func (s *Service) collect(ctx context.Context, q store.Querier, delivery, target, rule string, now int64) (due int64, err error) {
	var kind string
	if err := q.QueryRow(ctx, `SELECT kind FROM integration_targets WHERE id = ?`, target).Scan(&kind); err != nil || kind == KindWebhook {
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return now, err
	}
	var n int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM integration_collected WHERE target_id = ? AND rule_id = ? AND created_ms > ?`,
		target, rule, now-CollectWindow.Milliseconds()).Scan(&n); err != nil {
		return now, err
	}
	waits := 0
	due = now
	if n >= CollectAfter {
		waits, due = 1, now+CollectWindow.Milliseconds()
	}
	_, err = q.Exec(ctx, `INSERT INTO integration_collected (delivery_id, target_id, rule_id, created_ms, waits, leader)
		VALUES (?, ?, ?, ?, ?, '') ON CONFLICT DO NOTHING`, delivery, target, rule, now, waits)
	return due, err
}

// collected makes the list a due delivery sends in place of its own alert.
// ok is false for a delivery that goes out as it is; taken is true for one
// another delivery's list holds, which has nothing to send any more.
func (s *Service) collected(ctx context.Context, d *Delivery, ev Event) (list Event, ok, taken bool, err error) {
	if collectRule(ev) == "" {
		return ev, false, false, nil
	}
	var rule, leader string
	var waits int
	err = s.o.DB.QueryRow(ctx, `SELECT rule_id, waits, leader FROM integration_collected WHERE delivery_id = ?`, d.ID).Scan(&rule, &waits, &leader)
	if errors.Is(err, sql.ErrNoRows) || err == nil && waits == 0 {
		return ev, false, false, nil
	}
	if err != nil {
		return ev, false, false, err
	}
	if leader == "" {
		err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			now := ms(s.o.Now())
			if _, err := tx.Exec(ctx, `UPDATE integration_collected SET leader = ? WHERE target_id = ? AND rule_id = ? AND waits = 1 AND leader = ''`,
				d.ID, d.TargetID, rule); err != nil {
				return err
			}
			// another instance may have taken this one meanwhile
			if err := tx.QueryRow(ctx, `SELECT leader FROM integration_collected WHERE delivery_id = ?`, d.ID).Scan(&leader); err != nil || leader != d.ID {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE integration_deliveries SET status = 'skipped', last_error = ?, updated_ms = ?
				WHERE status = 'pending' AND id <> ? AND id IN (SELECT delivery_id FROM integration_collected WHERE leader = ?)`,
				"sent in the list of "+d.ID, now, d.ID, d.ID)
			return err
		})
		if err != nil {
			return ev, false, false, err
		}
	}
	if leader != d.ID {
		return ev, false, true, nil
	}
	list, err = s.collectedList(ctx, d, ev)
	return list, err == nil, false, err
}

func (s *Service) collectedList(ctx context.Context, d *Delivery, first Event) (Event, error) {
	t, err := loadTarget(ctx, s.o.DB, d.TargetID)
	if err != nil {
		return first, err
	}
	// only the devices the channel is limited to now
	var devices map[string]bool
	if t.ScopeType != ScopeAll {
		if devices, err = s.scopeDevices(ctx, t); err != nil {
			return first, err
		}
	}
	rows, err := s.o.DB.Query(ctx, `SELECT e.id, e.device_id FROM integration_collected c JOIN integration_deliveries d ON d.id = c.delivery_id
		JOIN integration_events e ON e.id = d.event_id WHERE c.leader = ? ORDER BY c.created_ms, c.delivery_id`, d.ID)
	if err != nil {
		return first, err
	}
	var ids []string
	count := 0
	for rows.Next() {
		var id, device string
		if err := rows.Scan(&id, &device); err != nil {
			rows.Close()
			return first, err
		}
		if devices != nil && !devices[device] {
			continue
		}
		if count++; count <= CollectListed {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return first, err
	}
	alerts := make([]any, 0, len(ids))
	for _, id := range ids {
		ev, err := loadEvent(ctx, s.o.DB, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return first, err
		}
		item := map[string]any{"data": ev.Data, "message": ev.Data["message"], "severity": ev.Data["severity"], "triggered_at": ev.Data["triggered_at"]}
		if ev.Device != nil {
			item["device_id"], item["device_name"] = ev.Device.ID, ev.Device.Name
		}
		alerts = append(alerts, item)
	}
	link := AlertsLink()
	if base := s.BaseURL(); base != "" {
		link = base + link
	} else {
		link = ""
	}
	return Event{
		ID: first.ID, Type: AlertSummary, OccurredAt: first.OccurredAt, Subject: first.Subject, Link: link,
		Data: map[string]any{"rule_id": first.Data["rule_id"], "rule_name": first.Data["rule_name"], "severity": first.Data["severity"],
			"collected": true, "count": float64(count), "alerts": alerts, "text": strings.TrimSpace(first.Subject)},
	}, nil
}

// uncollect lets a delivery that ended in another one's list go out by
// itself, when somebody sends it again.
func (s *Service) uncollect(ctx context.Context, id string) error {
	_, err := s.o.DB.Exec(ctx, `UPDATE integration_collected SET waits = 0, leader = '' WHERE delivery_id = ? AND leader <> ?`, id, id)
	return err
}
