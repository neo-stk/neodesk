package integrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The tables. Times are milliseconds since 1970 (UTC).
//
//	integration_events      the queue: every event emitted, until it was
//	                        handed to the sinks and its deliveries ended
//	integration_targets     webhooks and the notification channels on top
//	                        of them: where events go and which ones
//	integration_deliveries  one row per event and target: status, attempts,
//	                        the last answer; the delivery log
//	integration_cursors     how far a feed got (the audit log's chain
//	                        number the audit feed handed out last)
var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS integration_events (
			id TEXT PRIMARY KEY,
			type TEXT NOT NULL,
			occurred_ms INTEGER NOT NULL,
			org_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			body TEXT NOT NULL,
			dedupe_key TEXT,
			state INTEGER NOT NULL DEFAULT 0,
			claimed_ms INTEGER NOT NULL DEFAULT 0,
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS integration_events (
			id TEXT PRIMARY KEY,
			type TEXT NOT NULL,
			occurred_ms BIGINT NOT NULL,
			org_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			body TEXT NOT NULL,
			dedupe_key TEXT,
			state INTEGER NOT NULL DEFAULT 0,
			claimed_ms BIGINT NOT NULL DEFAULT 0,
			created_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_integration_events_key ON integration_events(dedupe_key)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_integration_events_key ON integration_events(dedupe_key)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_events_state ON integration_events(state, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_events_state ON integration_events(state, created_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_events_unfanned ON integration_events(id) WHERE state IN (0, 1)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_events_unfanned ON integration_events(id) WHERE state IN (0, 1)`},
	{`CREATE TABLE IF NOT EXISTS integration_targets (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			url TEXT NOT NULL DEFAULT '',
			events TEXT NOT NULL DEFAULT '[]',
			scope_type TEXT NOT NULL DEFAULT '',
			scope_id TEXT NOT NULL DEFAULT '',
			headers_sealed TEXT NOT NULL DEFAULT '',
			secret_sealed TEXT NOT NULL DEFAULT '',
			settings TEXT NOT NULL DEFAULT '{}',
			secrets_sealed TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			disabled_reason TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0,
			failing_since_ms INTEGER NOT NULL DEFAULT 0,
			last_success_ms INTEGER NOT NULL DEFAULT 0,
			last_failure_ms INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS integration_targets (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			url TEXT NOT NULL DEFAULT '',
			events TEXT NOT NULL DEFAULT '[]',
			scope_type TEXT NOT NULL DEFAULT '',
			scope_id TEXT NOT NULL DEFAULT '',
			headers_sealed TEXT NOT NULL DEFAULT '',
			secret_sealed TEXT NOT NULL DEFAULT '',
			settings TEXT NOT NULL DEFAULT '{}',
			secrets_sealed TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			disabled_reason TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0,
			failing_since_ms BIGINT NOT NULL DEFAULT 0,
			last_success_ms BIGINT NOT NULL DEFAULT 0,
			last_failure_ms BIGINT NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`},
	{`CREATE TABLE IF NOT EXISTS integration_deliveries (
			id TEXT PRIMARY KEY,
			sink TEXT NOT NULL,
			target_id TEXT NOT NULL,
			event_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			status TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_ms INTEGER NOT NULL DEFAULT 0,
			locked_until_ms INTEGER NOT NULL DEFAULT 0,
			locked_by TEXT NOT NULL DEFAULT '',
			last_status INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			response_excerpt TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS integration_deliveries (
			id TEXT PRIMARY KEY,
			sink TEXT NOT NULL,
			target_id TEXT NOT NULL,
			event_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			status TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_ms BIGINT NOT NULL DEFAULT 0,
			locked_until_ms BIGINT NOT NULL DEFAULT 0,
			locked_by TEXT NOT NULL DEFAULT '',
			last_status INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			response_excerpt TEXT NOT NULL DEFAULT '',
			duration_ms BIGINT NOT NULL DEFAULT 0,
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_integration_deliveries_once ON integration_deliveries(sink, target_id, event_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_integration_deliveries_once ON integration_deliveries(sink, target_id, event_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_due ON integration_deliveries(status, next_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_due ON integration_deliveries(status, next_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_target ON integration_deliveries(target_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_target ON integration_deliveries(target_id, created_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_wazuh_waiting ON integration_deliveries(target_id, created_ms) WHERE sink = 'wazuh' AND status = 'pending'`,
		`CREATE INDEX IF NOT EXISTS idx_integration_deliveries_wazuh_waiting ON integration_deliveries(target_id, created_ms) WHERE sink = 'wazuh' AND status = 'pending'`},
	// the alerts of a rule that went to a notification channel, which of
	// them wait to go out in one list, and the delivery that sent it
	// (collect.go)
	{`CREATE TABLE IF NOT EXISTS integration_collected (
			delivery_id TEXT PRIMARY KEY,
			target_id TEXT NOT NULL,
			rule_id TEXT NOT NULL,
			created_ms INTEGER NOT NULL,
			waits INTEGER NOT NULL DEFAULT 0,
			leader TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS integration_collected (
			delivery_id TEXT PRIMARY KEY,
			target_id TEXT NOT NULL,
			rule_id TEXT NOT NULL,
			created_ms BIGINT NOT NULL,
			waits INTEGER NOT NULL DEFAULT 0,
			leader TEXT NOT NULL DEFAULT ''
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_collected_rule ON integration_collected(target_id, rule_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_collected_rule ON integration_collected(target_id, rule_id, created_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_integration_collected_leader ON integration_collected(leader)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_collected_leader ON integration_collected(leader)`},
	// how far a feed of events got: the audit log's chain number
	{`CREATE TABLE IF NOT EXISTS integration_cursors (
			name TEXT PRIMARY KEY,
			position INTEGER NOT NULL DEFAULT 0,
			updated_ms INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS integration_cursors (
			name TEXT PRIMARY KEY,
			position BIGINT NOT NULL DEFAULT 0,
			updated_ms BIGINT NOT NULL DEFAULT 0
		)`},
}

// Ensure creates the tables when they are missing. Running it again
// changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("integrations: %w", err)
		}
	}
	return nil
}

// Event states in the queue.
const (
	eventNew       = 0 // waiting to be handed to the sinks
	eventClaimed   = 1 // an instance is handing it out (claimed_ms)
	eventFannedOut = 2 // its deliveries exist
)

// Delivery statuses.
const (
	StatusPending   = "pending"   // waiting for its next attempt
	StatusSucceeded = "succeeded" // the target took it
	StatusFailed    = "failed"    // gave up after the last attempt, or refused for good
	StatusSkipped   = "skipped"   // intentionally handled without sending
	StatusCancelled = "cancelled" // the target was switched off or deleted first
)

// Target kinds. Notification channels (part 2) add theirs.
const KindWebhook = "webhook"

// Scope types of a target.
const (
	ScopeAll          = ""
	ScopeOrganization = "organization"
	ScopeDeviceGroup  = "device_group"
)

// Target is a stored webhook or notification channel. The sealed fields
// stay sealed; Service.Secret and Service.Headers open them.
type Target struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	Name           string          `json:"name"`
	URL            string          `json:"url"`
	Events         []Type          `json:"events"`
	ScopeType      string          `json:"scope_type"`
	ScopeID        string          `json:"scope_id"`
	HeadersSealed  string          `json:"-"`
	SecretSealed   string          `json:"-"`
	Settings       map[string]any  `json:"settings"`
	SecretsSealed  string          `json:"-"`
	Enabled        bool            `json:"enabled"`
	DisabledReason string          `json:"disabled_reason"`
	Failures       int             `json:"failures"`
	FailingSince   httpx.MilliTime `json:"failing_since"`
	LastSuccess    httpx.MilliTime `json:"last_success_at"`
	LastFailure    httpx.MilliTime `json:"last_failure_at"`
	CreatedBy      string          `json:"created_by"`
	Created        httpx.MilliTime `json:"created_at"`
	Updated        httpx.MilliTime `json:"updated_at"`
}

// Wants reports whether the target subscribed to t.
func (t *Target) Wants(ty Type) bool {
	for _, e := range t.Events {
		if e == ty {
			return true
		}
	}
	return false
}

const targetColumns = `id, kind, name, url, events, scope_type, scope_id, headers_sealed, secret_sealed,
	settings, secrets_sealed, enabled, disabled_reason, failures, failing_since_ms, last_success_ms,
	last_failure_ms, created_by, created_ms, updated_ms`

type scanner interface{ Scan(dest ...any) error }

func scanTarget(row scanner) (*Target, error) {
	var t Target
	var events, settings string
	var enabled int64
	err := row.Scan(&t.ID, &t.Kind, &t.Name, &t.URL, &events, &t.ScopeType, &t.ScopeID, &t.HeadersSealed,
		&t.SecretSealed, &settings, &t.SecretsSealed, &enabled, &t.DisabledReason, &t.Failures,
		&t.FailingSince, &t.LastSuccess, &t.LastFailure, &t.CreatedBy, &t.Created, &t.Updated)
	if err != nil {
		return nil, err
	}
	t.Enabled = enabled != 0
	_ = json.Unmarshal([]byte(events), &t.Events)
	if t.Events == nil {
		t.Events = []Type{}
	}
	_ = json.Unmarshal([]byte(settings), &t.Settings)
	if t.Settings == nil {
		t.Settings = map[string]any{}
	}
	return &t, nil
}

var errEventInvalid = errors.New("invalid event body")

// ErrNotFound is the error for a target or delivery that isn't there.
var ErrNotFound = errors.New("integrations: not found")

func loadTarget(ctx context.Context, q store.Querier, id string) (*Target, error) {
	t, err := scanTarget(q.QueryRow(ctx, `SELECT `+targetColumns+` FROM integration_targets WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

func listTargets(ctx context.Context, q store.Querier, kinds []string) ([]*Target, error) {
	query := `SELECT ` + targetColumns + ` FROM integration_targets`
	var args []any
	if len(kinds) > 0 {
		query += ` WHERE kind IN (?` + strings.Repeat(", ?", len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	rows, err := q.Query(ctx, query+` ORDER BY created_ms, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Target{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func insertTarget(ctx context.Context, q store.Querier, t *Target) error {
	events, _ := json.Marshal(t.Events)
	settings, _ := json.Marshal(t.Settings)
	_, err := q.Exec(ctx, `INSERT INTO integration_targets (`+targetColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Kind, t.Name, t.URL, string(events), t.ScopeType, t.ScopeID, t.HeadersSealed, t.SecretSealed,
		string(settings), t.SecretsSealed, boolInt(t.Enabled), t.DisabledReason, t.Failures, t.FailingSince,
		t.LastSuccess, t.LastFailure, t.CreatedBy, t.Created, t.Updated)
	return err
}

func updateTarget(ctx context.Context, q store.Querier, t *Target) error {
	events, _ := json.Marshal(t.Events)
	settings, _ := json.Marshal(t.Settings)
	res, err := q.Exec(ctx, `UPDATE integration_targets SET name = ?, url = ?, events = ?, scope_type = ?,
		scope_id = ?, headers_sealed = ?, secret_sealed = ?, settings = ?, secrets_sealed = ?, enabled = ?,
		disabled_reason = ?, failures = ?, failing_since_ms = ?, updated_ms = ? WHERE id = ?`,
		t.Name, t.URL, string(events), t.ScopeType, t.ScopeID, t.HeadersSealed, t.SecretSealed,
		string(settings), t.SecretsSealed, boolInt(t.Enabled), t.DisabledReason, t.Failures, t.FailingSince,
		t.Updated, t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Delivery is one event for one target: the row of the delivery log.
type Delivery struct {
	ID              string          `json:"id"`
	Sink            string          `json:"sink"`
	TargetID        string          `json:"target_id"`
	EventID         string          `json:"event_id"`
	EventType       Type            `json:"event_type"`
	Status          string          `json:"status"`
	Attempts        int             `json:"attempts"`
	Next            httpx.MilliTime `json:"next_attempt_at"`
	LastStatus      int             `json:"last_status"`
	LastError       string          `json:"last_error"`
	ResponseExcerpt string          `json:"response_excerpt"`
	DurationMS      int64           `json:"duration_ms"`
	Created         httpx.MilliTime `json:"created_at"`
	Updated         httpx.MilliTime `json:"updated_at"`
}

const deliveryColumns = `id, sink, target_id, event_id, event_type, status, attempts, next_ms, last_status,
	last_error, response_excerpt, duration_ms, created_ms, updated_ms`

func scanDelivery(row scanner) (*Delivery, error) {
	var d Delivery
	var ty string
	err := row.Scan(&d.ID, &d.Sink, &d.TargetID, &d.EventID, &ty, &d.Status, &d.Attempts, &d.Next,
		&d.LastStatus, &d.LastError, &d.ResponseExcerpt, &d.DurationMS, &d.Created, &d.Updated)
	d.EventType = Type(ty)
	return &d, err
}

func loadDelivery(ctx context.Context, q store.Querier, id string) (*Delivery, error) {
	d, err := scanDelivery(q.QueryRow(ctx, `SELECT `+deliveryColumns+` FROM integration_deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func loadEvent(ctx context.Context, q store.Querier, id string) (Event, error) {
	var body string
	err := q.QueryRow(ctx, `SELECT body FROM integration_events WHERE id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, err
	}
	ev, err := unmarshalEvent([]byte(body))
	if err != nil {
		return Event{}, errors.Join(errEventInvalid, err)
	}
	return ev, nil
}

func ms(t time.Time) int64 { return t.UnixMilli() }
