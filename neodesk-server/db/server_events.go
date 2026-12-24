package db

import (
	"encoding/json"
	"strings"
	"time"
)

// ServerEvent is an event the server records itself (package audit): a
// sign-in, a failed one, a ban, a change of the configuration. Actor is
// the account that acted, or the client's address where no account did.
type ServerEvent struct {
	Time    time.Time
	Action  string
	Actor   string
	Target  string
	Details map[string]string
	// Device is the device the event is about, Account the account it is
	// about and ByAccount the account that acted; "" for none. They are
	// what an AuditView goes by.
	Device, Account, ByAccount string
}

// The server_events table. id orders the events as they were recorded.
const (
	sqliteServerEventsTable = `CREATE TABLE IF NOT EXISTS server_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at TEXT NOT NULL,
			action TEXT NOT NULL,
			actor TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '',
			details TEXT NOT NULL DEFAULT '',
			device TEXT NOT NULL DEFAULT '',
			account TEXT NOT NULL DEFAULT '',
			by_account TEXT NOT NULL DEFAULT ''
		)`
	postgresServerEventsTable = `CREATE TABLE IF NOT EXISTS server_events (
			id         BIGSERIAL PRIMARY KEY,
			created_at TIMESTAMPTZ NOT NULL,
			action     TEXT NOT NULL,
			actor      TEXT NOT NULL DEFAULT '',
			target     TEXT NOT NULL DEFAULT '',
			details    TEXT NOT NULL DEFAULT '',
			device     TEXT NOT NULL DEFAULT '',
			account    TEXT NOT NULL DEFAULT '',
			by_account TEXT NOT NULL DEFAULT ''
		)`
	serverEventsCreatedIndex = `CREATE INDEX IF NOT EXISTS idx_server_events_created ON server_events(created_at)`
	serverEventsActionIndex  = `CREATE INDEX IF NOT EXISTS idx_server_events_action ON server_events(action, id)`
)

// auditViewIndexes serve an AuditView. They come after the columns, which
// an older database gets first.
var auditViewIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_server_events_device ON server_events(device, id)`,
	`CREATE INDEX IF NOT EXISTS idx_server_events_account ON server_events(account, id)`,
	`CREATE INDEX IF NOT EXISTS idx_server_events_by_account ON server_events(by_account, id)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_conn_account ON audit_connections(account, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_alarms_host ON audit_alarms(host_id, created_at)`,
}

// eventsWhere is the WHERE clause of the server events a view reads, those
// of one action when action is not "", with "?" placeholders.
func eventsWhere(v *AuditView, postgres bool, action string) (string, []any) {
	var conditions []string
	seen, args := v.Where(postgres, "device", "account", "by_account")
	if seen != "" {
		conditions = append(conditions, seen)
	}
	if action != "" {
		conditions, args = append(conditions, "action = ?"), append(args, action)
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

// sqliteEventTime is how server_events.created_at holds a time on SQLite:
// UTC, so it compares as text with datetime('now', ...).
const sqliteEventTime = "2006-01-02 15:04:05.000000"

// eventDetails is the details column: JSON, "" for none.
func eventDetails(details map[string]string) string {
	if len(details) == 0 {
		return ""
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return ""
	}
	return string(raw)
}

// parseEventDetails reads the details column back; text that is no JSON
// object of strings gives none.
func parseEventDetails(raw string) map[string]string {
	if raw == "" {
		return nil
	}
	var details map[string]string
	if err := json.Unmarshal([]byte(raw), &details); err != nil {
		return nil
	}
	return details
}
