package channels

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// channel_rule_targets says which channels an alert rule's alerts go to,
// besides the channels that take every alert (they subscribe to
// alert.raised). A row whose rule or channel is gone is ignored and
// removed when its rule is next saved or deleted.
var ruleTables = []string{
	`CREATE TABLE IF NOT EXISTS channel_rule_targets (
		rule_id TEXT NOT NULL,
		target_id TEXT NOT NULL,
		PRIMARY KEY (rule_id, target_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_channel_rule_targets_target ON channel_rule_targets(target_id)`,
}

// Ensure creates the channels' table when it is missing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range ruleTables {
		if _, err := db.Exec(ctx, t); err != nil {
			return fmt.Errorf("channels: %w", err)
		}
	}
	return nil
}

// MaxRuleChannels is how many channels one rule can name.
const MaxRuleChannels = 20

// RuleChannels are the ids of the channels of a rule that still exist, in
// the order of their names.
func RuleChannels(ctx context.Context, db *store.DB, ruleID string) ([]string, error) {
	all, err := AllRuleChannels(ctx, db)
	if err != nil {
		return nil, err
	}
	if ids := all[ruleID]; ids != nil {
		return ids, nil
	}
	return []string{}, nil
}

// AllRuleChannels are the channels of every rule that has some: rule id to
// channel ids.
func AllRuleChannels(ctx context.Context, db *store.DB) (map[string][]string, error) {
	rows, err := db.Query(ctx, `SELECT r.rule_id, r.target_id FROM channel_rule_targets r
		JOIN integration_targets t ON t.id = r.target_id ORDER BY r.rule_id, LOWER(t.name), t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var rule, target string
		if err := rows.Scan(&rule, &target); err != nil {
			return nil, err
		}
		out[rule] = append(out[rule], target)
	}
	return out, rows.Err()
}

// SetRuleChannels replaces the channels of a rule. Every id has to be a
// notification channel that exists; ids given twice count once. It
// answers the ids as stored.
func SetRuleChannels(ctx context.Context, s *integrations.Service, ruleID string, ids []string) ([]string, error) {
	db := s.DB()
	seen := map[string]bool{}
	var clean []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		t, err := s.Target(ctx, id)
		if errors.Is(err, integrations.ErrNotFound) || err == nil && !IsKind(t.Kind) {
			return nil, invalid("channels", "Pick notification channels that exist.")
		}
		if err != nil {
			return nil, err
		}
		clean = append(clean, id)
	}
	if len(clean) > MaxRuleChannels {
		return nil, invalid("channels", "A rule can name at most 20 channels.")
	}
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM channel_rule_targets WHERE rule_id = ?`, ruleID); err != nil {
			return err
		}
		for _, id := range clean {
			if _, err := tx.Exec(ctx, `INSERT INTO channel_rule_targets (rule_id, target_id) VALUES (?, ?)`, ruleID, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return RuleChannels(ctx, db, ruleID)
}

// ForgetRule removes the channels of a rule that was deleted.
func ForgetRule(ctx context.Context, db *store.DB, ruleID string) {
	_, _ = db.Exec(ctx, `DELETE FROM channel_rule_targets WHERE rule_id = ?`, ruleID)
}

// Router names the channels an event goes to without their subscribing to
// it: for an alert the channels of the rule that raised it, for a
// workflow's "Send alert" and "Send message" steps the channels picked in
// the step. Register it with integrations.Service.AddRouter.
func Router(db *store.DB) integrations.Router {
	return func(ctx context.Context, ev integrations.Event) []string {
		switch ev.Type {
		case integrations.AlertRaised, integrations.AlertSummary:
			rule := str(ev.Data["rule_id"])
			if rule == "" {
				return nil
			}
			ids, err := RuleChannels(ctx, db, rule)
			if err != nil {
				return nil
			}
			return ids
		case integrations.WorkflowAlert, integrations.WorkflowMessage:
			return list(ev.Data["channels"])
		}
		return nil
	}
}

// stringList is list for any list of texts in an event's data.
func stringList(v any) []string { return list(v) }

// list reads a list of ids from an event's data: a JSON list, or one text
// with commas.
func list(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if s := str(item); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range x {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case string:
		for _, s := range strings.Split(x, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// Name is a channel as the pickers show it: no settings, no secrets.
type Name struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"`
	// ScopeType and ScopeID are the organization or device group the
	// channel is limited to, ScopeName its name; "" for no limit.
	ScopeType string `json:"scope_type"`
	ScopeID   string `json:"scope_id"`
	ScopeName string `json:"scope_name"`
}

// Reach reports whether an account may send to a channel; nil lets every
// channel through.
type Reach func(t *integrations.Target) (bool, error)

// Names are the notification channels within reach, by name.
func Names(ctx context.Context, s *integrations.Service, reach Reach) ([]Name, error) {
	ts, err := s.Targets(ctx, Kinds...)
	if err != nil {
		return nil, err
	}
	out := make([]Name, 0, len(ts))
	for _, t := range ts {
		if reach != nil {
			ok, err := reach(t)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		n := Name{ID: t.ID, Name: t.Name, Kind: t.Kind, Enabled: t.Enabled, ScopeType: t.ScopeType, ScopeID: t.ScopeID}
		if t.ScopeType != integrations.ScopeAll {
			if n.ScopeName, err = scopeName(ctx, s.DB(), t); err != nil {
				return nil, err
			}
		}
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// scopeName is the name of a channel's organization or device group, its
// id when it is gone.
func scopeName(ctx context.Context, db *store.DB, t *integrations.Target) (string, error) {
	query := `SELECT COALESCE(name, '') FROM organizations WHERE id = ?`
	if t.ScopeType == integrations.ScopeDeviceGroup {
		query = `SELECT COALESCE(name, '') FROM device_groups WHERE CAST(id AS TEXT) = ?`
	}
	var name string
	err := db.QueryRow(ctx, query, t.ScopeID).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if name == "" {
		name = t.ScopeID
	}
	return name, nil
}

// Unfit are the ids whose channel gets nothing from a workflow step of the
// organization (empty for none) about the devices, because of what the
// channel is limited to.
func Unfit(ctx context.Context, s *integrations.Service, ids []string, org string, devices []string) ([]string, error) {
	ev := integrations.Event{Type: integrations.WorkflowMessage, OrganizationID: org,
		Data: map[string]any{"devices": strings.Join(devices, ", ")}}
	var out []string
	for _, id := range ids {
		t, err := s.Target(ctx, id)
		if errors.Is(err, integrations.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		takes, err := s.Takes(ctx, t, ev)
		if err != nil {
			return nil, err
		}
		if !takes {
			out = append(out, id)
		}
	}
	return out, nil
}

// Outside are the ids that name a channel out of reach, or an integration
// that is no channel. An id that names nothing is none: nothing is sent to
// it.
func Outside(ctx context.Context, s *integrations.Service, ids []string, reach Reach) ([]string, error) {
	if reach == nil {
		return nil, nil
	}
	var out []string
	for _, id := range ids {
		t, err := s.Target(ctx, id)
		if errors.Is(err, integrations.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ok := IsKind(t.Kind)
		if ok {
			if ok, err = reach(t); err != nil {
				return nil, err
			}
		}
		if !ok {
			out = append(out, id)
		}
	}
	return out, nil
}
