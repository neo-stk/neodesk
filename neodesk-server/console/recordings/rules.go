package recordings

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The modes of a rule.
const (
	// ModeOff: sessions are never recorded.
	ModeOff = "off"
	// ModeOnRequest: the person who connects may record the session.
	ModeOnRequest = "on_request"
	// ModeAlways: every session is recorded, and a session doesn't start
	// when its recording can't.
	ModeAlways = "always"
)

// The scopes of a rule, from the widest to the narrowest.
const (
	ScopeServer = "server"
	ScopeOrg    = "org"
	ScopeGroup  = "group"
	ScopeDevice = "device"
)

// The watermark values of a rule: on, off, or "" for the wider rule's.
const (
	WatermarkOn  = "on"
	WatermarkOff = "off"
)

// DefaultMode is the mode where no rule says anything: as before server
// recordings, the person who connects may record.
const DefaultMode = ModeOnRequest

// DefaultRetentionDays is how long recordings are kept where no rule
// says: 90 days. 0 keeps them until someone deletes them.
const DefaultRetentionDays = 90

// MaxRetentionDays is the longest retention a rule takes (ten years).
const MaxRetentionDays = 3650

// Rule is one rule: the mode for its scope, whether the browser viewer
// shows the watermark (on, off, "" for the wider rule's), and for the
// server and an organization the retention in days (nil: the wider
// rule's).
type Rule struct {
	Scope         string          `json:"scope"`
	ScopeID       string          `json:"scope_id"`
	Mode          string          `json:"mode"`
	Watermark     string          `json:"watermark"`
	RetentionDays *int64          `json:"retention_days"`
	UpdatedMS     httpx.MilliTime `json:"updated_at"`
	UpdatedBy     string          `json:"updated_by"`
}

// ValidMode says a mode is one of the three; "" (no mode, only a
// retention) is valid for the server and organizations.
func ValidMode(mode string) bool {
	return mode == ModeOff || mode == ModeOnRequest || mode == ModeAlways
}

// ValidWatermark says a watermark is on, off or "" (the wider rule's).
func ValidWatermark(w string) bool {
	return w == "" || w == WatermarkOn || w == WatermarkOff
}

// ValidScope says a scope is one of the four.
func ValidScope(scope string) bool {
	return scope == ScopeServer || scope == ScopeOrg || scope == ScopeGroup || scope == ScopeDevice
}

// Rules lists every rule, the widest scope first.
func (s *Service) Rules(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.Query(ctx, `SELECT scope, scope_id, mode, watermark, retention_days, updated_ms, updated_by FROM recording_rules`)
	if err != nil {
		return nil, fmt.Errorf("recordings: rules: %w", err)
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		var r Rule
		var days sql.NullInt64
		if err := rows.Scan(&r.Scope, &r.ScopeID, &r.Mode, &r.Watermark, &days, &r.UpdatedMS, &r.UpdatedBy); err != nil {
			return nil, err
		}
		if days.Valid {
			d := days.Int64
			r.RetentionDays = &d
		}
		out = append(out, r)
	}
	order := map[string]int{ScopeServer: 0, ScopeOrg: 1, ScopeGroup: 2, ScopeDevice: 3}
	slices.SortFunc(out, func(a, b Rule) int {
		if d := order[a.Scope] - order[b.Scope]; d != 0 {
			return d
		}
		switch {
		case a.ScopeID < b.ScopeID:
			return -1
		case a.ScopeID > b.ScopeID:
			return 1
		}
		return 0
	})
	return out, rows.Err()
}

// SetRule saves a rule (a new one or a change). A rule with no mode, no
// watermark and no retention is deleted.
func (s *Service) SetRule(ctx context.Context, r Rule) error {
	if !ValidScope(r.Scope) {
		return &SettingsProblem{"scope", "must be server, org, group or device"}
	}
	if r.Scope == ScopeServer {
		r.ScopeID = ""
	} else if r.ScopeID == "" {
		return &SettingsProblem{"scope_id", "is missing"}
	}
	if r.Mode != "" && !ValidMode(r.Mode) {
		return &SettingsProblem{"mode", "must be off, on_request or always"}
	}
	if !ValidWatermark(r.Watermark) {
		return &SettingsProblem{"watermark", "must be on or off, or left out for the wider rule's"}
	}
	if r.RetentionDays != nil {
		if r.Scope != ScopeServer && r.Scope != ScopeOrg {
			return &SettingsProblem{"retention_days", "is set for the server or an organization only"}
		}
		if *r.RetentionDays < 0 || *r.RetentionDays > MaxRetentionDays {
			return &SettingsProblem{"retention_days", fmt.Sprintf("must be from 0 to %d", MaxRetentionDays)}
		}
	}
	if r.Mode == "" && r.Watermark == "" && r.RetentionDays == nil {
		return s.DeleteRule(ctx, r.Scope, r.ScopeID)
	}
	var days any
	if r.RetentionDays != nil {
		days = *r.RetentionDays
	}
	_, err := s.db.Exec(ctx, `INSERT INTO recording_rules (scope, scope_id, mode, watermark, retention_days, updated_ms, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, scope_id) DO UPDATE SET mode = excluded.mode, watermark = excluded.watermark,
			retention_days = excluded.retention_days, updated_ms = excluded.updated_ms, updated_by = excluded.updated_by`,
		r.Scope, r.ScopeID, r.Mode, r.Watermark, days, s.now().UnixMilli(), r.UpdatedBy)
	if err != nil {
		return fmt.Errorf("recordings: save rule: %w", err)
	}
	return nil
}

// DeleteRule removes a rule; none is no error.
func (s *Service) DeleteRule(ctx context.Context, scope, scopeID string) error {
	if scope == ScopeServer {
		scopeID = ""
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM recording_rules WHERE scope = ? AND scope_id = ?`, scope, scopeID); err != nil {
		return fmt.Errorf("recordings: delete rule: %w", err)
	}
	return nil
}

// Target is a device as the rules see it: its ID, its organizations and
// the GUIDs of its device groups.
type Target struct {
	DeviceID string
	OrgIDs   []string
	Groups   []string
}

// Resolved is the rule in force for a device.
type Resolved struct {
	// Mode is off, on_request or always.
	Mode string `json:"mode"`
	// Source is the scope the mode comes from: device, group, org, server,
	// or default when no rule says.
	Source string `json:"source"`
	// SourceID is the device, group or organization it comes from.
	SourceID string `json:"source_id,omitempty"`
	// RetentionDays is how long the device's recordings are kept, 0 for
	// until someone deletes them.
	RetentionDays int64 `json:"retention_days"`
	// Watermark: the browser viewer draws the operator's name, the time
	// and the device ID over the picture and into its recording.
	Watermark bool `json:"watermark"`
}

// strictness orders the modes: where a device is in several groups or
// organizations with different modes, the strictest one counts.
var strictness = map[string]int{ModeOff: 0, ModeOnRequest: 1, ModeAlways: 2}

// Resolve is the rule in force for a device: the device's own rule, else
// the strictest of its groups' rules, else the strictest of its
// organizations', else the server's, else DefaultMode. The retention is
// that of the first organization, which its recordings are filed under,
// else the server's, else DefaultRetentionDays. The watermark is resolved
// on its own the same way: the device's, else its groups', else its
// organizations' (on wins over off), else the server's, else off.
func (s *Service) Resolve(ctx context.Context, t Target) (Resolved, error) {
	rules, err := s.Rules(ctx)
	if err != nil {
		return Resolved{}, err
	}
	return ResolveRules(rules, t), nil
}

// ResolveRules is Resolve on a list of rules.
func ResolveRules(rules []Rule, t Target) Resolved {
	find := func(scope, id string) *Rule {
		for i := range rules {
			if rules[i].Scope == scope && rules[i].ScopeID == id {
				return &rules[i]
			}
		}
		return nil
	}
	out := Resolved{Mode: DefaultMode, Source: "default", RetentionDays: DefaultRetentionDays}
	out.Watermark = watermarkOf(rules, t, find)
	if r := find(ScopeServer, ""); r != nil && r.RetentionDays != nil {
		out.RetentionDays = *r.RetentionDays
	}
	if len(t.OrgIDs) > 0 {
		if r := find(ScopeOrg, t.OrgIDs[0]); r != nil && r.RetentionDays != nil {
			out.RetentionDays = *r.RetentionDays
		}
	}
	if r := find(ScopeDevice, t.DeviceID); t.DeviceID != "" && r != nil && r.Mode != "" {
		out.Mode, out.Source, out.SourceID = r.Mode, ScopeDevice, t.DeviceID
		return out
	}
	strictestOf := func(scope string, ids []string) *Rule {
		var out *Rule
		for _, id := range ids {
			if r := find(scope, id); r != nil && r.Mode != "" && (out == nil || strictness[r.Mode] > strictness[out.Mode]) {
				out = r
			}
		}
		return out
	}
	if group := strictestOf(ScopeGroup, t.Groups); group != nil {
		out.Mode, out.Source, out.SourceID = group.Mode, ScopeGroup, group.ScopeID
		return out
	}
	if org := strictestOf(ScopeOrg, t.OrgIDs); org != nil {
		out.Mode, out.Source, out.SourceID = org.Mode, ScopeOrg, org.ScopeID
		return out
	}
	if r := find(ScopeServer, ""); r != nil && r.Mode != "" {
		out.Mode, out.Source = r.Mode, ScopeServer
	}
	return out
}

// watermarkOf is the watermark in force for a device: the device's rule,
// else its groups', else its organizations' (on wins over off), else the
// server's, else off.
func watermarkOf(rules []Rule, t Target, find func(scope, id string) *Rule) bool {
	if r := find(ScopeDevice, t.DeviceID); t.DeviceID != "" && r != nil && r.Watermark != "" {
		return r.Watermark == WatermarkOn
	}
	for _, of := range []struct {
		scope string
		ids   []string
	}{{ScopeGroup, t.Groups}, {ScopeOrg, t.OrgIDs}} {
		mark := ""
		for _, id := range of.ids {
			if r := find(of.scope, id); r != nil && r.Watermark != "" && mark != WatermarkOn {
				mark = r.Watermark
			}
		}
		if mark != "" {
			return mark == WatermarkOn
		}
	}
	if r := find(ScopeServer, ""); r != nil && r.Watermark != "" {
		return r.Watermark == WatermarkOn
	}
	return false
}
