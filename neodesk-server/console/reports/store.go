package reports

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/netmonitor"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The methods of services/dbAdapter.js the report engine called, for both
// adapters. Each sends the statement of its adapter; where the two
// adapters differ, both are kept. The rows come back as the old drivers
// gave them (SelectRows).
//
// getAllPeers and getPeerStats first copied the signal server's devices
// into the console's peer table (syncGoPeers). Options.SyncPeers is that
// copy.

func (e *Engine) rows(ctx context.Context, query string, args ...any) ([]*goapi.Object, error) {
	return SelectRows(ctx, e.query, e.clock.loc, query, args...)
}

// inScope is the condition that keeps the rows whose column names a
// device of the scope, and its parameter: the ids as one JSON list, which
// holds a scope of any size. ok is false for a scope without a limit,
// which keeps every row.
func (e *Engine) inScope(scope *access.DeviceScope, column string) (condition string, arg any, ok bool) {
	if scope.Unlimited() {
		return "", nil, false
	}
	condition, arg = e.db.InList(column, scope.IDs())
	return condition, arg, true
}

// andInScope is inScope as a condition to add to a WHERE clause, and the
// arguments with its parameter appended; nothing for a scope without a
// limit.
func (e *Engine) andInScope(scope *access.DeviceScope, column string, args []any) (string, []any) {
	condition, arg, ok := e.inScope(scope, column)
	if !ok {
		return "", args
	}
	return " AND " + condition, append(args, arg)
}

// peer is what the reports read of a device after parsePeer.
type peer struct {
	id, hostname, ip, platform, banReason any
	online, banned                        bool
}

// allPeers is getAllPeers() without filters: the devices of the scope
// not deleted, by id.
func (e *Engine) allPeers(ctx context.Context, scope *access.DeviceScope) ([]peer, error) {
	e.sync(ctx)
	condition, args := e.andInScope(scope, "id", nil)
	rows, err := e.rows(ctx, e.db.Pick(
		"SELECT * FROM peer WHERE is_deleted = 0"+condition+" ORDER BY id",
		"SELECT * FROM peer WHERE NOT is_deleted"+condition+" ORDER BY id",
	), args...)
	if err != nil {
		return nil, fmt.Errorf("read the devices: %w", err)
	}
	peers := make([]peer, 0, len(rows))
	for _, row := range rows {
		peers = append(peers, e.parsePeer(row))
	}
	return peers, nil
}

// parsePeer reads a row of peer as parsePeer of the adapter did: the info
// column is JSON (text on SQLite, jsonb on PostgreSQL). Info that is no
// object has no members, like {}; the tags are not read.
func (e *Engine) parsePeer(row *goapi.Object) peer {
	var info any = goapi.NewObject()
	raw := row.Get("info")
	if e.db.IsPostgres() {
		switch v := raw.(type) {
		case *goapi.Object, []any:
			info = v
		case string:
			if v != "" {
				if parsed, err := ParseJSON(v); err == nil {
					info = parsed
				}
			}
		}
	} else if Truthy(raw) {
		if parsed, err := ParseJSON(e.clock.String(raw)); err == nil {
			info = parsed
		}
	}
	p := peer{id: row.Get("id")}
	hostname, found := prop(info, "hostname")
	p.hostname = or(row.Get("note"), true, or(hostname, found, ""))
	osName, osFound := prop(info, "os")
	platform, platformFound := prop(info, "platform")
	p.platform = or(osName, osFound, or(platform, platformFound, ""))
	ip, ipFound := prop(info, "ip")
	p.ip = or(ip, ipFound, or(row.Get("ip"), true, ""))
	p.banReason = or(row.Get("banned_reason"), true, "")
	if e.db.IsPostgres() {
		p.online, p.banned = Truthy(row.Get("status_online")), Truthy(row.Get("is_banned"))
	} else {
		p.online, p.banned = row.Get("status_online") == float64(1), row.Get("is_banned") == float64(1)
	}
	return p
}

// peerStats is getPeerStats(): {total, online, banned, offline} of the
// devices of the scope.
func (e *Engine) peerStats(ctx context.Context, scope *access.DeviceScope) (*goapi.Object, error) {
	e.sync(ctx)
	var total, online, banned float64
	condition, args := e.andInScope(scope, "id", nil)
	if e.db.IsPostgres() {
		rows, err := e.rows(ctx, `
                SELECT
                    COUNT(*) FILTER (WHERE NOT is_deleted) as total,
                    COUNT(*) FILTER (WHERE NOT is_deleted AND status_online) as online,
                    COUNT(*) FILTER (WHERE NOT is_deleted AND is_banned) as banned
                FROM peer
            WHERE TRUE`+condition, args...)
		if err != nil {
			return nil, fmt.Errorf("count the devices: %w", err)
		}
		r := rows[0]
		total, online, banned = e.clock.Number(r.Get("total")), e.clock.Number(r.Get("online")), e.clock.Number(r.Get("banned"))
	} else {
		var err error
		if total, err = e.count(ctx, "SELECT COUNT(*) as c FROM peer WHERE is_deleted = 0"+condition, args...); err != nil {
			return nil, err
		}
		if online, err = e.count(ctx, "SELECT COUNT(*) as c FROM peer WHERE is_deleted = 0 AND status_online = 1"+condition, args...); err != nil {
			return nil, err
		}
		if banned, err = e.count(ctx, "SELECT COUNT(*) as c FROM peer WHERE is_deleted = 0 AND is_banned = 1"+condition, args...); err != nil {
			return nil, err
		}
	}
	return goapi.NewObject("total", total, "online", online, "banned", banned, "offline", total-online), nil
}

// count runs a SQLite statement whose one row has the count in column c.
func (e *Engine) count(ctx context.Context, query string, args ...any) (float64, error) {
	rows, err := e.rows(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("count: %w", err)
	}
	n, _ := rows[0].Get("c").(float64)
	return n, nil
}

// rangeArgs binds the bounds of a time range (see bound) that are set the
// way the old drivers bound them; it returns the conditions to add.
func (e *Engine) rangeArgs(from, to string, fromCondition, toCondition string) (string, []any, error) {
	conditions := ""
	var values []jsbind.Value
	if from != "" {
		conditions += fromCondition
		values = append(values, jsbind.String(from))
	}
	if to != "" {
		conditions += toCondition
		values = append(values, jsbind.String(to))
	}
	args, err := jsbind.Args(e.db.Dialect(), len(values), values...)
	if err != nil {
		return "", nil, err
	}
	return conditions, args, nil
}

// inPeriod is the condition that keeps the rows whose column of times lies
// in a report's period (see bound), the ends included, and its arguments;
// nothing without a period. SQLite reads both sides as times, so a stored
// "2026-11-01 10:00:00" and a bound "2026-11-01T00:00:00.000Z" compare as
// times.
func (e *Engine) inPeriod(column, from, to string) (string, []any, error) {
	compare := func(op string) string {
		if e.db.IsPostgres() {
			return " AND " + column + " " + op + " CAST(? AS TIMESTAMPTZ)"
		}
		return " AND datetime(" + column + ") " + op + " datetime(?)"
	}
	return e.rangeArgs(from, to, compare(">="), compare("<="))
}

// summaryConditions are the conditions on the activity summaries s of a
// range (see bound) and a scope, and their arguments.
func (e *Engine) summaryConditions(from, to string, scope *access.DeviceScope) (string, []any, error) {
	conditions, args, err := e.rangeArgs(from, to, " AND s.reported_at >= ?", " AND s.reported_at <= ?")
	if err != nil {
		return "", nil, err
	}
	inScope, args := e.andInScope(scope, "s.device_id", args)
	return conditions + inScope, args, nil
}

// activityPerDevice counts and sums the activity summaries of the range
// and the scope per device: {device_id, reports, active, idle}, the device
// whose newest summary was received last first, as the old console met
// them in getAllActivitySummaries({from, to}).
//
// SQLite stores what an agent sent, also a text in a column of numbers.
// The sums there take the numbers alone, and odd holds the summaries with
// another value in total_active_secs or idle_seconds as {active, idle},
// each the odd value or null, for the caller to add as JavaScript reads
// them (Number('0x10') is 16).
func (e *Engine) activityPerDevice(ctx context.Context, from, to string, scope *access.DeviceScope) (perDevice, odd []*goapi.Object, err error) {
	conditions, args, err := e.summaryConditions(from, to, scope)
	if err != nil {
		return nil, nil, err
	}
	sum := func(column string) string { return "SUM(s." + column + ")" }
	if !e.db.IsPostgres() {
		sum = func(column string) string {
			return "SUM(CASE WHEN typeof(s." + column + ") IN ('integer', 'real') THEN s." + column + " END)"
		}
	}
	perDevice, err = e.rows(ctx, `SELECT s.device_id, COUNT(*) AS reports, `+
		sum("total_active_secs")+` AS active, `+sum("idle_seconds")+` AS idle
            FROM activity_summaries s WHERE 1=1`+conditions+`
            GROUP BY s.device_id ORDER BY MAX(s.received_at) DESC, MIN(s.id)`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("count the activity summaries: %w", err)
	}
	if e.db.IsPostgres() {
		return perDevice, nil, nil
	}
	odd, err = e.rows(ctx, `SELECT
                CASE WHEN typeof(s.total_active_secs) IN ('text', 'blob') THEN s.total_active_secs END AS active,
                CASE WHEN typeof(s.idle_seconds) IN ('text', 'blob') THEN s.idle_seconds END AS idle
            FROM activity_summaries s WHERE 1=1`+conditions+`
              AND (typeof(s.total_active_secs) IN ('text', 'blob') OR typeof(s.idle_seconds) IN ('text', 'blob'))`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("read the odd activity summaries: %w", err)
	}
	return perDevice, odd, nil
}

// appsPerDevice is getTopApps(deviceId, {from, to}) of every device with
// a summary in the range and the scope, in one statement: the time per app
// of each device, by the device's id as text, most time first. SQLite
// groups by app, PostgreSQL by app and category.
func (e *Engine) appsPerDevice(ctx context.Context, from, to string, scope *access.DeviceScope) (map[string][]*goapi.Object, error) {
	devices, args, err := e.summaryConditions(from, to, scope)
	if err != nil {
		return nil, err
	}
	conditions, rangeArgs, err := e.rangeArgs(from, to, " AND a.started_at >= ?", " AND a.ended_at <= ?")
	if err != nil {
		return nil, err
	}
	rows, err := e.rows(ctx, `SELECT a.device_id, a.app_name, a.category,
                SUM(a.duration_secs) as total_secs,
                COUNT(*) as session_count
            FROM activity_sessions a
            WHERE a.device_id IN (SELECT s.device_id FROM activity_summaries s WHERE 1=1`+devices+`)`+conditions+
		e.db.Pick(" GROUP BY a.device_id, a.app_name", " GROUP BY a.device_id, a.app_name, a.category")+
		" ORDER BY a.device_id, total_secs DESC", append(args, rangeArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("read the apps of the devices: %w", err)
	}
	out := map[string][]*goapi.Object{}
	for _, row := range rows {
		id := e.clock.String(row.Get("device_id"))
		out[id] = append(out[id], row)
	}
	return out, nil
}

// dlpEventStats is getDlpEventStats() over the events of the scope and
// the report's period. On SQLite the sums of no events are null, on
// PostgreSQL every count is a number.
func (e *Engine) dlpEventStats(ctx context.Context, f Filters) (*goapi.Object, error) {
	period, args, err := e.inPeriod("created_at", f.from, f.to)
	if err != nil {
		return nil, err
	}
	condition, args := e.andInScope(f.Scope, "device_id", args)
	condition = period + condition
	rows, err := e.rows(ctx, e.db.Pick(`
                SELECT
                    COUNT(*) AS total,
                    SUM(CASE WHEN action = 'block' THEN 1 ELSE 0 END) AS blocked,
                    SUM(CASE WHEN action = 'log' THEN 1 ELSE 0 END) AS logged,
                    SUM(CASE WHEN event_source = 'usb' THEN 1 ELSE 0 END) AS usb_events,
                    SUM(CASE WHEN event_source = 'file' THEN 1 ELSE 0 END) AS file_events
                FROM dlp_events
            WHERE 1=1`+condition, `
                SELECT
                    COUNT(*)::INTEGER AS total,
                    COUNT(*) FILTER (WHERE action = 'block')::INTEGER AS blocked,
                    COUNT(*) FILTER (WHERE action = 'log')::INTEGER AS logged,
                    COUNT(*) FILTER (WHERE event_source = 'usb')::INTEGER AS usb_events,
                    COUNT(*) FILTER (WHERE event_source = 'file')::INTEGER AS file_events
                FROM dlp_events
            WHERE 1=1`+condition), args...)
	if err != nil {
		return nil, fmt.Errorf("count the data guard events: %w", err)
	}
	return rows[0], nil
}

// dlpEvents is getDlpEvents({limit}): the newest events of the scope and
// the report's period. On SQLite created_at is declared DATETIME, which
// the Go driver would turn into a time; the second created_at
// (+created_at has no declared type) puts the stored text in its place.
func (e *Engine) dlpEvents(ctx context.Context, limit int, f Filters) ([]*goapi.Object, error) {
	period, args, err := e.inPeriod("dlp_events.created_at", f.from, f.to)
	if err != nil {
		return nil, err
	}
	condition, args := e.andInScope(f.Scope, "dlp_events.device_id", args)
	condition = period + condition
	rows, err := e.rows(ctx, e.db.Pick(
		"SELECT *, +created_at AS created_at FROM dlp_events WHERE 1=1"+condition+" ORDER BY dlp_events.created_at DESC LIMIT ?",
		"SELECT * FROM dlp_events WHERE 1=1"+condition+" ORDER BY created_at DESC LIMIT ?",
	), append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("read the data guard events: %w", err)
	}
	return rows, nil
}

// auditLogs is getAuditLogs(limit, offset): the newest entries of the
// report's period with the account's name, those the account the report is
// for may read.
func (e *Engine) auditLogs(ctx context.Context, limit, offset int, f Filters) ([]*goapi.Object, error) {
	period, args, err := e.auditWhere(ctx, f)
	if err != nil {
		return nil, err
	}
	rows, err := e.rows(ctx, `
                SELECT a.id, a.user_id, a.action, a.details, a.ip_address, a.created_at, u.username FROM audit_log a
                LEFT JOIN users u ON a.user_id = u.id WHERE 1=1`+period+`
                ORDER BY a.created_at DESC LIMIT ? OFFSET ?
            `, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
	if f.Audit != nil && f.Audit.Limited() {
		// The log's own numbers would tell how many others there are
		for i, row := range rows {
			row.Set("id", float64(len(rows)-i))
		}
	}
	return rows, nil
}

// auditWhere is the conditions on audit_log a of the entries of the
// report's period that the account the report is for may read.
func (e *Engine) auditWhere(ctx context.Context, f Filters) (string, []any, error) {
	period, args, err := e.inPeriod("a.created_at", f.from, f.to)
	if err != nil {
		return "", nil, err
	}
	if f.Audit != nil {
		seen, values := f.Audit.And(ctx, e.db, "a")
		period, args = period+seen, append(args, values...)
	}
	return period, args, nil
}

// auditCount is the number of the entries auditLogs reads a page of.
func (e *Engine) auditCount(ctx context.Context, f Filters) (float64, error) {
	where, args, err := e.auditWhere(ctx, f)
	if err != nil {
		return 0, err
	}
	rows, err := e.rows(ctx, "SELECT COUNT(*) AS n FROM audit_log a WHERE 1=1"+where, args...)
	if err != nil {
		return 0, fmt.Errorf("count the audit log: %w", err)
	}
	return e.clock.Number(rows[0].Get("n")), nil
}

// andTicketsInReach is the condition that keeps the tickets the account
// reads, for a statement that has a WHERE clause, with its parameters; ""
// for an account that reads all.
func (e *Engine) andTicketsInReach(f Filters) (string, []any) {
	condition, arg, ok := e.inScope(f.Tickets.Scope, "device_id")
	if !ok {
		return "", nil
	}
	where, args := f.Tickets.Where(condition, []any{arg})
	return " AND " + where, args
}

// ticketStats is getTicketStats() over the tickets of the scope
// (andTicketsInReach) made in the report's period: {total, open,
// in_progress, resolved, closed}.
func (e *Engine) ticketStats(ctx context.Context, f Filters) (*goapi.Object, error) {
	period, periodArgs, err := e.inPeriod("created_at", f.from, f.to)
	if err != nil {
		return nil, err
	}
	scope, args := e.andTicketsInReach(f)
	args = append(args, periodArgs...)
	if e.db.IsPostgres() {
		rows, err := e.rows(ctx, `
                SELECT COUNT(*) as total,
                    COUNT(*) FILTER (WHERE status = 'open') as open,
                    COUNT(*) FILTER (WHERE status = 'in_progress') as in_progress,
                    COUNT(*) FILTER (WHERE status = 'resolved') as resolved,
                    COUNT(*) FILTER (WHERE status = 'closed') as closed
                FROM tickets WHERE 1=1`+scope+period, args...)
		if err != nil {
			return nil, fmt.Errorf("count the tickets: %w", err)
		}
		r := rows[0]
		stats := goapi.NewObject()
		for _, key := range []string{"total", "open", "in_progress", "resolved", "closed"} {
			stats.Set(key, e.clock.Number(r.Get(key)))
		}
		return stats, nil
	}
	stats := goapi.NewObject()
	for _, c := range []struct{ key, query string }{
		{"total", "SELECT COUNT(*) as c FROM tickets WHERE 1=1"},
		{"open", "SELECT COUNT(*) as c FROM tickets WHERE status = 'open'"},
		{"in_progress", "SELECT COUNT(*) as c FROM tickets WHERE status = 'in_progress'"},
		{"resolved", "SELECT COUNT(*) as c FROM tickets WHERE status = 'resolved'"},
		{"closed", "SELECT COUNT(*) as c FROM tickets WHERE status = 'closed'"},
	} {
		n, err := e.count(ctx, c.query+scope+period, args...)
		if err != nil {
			return nil, err
		}
		stats.Set(c.key, n)
	}
	return stats, nil
}

// ticketsBy counts the tickets of the scope (andTicketsInReach) made in the
// report's period by the values of a column: {name, n}, the value of the
// newest ticket first, as the old console met them in getAllTickets().
func (e *Engine) ticketsBy(ctx context.Context, column string, f Filters) ([]*goapi.Object, error) {
	period, periodArgs, err := e.inPeriod("created_at", f.from, f.to)
	if err != nil {
		return nil, err
	}
	scope, args := e.andTicketsInReach(f)
	args = append(args, periodArgs...)
	rows, err := e.rows(ctx, "SELECT "+column+" AS name, COUNT(*) AS n FROM tickets WHERE 1=1"+scope+period+" GROUP BY "+column+
		" ORDER BY MAX(created_at) DESC, MIN(id)", args...)
	if err != nil {
		return nil, fmt.Errorf("count the tickets by %s: %w", column, err)
	}
	return rows, nil
}

// inventory is a row of getAllInventories() as the report reads it.
type inventory struct {
	hardware any
}

// allInventories is getAllInventories(): every report of the scope, newest
// received first, with its hardware parsed. A report whose hardware does
// not parse is left out; the software is not read.
func (e *Engine) allInventories(ctx context.Context, scope *access.DeviceScope) ([]inventory, error) {
	condition, args := e.andInScope(scope, "device_id", nil)
	rows, err := e.rows(ctx, "SELECT hardware FROM device_inventory WHERE 1=1"+condition+" ORDER BY received_at DESC", args...)
	if err != nil {
		return nil, fmt.Errorf("read the inventory: %w", err)
	}
	out := make([]inventory, 0, len(rows))
	for _, row := range rows {
		if hardware, err := e.inventoryDocument(row.Get("hardware")); err == nil {
			out = append(out, inventory{hardware: hardware})
		}
	}
	return out, nil
}

// inventoryDocument is JSON.parse(row.x || '{}') on SQLite and, on
// PostgreSQL, the value itself when it is an object or null, else the
// same parse.
func (e *Engine) inventoryDocument(v any) (any, error) {
	if e.db.IsPostgres() && (v == nil || isObject(v)) {
		return v, nil
	}
	if !Truthy(v) {
		return goapi.NewObject(), nil
	}
	return ParseJSON(e.clock.String(v))
}

// alertRules is getAlertRules() without filters, newest first.
func (e *Engine) alertRules(ctx context.Context) ([]*goapi.Object, error) {
	rows, err := e.rows(ctx, "SELECT * FROM alert_rules WHERE "+alerts.NotSecurityRule+" ORDER BY created_at DESC")
	if err != nil {
		return nil, fmt.Errorf("read the alert rules: %w", err)
	}
	return rows, nil
}

// alertHistory is getAlertHistory() without filters: the 200 newest
// alerts of the report's period with their rule's name. A scope keeps the
// alerts of its devices and those that name no device. The security
// alerts' digests are left out, as their rules are in alertRules (#468).
// alertReportColumns are the alert_history columns an Alert Report lists
const alertReportColumns = "h.id, h.rule_id, h.device_id, h.severity, h.message, h.triggered_at, h.acknowledged, h.acknowledged_by, h.acknowledged_at, h.created_at"

func (e *Engine) alertHistory(ctx context.Context, f Filters) ([]*goapi.Object, error) {
	period, args, err := e.inPeriod("h.triggered_at", f.from, f.to)
	if err != nil {
		return nil, err
	}
	condition, arg, scoped := e.inScope(f.Scope, "h.device_id")
	if scoped {
		condition = " AND (h.device_id IS NULL OR " + condition + ")"
		args = append(args, arg)
	}
	// The columns by name: the report and its CSV show what Node's do, not
	// the columns only this server has (reading, #583)
	rows, err := e.rows(ctx, "SELECT "+alertReportColumns+", r.name as rule_name FROM alert_history h LEFT JOIN alert_rules r ON h.rule_id = r.id WHERE (r.id IS NULL OR r."+alerts.NotSecurityRule+")"+period+condition+" ORDER BY h.triggered_at DESC LIMIT 200", args...)
	if err != nil {
		return nil, fmt.Errorf("read the alert history: %w", err)
	}
	return rows, nil
}

// alertMark is what maintenance_alert_marks says about an alert that was
// not sent: held by a maintenance window (kind "window") or recorded in
// its rule's quiet hours (kind "quiet").
type alertMark struct {
	kind, windowID, windowName string
}

// alertMarks are the marks of the alerts, by the text of their id.
func (e *Engine) alertMarks(ctx context.Context, history []*goapi.Object) (map[string]alertMark, error) {
	marks := map[string]alertMark{}
	var ids []any
	for _, h := range history {
		if id, err := strconv.ParseInt(e.clock.String(h.Get("id")), 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return marks, nil
	}
	rows, err := e.rows(ctx, "SELECT alert_id, kind, window_id, window_name FROM maintenance_alert_marks WHERE kind <> 'mail' AND alert_id IN (?"+
		strings.Repeat(", ?", len(ids)-1)+")", ids...)
	if err != nil {
		return nil, fmt.Errorf("read the marks of the alerts: %w", err)
	}
	for _, row := range rows {
		marks[e.clock.String(row.Get("alert_id"))] = alertMark{
			kind: e.clock.String(row.Get("kind")), windowID: e.clock.String(row.Get("window_id")), windowName: e.clock.String(row.Get("window_name")),
		}
	}
	return marks, nil
}

// networkTargets is getNetworkTargets() without filters, by name, with
// the members the network report reads as JavaScript values.
func (e *Engine) networkTargets(ctx context.Context) ([]*goapi.Object, error) {
	targets, err := netmonitor.ListTargets(ctx, e.db, netmonitor.TargetFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]*goapi.Object, 0, len(targets))
	for _, t := range targets {
		row := goapi.NewObject()
		for _, f := range []struct {
			key   string
			value interface{ MarshalJSON() ([]byte, error) }
		}{
			{"id", t.ID}, {"name", t.Name}, {"host", t.Host}, {"check_type", t.CheckType},
			{"last_status", t.LastStatus}, {"last_rtt_ms", t.LastRTT},
		} {
			raw, err := f.value.MarshalJSON()
			if err != nil {
				return nil, err
			}
			v, err := goapi.Parse(raw)
			if err != nil {
				return nil, err
			}
			row.Set(f.key, v)
		}
		row.Set("last_check_at", e.timeValue(t.LastCheckAt))
		out = append(out, row)
	}
	return out, nil
}

// lastChecksQuery returns the SQL and args that pick at most one row per
// network target: its newest check in the report's period. On SQLite
// network_checks.checked_at uses SQLite's native datetime('now') format, so
// comparing nc.checked_at directly against datetime(?) lets the database
// seek idx_network_checks_latest without sorting full history.
func (e *Engine) lastChecksQuery(f Filters) (string, []any, error) {
	compare := func(op string) string {
		if e.db.IsPostgres() {
			return " AND nc.checked_at " + op + " CAST(? AS TIMESTAMPTZ)"
		}
		return " AND nc.checked_at " + op + " datetime(?)"
	}
	period, args, err := e.rangeArgs(f.from, f.to, compare(">="), compare("<="))
	if err != nil {
		return "", nil, err
	}
	query := `SELECT c.target_id, c.status, c.rtt_ms, c.checked_at
		FROM network_targets t
		JOIN network_checks c ON c.id = (
			SELECT nc.id FROM network_checks nc
			WHERE nc.target_id = t.id` + period + `
			ORDER BY nc.checked_at DESC, nc.id DESC
			LIMIT 1
		)`
	return query, args, nil
}

// lastChecks is, for each network target, its newest check in the
// report's period: status, rtt_ms and checked_at as the old drivers gave
// them.
func (e *Engine) lastChecks(ctx context.Context, f Filters) (map[string]*goapi.Object, error) {
	query, args, err := e.lastChecksQuery(f)
	if err != nil {
		return nil, err
	}
	rows, err := e.rows(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the network checks: %w", err)
	}
	out := map[string]*goapi.Object{}
	for _, row := range rows {
		out[e.clock.String(row.Get("target_id"))] = row
	}
	return out, nil
}

// timeValue is a time column as a Date, on both databases; a date alone
// stays its text and text that is no time is null.
func (e *Engine) timeValue(t store.Time) any {
	if t.IsNull() {
		return nil
	}
	if instant, ok := t.Instant(); ok {
		return Date{T: instant}
	}
	if text := t.JSONText(); text != "" {
		return text
	}
	return nil
}
