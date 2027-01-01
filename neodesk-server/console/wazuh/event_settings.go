package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const (
	EventSinkName = "wazuh"
	ModeFile      = "file"
	ModeAPI       = "api"
	ModeSyslog    = "syslog"

	DefaultEventBudget = 20
	MaxEventBudget     = 30
	EventBudgetReserve = 5
)

// EventSettings are the one event target of a connection. An empty
// subscription receives every eligible event, including new types.
type EventSettings struct {
	Enabled          bool                `json:"enabled"`
	Mode             string              `json:"mode"`
	Events           []integrations.Type `json:"events"`
	IncludeFileNames bool                `json:"include_file_names"`
	CustomFields     bool                `json:"custom_fields"`
	RequestBudget    int                 `json:"request_budget_count"`
	SyslogAddress    string              `json:"syslog_address"`
}

type EventInput struct {
	Enabled          *bool                `json:"enabled"`
	Mode             *string              `json:"mode"`
	Events           *[]integrations.Type `json:"events"`
	IncludeFileNames *bool                `json:"include_file_names"`
	CustomFields     *bool                `json:"custom_fields"`
	RequestBudget    *int                 `json:"request_budget_count"`
	SyslogAddress    *string              `json:"syslog_address"`
}

type EventTarget struct {
	EventSettings
	FilePath             string              `json:"file_path"`
	EffectiveEventBudget int                 `json:"effective_request_budget_count"`
	ConnectionID         string              `json:"connection_id"`
	ServerInstance       string              `json:"server_instance"`
	State                string              `json:"state"`
	Reason               string              `json:"reason"`
	EligibleTypes        []integrations.Type `json:"eligible_event_types"`
	ScopeHint            string              `json:"scope_hint"`
	SyslogHint           string              `json:"syslog_hint"`
	LastLoopback         *LoopbackResult     `json:"last_loopback"`
}

func ensureEventSettings(ctx context.Context, db *store.DB) error {
	return db.InTx(ctx, func(tx *store.Tx) error {
		for _, col := range []struct{ name, definition string }{
			{"event_settings", "TEXT NOT NULL DEFAULT '{}'"},
			{"event_enabled", "INTEGER NOT NULL DEFAULT 0"},
			{"event_file", "INTEGER NOT NULL DEFAULT 0"},
			{"event_api_requests", "TEXT NOT NULL DEFAULT '[]'"},
			{"event_loopback", "TEXT NOT NULL DEFAULT ''"},
			{"event_loopback_at_ms", db.Pick("INTEGER", "BIGINT") + " NOT NULL DEFAULT 0"},
			{"event_loopback_pending", "INTEGER NOT NULL DEFAULT 0"},
			{"event_loopback_claim_ms", db.Pick("INTEGER", "BIGINT") + " NOT NULL DEFAULT 0"},
		} {
			if !db.IsPostgres() {
				var n int
				err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('wazuh_connections') WHERE name = ?`, col.name).Scan(&n)
				if err != nil {
					return err
				}
				if n != 0 {
					continue
				}
			}
			if _, err := tx.Exec(ctx, `ALTER TABLE wazuh_connections ADD COLUMN `+db.Pick("", "IF NOT EXISTS ")+col.name+" "+col.definition); err != nil {
				return err
			}
		}
		// The host's agent reads one path and sends to one destination.
		_, err := tx.Exec(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_wazuh_events_one_file ON wazuh_connections(event_file) WHERE event_file = 1`)
		return err
	})
}

func readEventSettings(raw string) (EventSettings, error) {
	out := EventSettings{Mode: ModeFile, Events: []integrations.Type{}, RequestBudget: DefaultEventBudget}
	err := json.Unmarshal([]byte(raw), &out)
	return out, err
}

func (s *Service) eventSettings(ctx context.Context, id string) (EventSettings, error) {
	var raw string
	err := s.o.DB.QueryRow(ctx, `SELECT event_settings FROM wazuh_connections WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return EventSettings{}, ErrNotFound
	}
	if err != nil {
		return EventSettings{}, err
	}
	return readEventSettings(raw)
}

func eventBudgetLimit(c *Connection) int {
	return max(0, min(MaxEventBudget, c.Budget-EventBudgetReserve))
}

func (s *Service) eventView(ctx context.Context, c *Connection, st EventSettings) EventTarget {
	out := EventTarget{EventSettings: st, ConnectionID: c.ID, State: "ready",
		SyslogHint:           "Wazuh's syslog input supports TCP and UDP without TLS.",
		EffectiveEventBudget: min(st.RequestBudget, eventBudgetLimit(c))}
	if st.Mode == ModeFile && s.o.DataDir != "" {
		out.FilePath, _ = filepath.Abs(filepath.Join(s.o.DataDir, "wazuh", "neodesk.json"))
	}
	for _, t := range integrations.Types {
		if c.Scope != ScopeOrganization || !integrations.IsAuditType(t) || t == integrations.AuditEntry {
			out.EligibleTypes = append(out.EligibleTypes, t)
		}
	}
	if c.Scope == ScopeOrganization {
		out.ScopeHint = "This target only receives its organization's events and audit entries. Sign-ins and what concerns the whole server stay out."
		if st.Mode == ModeFile {
			out.ScopeHint += " The host agent sends these events to the manager it is enrolled with."
		}
	}
	switch {
	case !st.Enabled || !c.Enabled:
		out.State = "disabled"
	case s.orgMissing(ctx, c):
		out.State, out.Reason = "unavailable", errOrgGone.Message
	case st.Mode == ModeFile && s.file.groupErr != nil:
		out.State, out.Reason = "unavailable", s.file.groupErr.Error()
	case st.Mode == ModeAPI && out.EffectiveEventBudget == 0:
		out.State, out.Reason = "unavailable", "Increase the connection's request budget above five per minute to send API events."
	case st.Mode == ModeAPI && c.Version == "":
		out.State = "checking_version"
	case st.Mode == ModeAPI:
		if reason := eventAPIReason(c.Version); reason != "" {
			out.State, out.Reason = "unsupported", reason
		}
	}
	return out
}

func (s *Service) EventTarget(ctx context.Context, id string) (EventTarget, error) {
	c, err := s.Connection(ctx, id)
	if err != nil {
		return EventTarget{}, err
	}
	target, err := s.EventTargetOf(ctx, c)
	if err != nil {
		return EventTarget{}, err
	}
	target.ServerInstance, err = s.installationID(ctx)
	if err != nil {
		return EventTarget{}, err
	}
	return target, nil
}

// EventTargetOf builds the event target from the same row as the connection.
func (s *Service) EventTargetOf(ctx context.Context, c *Connection) (EventTarget, error) {
	st, err := readEventSettings(c.eventSettingsJSON)
	if err != nil {
		return EventTarget{}, err
	}
	last, err := parseLoopback(c.loopbackJSON)
	if err != nil {
		return EventTarget{}, err
	}
	view := s.eventView(ctx, c, st)
	view.LastLoopback = last
	return view, nil
}

// UpdateEventTarget applies the changed fields under the connection's
// revision. Queued rows retain their identity and use the new mode.
func (s *Service) UpdateEventTarget(ctx context.Context, c *Connection, in EventInput) (view EventTarget, changed bool, err error) {
	err = s.saving(ctx, c.ID, func() error {
		now, err := loadConnection(ctx, s.o.DB, c.ID)
		if err != nil {
			return err
		}
		view, changed, err = s.updateEventTarget(ctx, now, in)
		return err
	})
	if err != nil {
		return EventTarget{}, false, err
	}
	return view, changed, nil
}

func (s *Service) updateEventTarget(ctx context.Context, c *Connection, in EventInput) (EventTarget, bool, error) {
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return EventTarget{}, false, err
	}
	st, err := s.eventSettings(ctx, c.ID)
	if err != nil {
		return EventTarget{}, false, err
	}
	old, _ := json.Marshal(st)
	if in.Enabled != nil {
		st.Enabled = *in.Enabled
	}
	if in.Mode != nil {
		st.Mode = *in.Mode
	}
	switch st.Mode {
	case ModeFile, ModeAPI, ModeSyslog:
	default:
		return EventTarget{}, false, invalid("mode", "Choose file, api or syslog.")
	}
	if in.Events != nil {
		st.Events = []integrations.Type{}
		for _, t := range *in.Events {
			if !integrations.KnownType(t) || (c.Scope == ScopeOrganization && integrations.IsAuditType(t) && t != integrations.AuditEntry) {
				return EventTarget{}, false, invalid("events", "Choose event types available to this connection.")
			}
			if !slices.Contains(st.Events, t) {
				st.Events = append(st.Events, t)
			}
		}
	}
	if in.IncludeFileNames != nil {
		st.IncludeFileNames = *in.IncludeFileNames
	}
	if in.CustomFields != nil {
		st.CustomFields = *in.CustomFields
	}
	if in.RequestBudget != nil {
		st.RequestBudget = *in.RequestBudget
	}
	if st.RequestBudget < 1 || st.RequestBudget > MaxEventBudget ||
		(in.RequestBudget != nil && st.RequestBudget > eventBudgetLimit(c)) {
		return EventTarget{}, false, invalid("request_budget_count", "Set an events request budget between 1 and 30 per minute, leaving at least five requests per minute in the connection's budget.")
	}
	if in.SyslogAddress != nil {
		st.SyslogAddress = *in.SyslogAddress
	}
	if st.SyslogAddress != "" || st.Mode == ModeSyslog {
		st.SyslogAddress, err = integrations.CheckWazuhSyslog(s.o.Guard(), st.SyslogAddress)
		if err != nil {
			return EventTarget{}, false, invalid("syslog_address", err.Error())
		}
	}
	raw, _ := json.Marshal(st)
	if string(raw) == string(old) {
		view, err := s.EventTarget(ctx, c.ID)
		return view, false, err
	}
	instance, err := s.installationID(ctx)
	if err != nil {
		return EventTarget{}, false, err
	}
	file := store.BoolInt(st.Enabled && st.Mode == ModeFile)
	err = affected(s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET event_settings = ?, event_enabled = ?,
		event_file = ?, event_loopback = '', event_loopback_at_ms = 0, event_loopback_pending = 0, event_loopback_claim_ms = 0, updated_ms = ?, revision = revision + 1 WHERE id = ? AND revision = ? AND `+unclaimed(s.o.DB),
		string(raw), store.BoolInt(st.Enabled), file, s.o.Now().UnixMilli(), c.ID, c.Revision))
	if err != nil && file != 0 {
		var other string
		if s.o.DB.QueryRow(ctx, `SELECT id FROM wazuh_connections WHERE event_file = 1 AND id <> ?`, c.ID).Scan(&other) == nil {
			return EventTarget{}, false, invalid("mode", "One connection can write to the Wazuh agent's event file. Choose API or syslog for this connection.")
		}
	}
	if err != nil {
		return EventTarget{}, false, err
	}
	// A paused head can proceed immediately after a settings change.
	s.wakeEventTarget(ctx, c.ID)
	view := s.eventView(ctx, c, st)
	view.ServerInstance = instance
	return view, true, nil
}

func (s *Service) wakeEventTarget(ctx context.Context, id string) {
	now := s.o.Now().UnixMilli()
	_, _ = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET next_ms = ? WHERE sink = ? AND target_id = ?
		AND status = 'pending' AND next_ms > ? AND locked_until_ms < ?`, now, EventSinkName, id, now, now)
}

// reserveEventRequest uses a rolling minute shared across nodes and
// restarts. Every request to the ingest endpoint counts, including
// refused requests, the two halves of a 413, and an auth retry.
func (s *Service) reserveEventRequest(ctx context.Context, c *Connection, limit int) error {
	limit = min(limit, eventBudgetLimit(c))
	if limit == 0 {
		return &RequestError{Target: TargetAPI, Kind: KindRateLimited, Message: "The connection's request budget has no room for API events."}
	}
	for {
		var raw string
		var now int64
		err := s.o.DB.QueryRow(ctx, `SELECT event_api_requests, `+dbNow(s.o.DB)+`
			FROM wazuh_connections WHERE id = ? AND revision = ?`, c.ID, c.Revision).Scan(&raw, &now)
		if err != nil {
			return err
		}
		var times []int64
		if err := json.Unmarshal([]byte(raw), &times); err != nil {
			return err
		}
		at := now - time.Minute.Milliseconds()
		i := 0
		for i < len(times) && times[i] <= at {
			i++
		}
		times = times[i:]
		if len(times) >= limit {
			return &RequestError{Target: TargetAPI, Kind: KindRateLimited, RetryAt: s.o.Now().Add(time.Duration(times[len(times)-limit]-at) * time.Millisecond),
				Message: "NeoDesk's events request budget has been used for this minute"}
		}
		next, _ := json.Marshal(append(times, now))
		err = affected(s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET event_api_requests = ?
			WHERE id = ? AND revision = ? AND event_api_requests = ?`, string(next), c.ID, c.Revision, raw))
		if !errors.Is(err, ErrChanged) {
			return err
		}
	}
}
