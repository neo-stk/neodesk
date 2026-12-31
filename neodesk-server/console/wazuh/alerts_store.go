package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The alert tables (B3, W67). Times are milliseconds since 1970 (UTC).
//
//	wazuh_alerts      the alerts NeoDesk read from a connection's indexer,
//	                  slim: time, agent and its registration (row_key of
//	                  wazuh_agents), the device the agent was linked to
//	                  when the alert was read, the organization, level,
//	                  rule, description, groups, MITRE ids, at most
//	                  MaxAlertData bytes of the alert's data. One row holds
//	                  a storm (alert_count, first_ms, last_ms).
//	wazuh_alert_keys  every alert read, by connection, feed, manager and
//	                  Wazuh's alert id: an alert read again changes
//	                  nothing (reread_count counts how often a sweep read
//	                  it again). Kept KeyKeep, and longer while a sweep
//	                  still has to reread its time.
//	wazuh_cursors     per connection, where the main walk is, the sweep
//	                  in progress (its start, range and position) and when
//	                  the last one started, the feed they belong to, the
//	                  page size and shape the reader fell back to, why the
//	                  feed can't be followed, and counters.
//
// A feed is the connection's alert_feed: it moves on when the import is
// switched on and when the API address, the indexer address or the agent
// group changes. Cursor, keys, storms and the rows waiting to be raised
// belong to one feed; rows of an earlier feed stay as history and are
// never raised.
//
// raise_state says what the alert rules still have to do with a row:
// RaiseNone (nothing: a backfilled alert, an alert about this
// installation's own events, or one only kept), RaisePending (waiting
// for the rules), RaiseDone (handed to them), RaiseUnfit (its device or
// organization no longer fit when it was its turn) and RaiseExpired
// (waited longer than maxRaiseAge).
//
// org_scope is 1 on the rows of an organization's connection. device_id
// follows the device row through the device's lifecycle
// (db/wazuh_links.go): a deleted device's alerts go with it, a changed id
// is followed, a move to another organization removes the alerts of the
// organization connections it leaves and gives those of server-wide
// connections the new organization.
var alertTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_alerts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			connection_id TEXT NOT NULL,
			feed INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL,
			alert_id TEXT NOT NULL,
			time_ms INTEGER NOT NULL,
			first_ms INTEGER NOT NULL,
			last_ms INTEGER NOT NULL,
			alert_count INTEGER NOT NULL DEFAULT 1,
			imported_ms INTEGER NOT NULL,
			live INTEGER NOT NULL DEFAULT 1,
			late INTEGER NOT NULL DEFAULT 0,
			agent_id TEXT NOT NULL DEFAULT '',
			agent_row TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT,
			org_scope INTEGER NOT NULL DEFAULT 0,
			level INTEGER NOT NULL,
			rule_id TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			rule_groups TEXT NOT NULL DEFAULT '',
			mitre TEXT NOT NULL DEFAULT '',
			data TEXT NOT NULL DEFAULT '',
			about_neodesk INTEGER NOT NULL DEFAULT 0,
			own_event INTEGER NOT NULL DEFAULT 0,
			hidden_count INTEGER NOT NULL DEFAULT 0,
			raise_state INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_alerts (
			id BIGSERIAL PRIMARY KEY,
			connection_id TEXT NOT NULL,
			feed BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL,
			alert_id TEXT NOT NULL,
			time_ms BIGINT NOT NULL,
			first_ms BIGINT NOT NULL,
			last_ms BIGINT NOT NULL,
			alert_count INTEGER NOT NULL DEFAULT 1,
			imported_ms BIGINT NOT NULL,
			live INTEGER NOT NULL DEFAULT 1,
			late INTEGER NOT NULL DEFAULT 0,
			agent_id TEXT NOT NULL DEFAULT '',
			agent_row TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT,
			org_scope INTEGER NOT NULL DEFAULT 0,
			level INTEGER NOT NULL,
			rule_id TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			rule_groups TEXT NOT NULL DEFAULT '',
			mitre TEXT NOT NULL DEFAULT '',
			data TEXT NOT NULL DEFAULT '',
			about_neodesk INTEGER NOT NULL DEFAULT 0,
			own_event INTEGER NOT NULL DEFAULT 0,
			hidden_count INTEGER NOT NULL DEFAULT 0,
			raise_state INTEGER NOT NULL DEFAULT 0
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_conn_time ON wazuh_alerts(connection_id, last_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_conn_time ON wazuh_alerts(connection_id, last_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_device ON wazuh_alerts(device_id, last_ms) WHERE device_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_device ON wazuh_alerts(device_id, last_ms) WHERE device_id <> ''`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_storm ON wazuh_alerts(connection_id, feed, rule_id, agent_row, last_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_storm ON wazuh_alerts(connection_id, feed, rule_id, agent_row, last_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_pending ON wazuh_alerts(connection_id, id) WHERE raise_state = 1`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_pending ON wazuh_alerts(connection_id, id) WHERE raise_state = 1`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_org ON wazuh_alerts(org_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_org ON wazuh_alerts(org_id)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_alert_keys (
			connection_id TEXT NOT NULL,
			feed INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL,
			alert_id TEXT NOT NULL,
			row_id INTEGER NOT NULL,
			time_ms INTEGER NOT NULL,
			reread_count INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, feed, manager, alert_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_alert_keys (
			connection_id TEXT NOT NULL,
			feed BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL,
			alert_id TEXT NOT NULL,
			row_id BIGINT NOT NULL,
			time_ms BIGINT NOT NULL,
			reread_count INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, feed, manager, alert_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_alert_keys_time ON wazuh_alert_keys(connection_id, time_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alert_keys_time ON wazuh_alert_keys(connection_id, time_ms)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_cursors (
			connection_id TEXT PRIMARY KEY,
			feed INTEGER NOT NULL DEFAULT 0,
			start_ms INTEGER NOT NULL DEFAULT 0,
			live_ms INTEGER NOT NULL DEFAULT 0,
			pos_ms INTEGER NOT NULL DEFAULT 0,
			pos_manager TEXT NOT NULL DEFAULT '',
			pos_id TEXT NOT NULL DEFAULT '',
			recheck_ms INTEGER NOT NULL DEFAULT 0,
			recheck_manager TEXT NOT NULL DEFAULT '',
			recheck_id TEXT NOT NULL DEFAULT '',
			sweep_start_ms INTEGER NOT NULL DEFAULT 0,
			sweep_from_ms INTEGER NOT NULL DEFAULT 0,
			sweep_to_ms INTEGER NOT NULL DEFAULT 0,
			last_sweep_start_ms INTEGER NOT NULL DEFAULT 0,
			sweeps INTEGER NOT NULL DEFAULT 0,
			polls INTEGER NOT NULL DEFAULT 0,
			page_size INTEGER NOT NULL DEFAULT 0,
			page_shape INTEGER NOT NULL DEFAULT 0,
			shape_at TEXT NOT NULL DEFAULT '',
			good_polls INTEGER NOT NULL DEFAULT 0,
			caught_up_ms INTEGER NOT NULL DEFAULT 0,
			stalled_ms INTEGER NOT NULL DEFAULT 0,
			stalled_reason TEXT NOT NULL DEFAULT '',
			capped_ms INTEGER NOT NULL DEFAULT 0,
			imported_count INTEGER NOT NULL DEFAULT 0,
			collapsed_count INTEGER NOT NULL DEFAULT 0,
			neodesk_count INTEGER NOT NULL DEFAULT 0,
			unreadable_count INTEGER NOT NULL DEFAULT 0,
			foreign_count INTEGER NOT NULL DEFAULT 0,
			future_count INTEGER NOT NULL DEFAULT 0,
			late_count INTEGER NOT NULL DEFAULT 0,
			pruned_count INTEGER NOT NULL DEFAULT 0,
			capped_count INTEGER NOT NULL DEFAULT 0,
			expired_count INTEGER NOT NULL DEFAULT 0,
			unfit_count INTEGER NOT NULL DEFAULT 0,
			raised_count INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_cursors (
			connection_id TEXT PRIMARY KEY,
			feed BIGINT NOT NULL DEFAULT 0,
			start_ms BIGINT NOT NULL DEFAULT 0,
			live_ms BIGINT NOT NULL DEFAULT 0,
			pos_ms BIGINT NOT NULL DEFAULT 0,
			pos_manager TEXT NOT NULL DEFAULT '',
			pos_id TEXT NOT NULL DEFAULT '',
			recheck_ms BIGINT NOT NULL DEFAULT 0,
			recheck_manager TEXT NOT NULL DEFAULT '',
			recheck_id TEXT NOT NULL DEFAULT '',
			sweep_start_ms BIGINT NOT NULL DEFAULT 0,
			sweep_from_ms BIGINT NOT NULL DEFAULT 0,
			sweep_to_ms BIGINT NOT NULL DEFAULT 0,
			last_sweep_start_ms BIGINT NOT NULL DEFAULT 0,
			sweeps BIGINT NOT NULL DEFAULT 0,
			polls BIGINT NOT NULL DEFAULT 0,
			page_size INTEGER NOT NULL DEFAULT 0,
			page_shape INTEGER NOT NULL DEFAULT 0,
			shape_at TEXT NOT NULL DEFAULT '',
			good_polls INTEGER NOT NULL DEFAULT 0,
			caught_up_ms BIGINT NOT NULL DEFAULT 0,
			stalled_ms BIGINT NOT NULL DEFAULT 0,
			stalled_reason TEXT NOT NULL DEFAULT '',
			capped_ms BIGINT NOT NULL DEFAULT 0,
			imported_count BIGINT NOT NULL DEFAULT 0,
			collapsed_count BIGINT NOT NULL DEFAULT 0,
			neodesk_count BIGINT NOT NULL DEFAULT 0,
			unreadable_count BIGINT NOT NULL DEFAULT 0,
			foreign_count BIGINT NOT NULL DEFAULT 0,
			future_count BIGINT NOT NULL DEFAULT 0,
			late_count BIGINT NOT NULL DEFAULT 0,
			pruned_count BIGINT NOT NULL DEFAULT 0,
			capped_count BIGINT NOT NULL DEFAULT 0,
			expired_count BIGINT NOT NULL DEFAULT 0,
			unfit_count BIGINT NOT NULL DEFAULT 0,
			raised_count BIGINT NOT NULL DEFAULT 0
		)`},
}

// What the alert rules still have to do with a row (raise_state).
const (
	RaiseNone    = 0
	RaisePending = 1
	RaiseDone    = 2
	RaiseUnfit   = 3
	RaiseExpired = 4
)

// ensureAlerts creates the alert tables and the import's columns on
// wazuh_connections: alert_settings and alert_feed. The column
// sync_alerts existed before anything read alerts, on by default: when
// the settings column is added, the import is switched off on every
// connection in the same step, so an update starts no import nobody
// switched on.
func ensureAlerts(ctx context.Context, db *store.DB) error {
	for _, t := range alertTables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("wazuh alerts: %w", err)
		}
	}
	// The first rule that raised an alert from the row, or else the first
	// rule whose cooldown held it back and how long after its last alert
	for _, col := range []struct{ name, def string }{{"held_rule", "TEXT NOT NULL DEFAULT ''"}, {"held_after_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"raised_rule", "TEXT NOT NULL DEFAULT ''"}} {
		if err := ensureColumn(ctx, db, "wazuh_alerts", col.name, col.def); err != nil {
			return fmt.Errorf("wazuh alerts: %w", err)
		}
	}
	has := func(tx *store.Tx, col string) (bool, error) {
		var n int
		err := tx.QueryRow(ctx, db.Pick(
			`SELECT COUNT(*) FROM pragma_table_info('wazuh_connections') WHERE name = ?`,
			`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'wazuh_connections' AND column_name = ?`), col).Scan(&n)
		return n > 0, err
	}
	return db.InTx(ctx, func(tx *store.Tx) error {
		if ok, err := has(tx, "alert_feed"); err != nil {
			return fmt.Errorf("wazuh alerts: %w", err)
		} else if !ok {
			if _, err := tx.Exec(ctx, `ALTER TABLE wazuh_connections ADD COLUMN `+db.Pick("", "IF NOT EXISTS ")+`alert_feed `+db.Pick("INTEGER", "BIGINT")+` NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("wazuh alerts: %w", err)
			}
		}
		ok, err := has(tx, "alert_settings")
		if err != nil {
			return fmt.Errorf("wazuh alerts: %w", err)
		}
		if ok {
			return nil
		}
		if _, err := tx.Exec(ctx, `ALTER TABLE wazuh_connections ADD COLUMN `+db.Pick("", "IF NOT EXISTS ")+`alert_settings TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return fmt.Errorf("wazuh alerts: %w", err)
		}
		_, err = tx.Exec(ctx, `UPDATE wazuh_connections SET sync_alerts = 0`)
		return err
	})
}

// The limits of the alert import.
const (
	// AlertPollEvery is how often each connection's indexer is asked.
	AlertPollEvery = 15 * time.Second
	// AlertFutureSkew is how far in the future an alert's time may be
	// before it is skipped and counted. The main walk itself reads up to
	// now: an alert a little ahead is read once its time came.
	AlertFutureSkew = 2 * time.Minute
	// AlertPageSize is how many alerts one request reads at most; an
	// answer too large to read is asked again in halves, down to one, and
	// the size is remembered until goodPollsToGrow polls went well.
	AlertPageSize   = 200
	goodPollsToGrow = 20
	// StormGap and StormSpan make a storm: the alerts of one Wazuh rule
	// on one agent registration and device, of the same kind (backfilled
	// or live), at most StormGap apart share one row, which spans at most
	// StormSpan from its first to its last alert.
	StormGap  = time.Minute
	StormSpan = 10 * time.Minute
	// MaxAlertData is how many bytes of an alert's data are kept.
	MaxAlertData = 4096
	// DefaultReachMinutes and MaxReachMinutes: how far back the sweeps
	// reread. An alert the indexer takes in later than that after its own
	// time is missed.
	DefaultReachMinutes = 60
	MaxReachMinutes     = 24 * 60
	// KeyKeep is how long keys are kept whatever the reach is (the longest
	// reach and two hours), so a reach made longer can't read an alert
	// again as new; longer while a sweep still has to reread them.
	KeyKeep = 26 * time.Hour
	// MaxAlertRows bounds the rows one connection keeps: the oldest go
	// first when there are more, at import and every hour.
	MaxAlertRows = 200_000
	// MaxPendingAlerts is how many rows may wait for the rules before the
	// reader waits for them ("behind: raising").
	MaxPendingAlerts = 2_000
	// DefaultAlertKeepDays and MaxAlertKeepDays: how long rows are kept.
	DefaultAlertKeepDays = 30
	MaxAlertKeepDays     = 365
	// MaxBackfillHours is the longest a switch-on reads back.
	MaxBackfillHours = 24
	// alertPollDeadline bounds one poll, alertPollClaim its claim.
	alertPollDeadline = 40 * time.Second
	alertPollClaim    = time.Minute
	// SyncAlerts is the kind of the alert poll in wazuh_syncs.
	SyncAlerts = "alerts"
)

// pruneBatch is how many rows one prune statement removes; tests lower
// it.
var pruneBatch = 5_000

// sweepEvery is the least time from the start of one sweep to the start
// of the next; tests lower it.
var sweepEvery = time.Minute

// AlertSettings are the import's settings that have no column of their
// own (alert_settings). The switch is sync_alerts, the lowest level
// min_level, the feed alert_feed. StartMS and LiveMS are the current
// feed's: where it reads from, and from when its alerts are live (raise).
// A switch-on sets them to now, StartMS BackfillHours earlier; a change of
// address or group to now.
type AlertSettings struct {
	KeepDays      int   `json:"keep_days"`
	BackfillHours int   `json:"backfill_hours"`
	ReachMinutes  int   `json:"reach_minutes"`
	StartMS       int64 `json:"start_ms"`
	LiveMS        int64 `json:"live_ms"`
}

func readAlertSettings(raw string) AlertSettings {
	st := AlertSettings{KeepDays: DefaultAlertKeepDays, ReachMinutes: DefaultReachMinutes}
	_ = json.Unmarshal([]byte(raw), &st)
	if st.KeepDays < 1 || st.KeepDays > MaxAlertKeepDays {
		st.KeepDays = DefaultAlertKeepDays
	}
	if st.BackfillHours < 0 || st.BackfillHours > MaxBackfillHours {
		st.BackfillHours = 0
	}
	if st.ReachMinutes < 1 || st.ReachMinutes > MaxReachMinutes {
		st.ReachMinutes = DefaultReachMinutes
	}
	return st
}

func (s *Service) alertSettings(ctx context.Context, q store.Querier, id string) (AlertSettings, int64, error) {
	var raw string
	var feed int64
	err := q.QueryRow(ctx, `SELECT alert_settings, alert_feed FROM wazuh_connections WHERE id = ?`, id).Scan(&raw, &feed)
	if errors.Is(err, sql.ErrNoRows) {
		return AlertSettings{}, 0, ErrNotFound
	}
	if err != nil {
		return AlertSettings{}, 0, err
	}
	return readAlertSettings(raw), feed, nil
}

// newFeed starts a new feed of a connection in q, a transaction of the
// caller's: alert_feed moves on, and the feed reads from startMS with its
// alerts live from liveMS.
func newFeed(ctx context.Context, q store.Querier, id string, startMS, liveMS int64) error {
	var raw string
	if err := q.QueryRow(ctx, `SELECT alert_settings FROM wazuh_connections WHERE id = ?`, id).Scan(&raw); err != nil {
		return err
	}
	st := readAlertSettings(raw)
	st.StartMS, st.LiveMS = startMS, liveMS
	b, _ := json.Marshal(st)
	_, err := q.Exec(ctx, `UPDATE wazuh_connections SET alert_settings = ?, alert_feed = alert_feed + 1 WHERE id = ?`, string(b), id)
	return err
}

// cursor is a row of wazuh_cursors.
type cursor struct {
	Feed    int64
	StartMS int64
	LiveMS  int64
	Pos     AlertPos
	// Recheck is where the sweep in progress is; zero at its beginning.
	// SweepStartMS is when the sweep in progress started (0: none),
	// SweepFromMS and SweepToMS its range, LastSweepStartMS when the last
	// finished one started.
	Recheck          AlertPos
	SweepStartMS     int64
	SweepFromMS      int64
	SweepToMS        int64
	LastSweepStartMS int64
	Sweeps           int64
	Polls            int64
	PageSize         int
	// PageShape is how much of each alert the page after ShapeAt (a
	// position, shapeKey) is read with: an answer there was too large to
	// read whole, and a poll of one request takes it up where the last
	// one stopped. Every other page is read whole.
	PageShape  AlertShape
	ShapeAt    string
	GoodPolls  int
	CaughtUpMS int64
	StalledMS  int64
	Stalled    string
	CappedMS   int64
	Counts     AlertCounts
}

// AlertCounts are what the import counted since its feed began.
type AlertCounts struct {
	Imported   int64 `json:"imported_count"`
	Collapsed  int64 `json:"collapsed_count"`
	NeoDesk    int64 `json:"about_neodesk_count"`
	Unreadable int64 `json:"unreadable_count"`
	Foreign    int64 `json:"skipped_foreign_count"`
	Future     int64 `json:"future_count"`
	Late       int64 `json:"late_count"`
	Pruned     int64 `json:"pruned_count"`
	Capped     int64 `json:"capped_count"`
	Expired    int64 `json:"expired_count"`
	Unfit      int64 `json:"unfit_count"`
	Raised     int64 `json:"raised_count"`
}

const cursorColumns = `feed, start_ms, live_ms, pos_ms, pos_manager, pos_id, recheck_ms, recheck_manager, recheck_id, sweep_start_ms,
	sweep_from_ms, sweep_to_ms, last_sweep_start_ms, sweeps, polls, page_size, page_shape, shape_at, good_polls, caught_up_ms, stalled_ms,
	stalled_reason, capped_ms, imported_count, collapsed_count, neodesk_count, unreadable_count, foreign_count, future_count, late_count,
	pruned_count, capped_count, expired_count, unfit_count, raised_count`

func loadCursor(ctx context.Context, q store.Querier, connID string) (*cursor, error) {
	var c cursor
	k := &c.Counts
	err := q.QueryRow(ctx, `SELECT `+cursorColumns+` FROM wazuh_cursors WHERE connection_id = ?`, connID).
		Scan(&c.Feed, &c.StartMS, &c.LiveMS, &c.Pos.TimeMS, &c.Pos.Manager, &c.Pos.ID, &c.Recheck.TimeMS, &c.Recheck.Manager, &c.Recheck.ID,
			&c.SweepStartMS, &c.SweepFromMS, &c.SweepToMS, &c.LastSweepStartMS, &c.Sweeps, &c.Polls, &c.PageSize, &c.PageShape, &c.ShapeAt, &c.GoodPolls, &c.CaughtUpMS, &c.StalledMS, &c.Stalled, &c.CappedMS, &k.Imported, &k.Collapsed, &k.NeoDesk,
			&k.Unreadable, &k.Foreign, &k.Future, &k.Late, &k.Pruned, &k.Capped, &k.Expired, &k.Unfit, &k.Raised)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.PageSize < 1 || c.PageSize > alertPageSize {
		c.PageSize = alertPageSize
	}
	if c.PageShape < AlertFull || c.PageShape > AlertKeyOnly {
		c.PageShape = AlertFull
	}
	return &c, nil
}

// count adds to a counter of the cursor.
func count(ctx context.Context, q store.Querier, connID, column string, n int64) error {
	if n == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `UPDATE wazuh_cursors SET `+column+` = `+column+` + ? WHERE connection_id = ?`, n, connID)
	return err
}

// AlertRow is a row of wazuh_alerts.
type AlertRow struct {
	ID           int64
	ConnectionID string
	Feed         int64
	Manager      string
	AlertID      string
	TimeMS       int64
	FirstMS      int64
	LastMS       int64
	Count        int64
	ImportedMS   int64
	Live         bool
	Late         bool
	AgentID      string
	AgentRow     string
	AgentName    string
	DeviceID     string
	OrgID        string
	Level        int
	RuleID       string
	Description  string
	Groups       []string
	MITRE        []string
	Data         string
	// AboutNeoDesk: the alert is about an event NeoDesk sent to Wazuh;
	// OwnEvent: sent by this installation.
	AboutNeoDesk bool
	OwnEvent     bool
	Hidden       int
	RaiseState   int
	HeldRule     string
	HeldAfterMS  int64
	RaisedRule   string
}

const alertColumns = `id, connection_id, feed, manager, alert_id, time_ms, first_ms, last_ms, alert_count, imported_ms, live, late, agent_id,
	agent_row, agent_name, device_id, org_id, level, rule_id, description, rule_groups, mitre, data, about_neodesk, own_event, hidden_count,
	raise_state, held_rule, held_after_ms, raised_rule`

func scanAlert(row scanner) (*AlertRow, error) {
	var a AlertRow
	var org sql.NullString
	var groups, mitre string
	var live, late, about, own int
	if err := row.Scan(&a.ID, &a.ConnectionID, &a.Feed, &a.Manager, &a.AlertID, &a.TimeMS, &a.FirstMS, &a.LastMS, &a.Count, &a.ImportedMS,
		&live, &late, &a.AgentID, &a.AgentRow, &a.AgentName, &a.DeviceID, &org, &a.Level, &a.RuleID, &a.Description, &groups, &mitre,
		&a.Data, &about, &own, &a.Hidden, &a.RaiseState, &a.HeldRule, &a.HeldAfterMS, &a.RaisedRule); err != nil {
		return nil, err
	}
	a.OrgID, a.Live, a.Late, a.AboutNeoDesk, a.OwnEvent = org.String, live != 0, late != 0, about != 0, own != 0
	a.Groups, a.MITRE = store.SplitList(groups), store.SplitList(mitre)
	return &a, nil
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
