package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The refusals of a switch-on.
const (
	noIndexerForAlerts = "Alerts are read from Wazuh's indexer: enter its address, user and password first."
	noAgentsForAlerts  = "A connection of an organization imports only the alerts of its own agents: switch the agent sync on first."
	noGroupForAlerts   = "A connection of an organization imports only the alerts of its own agents: name the Wazuh agent group of the organization's agents first."
)

func hasIndexerLogin(c *Connection) bool {
	return c.IndexerURL != "" && c.IndexerUser != "" && c.IndexerPasswordSealed != ""
}

// switchOnRefusal says why the import can't be switched on, "" when it
// can.
func switchOnRefusal(c *Connection) string {
	switch {
	case !hasIndexerLogin(c):
		return noIndexerForAlerts
	case c.Scope == ScopeOrganization && !c.Sync.Agents:
		return noAgentsForAlerts
	case c.Scope == ScopeOrganization && c.AgentGroup == "" && !c.WholeManager:
		return noGroupForAlerts
	}
	return ""
}

// AlertImport is a connection's alert import as the routes answer it:
// its settings and the reader's state.
type AlertImport struct {
	ConnectionID string `json:"connection_id"`
	Enabled      bool   `json:"enabled"`
	// MinLevel is the lowest level read (the connection's min_level).
	MinLevel      int `json:"min_level"`
	KeepDays      int `json:"keep_days"`
	BackfillHours int `json:"backfill_hours"`
	ReachMinutes  int `json:"reach_minutes"`
	// State is off, no_indexer, no_agents, no_group, no_manager (the
	// manager's name isn't known yet), waiting_agents (an organization's
	// connection waits for a complete agent sync), waiting (on, no poll
	// yet), ok, behind (the reader used its share of the budget),
	// rereading (a sweep runs longer than the reach: what comes late is
	// read with that delay), raising (it waits for the alert rules),
	// stalled (it can't follow the feed) or failing, with Reason in
	// NeoDesk's words for all but off, waiting and ok.
	State        string          `json:"state"`
	Reason       string          `json:"reason"`
	StalledSince httpx.MilliTime `json:"stalled_since_at"`
	// The reader: when it last ran and last read everything without an
	// error, from when it reads and its alerts raise, how far the main
	// walk is, how far behind it is, what it counted since the feed began.
	LastRunAt     httpx.MilliTime `json:"last_run_at"`
	LastOKAt      httpx.MilliTime `json:"last_ok_at"`
	StartAt       httpx.MilliTime `json:"start_at"`
	LiveAt        httpx.MilliTime `json:"live_at"`
	ReadUpToAt    httpx.MilliTime `json:"read_up_to_at"`
	LagSeconds    float64         `json:"lag_seconds"`
	LastError     string          `json:"last_error"`
	Requests      int             `json:"request_count"`
	RequestsShare int             `json:"requests_per_poll_count"`
	PageSize      int             `json:"page_size_count"`
	// PageShape is full, or light (no data and no description) or
	// key_only for the page the reader works through after an answer too
	// large to read
	PageShape string `json:"page_shape"`
	// The sweeps: since when the one in progress runs (null for none), how
	// long that is, when the last finished one started, how many finished
	SweepStartAt     httpx.MilliTime `json:"sweep_started_at"`
	RereadLagSeconds float64         `json:"reread_lag_seconds"`
	LastSweepAt      httpx.MilliTime `json:"last_sweep_started_at"`
	Sweeps           int64           `json:"sweep_count"`
	AlertCounts
	AlertWork
	Pending int64 `json:"pending_count"`
	Rows    int64 `json:"row_count"`
	// CappedAt is when the row cap last removed rows; null when never.
	CappedAt httpx.MilliTime `json:"capped_at"`
}

// AlertImportInput changes the import; a nil member stays.
type AlertImportInput struct {
	Enabled       *bool `json:"enabled"`
	MinLevel      *int  `json:"min_level"`
	KeepDays      *int  `json:"keep_days"`
	BackfillHours *int  `json:"backfill_hours"`
	ReachMinutes  *int  `json:"reach_minutes"`
}

// AlertImportOf reads a connection's import.
func (s *Service) AlertImportOf(ctx context.Context, c *Connection) (*AlertImport, error) {
	st, feed, err := s.alertSettings(ctx, s.o.DB, c.ID)
	if err != nil {
		return nil, err
	}
	out := &AlertImport{ConnectionID: c.ID, Enabled: c.Sync.Alerts, MinLevel: c.MinLevel, KeepDays: st.KeepDays,
		BackfillHours: st.BackfillHours, ReachMinutes: st.ReachMinutes, RequestsShare: alertPages(c)}
	sync, err := s.SyncStateOf(ctx, c.ID, SyncAlerts)
	if err != nil {
		return nil, err
	}
	out.LastRunAt, out.LastOKAt, out.LastError, out.Requests = httpx.MilliTime(sync.LastRunMS), httpx.MilliTime(sync.LastOKMS), sync.Error, sync.Requests
	cur, err := loadCursor(ctx, s.o.DB, c.ID)
	if err != nil {
		return nil, err
	}
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_alerts WHERE connection_id = ?`, c.ID).Scan(&out.Rows); err != nil {
		return nil, err
	}
	n, err := pendingAlerts(ctx, s.o.DB, c.ID)
	if err != nil {
		return nil, err
	}
	out.Pending = int64(n)
	current := cur != nil && cur.Feed == feed
	if out.State, out.Reason, err = s.readerState(ctx, c, st, sync, cur, current, out.Pending); err != nil {
		return nil, err
	}
	if out.State == "stalled" {
		out.StalledSince = httpx.MilliTime(cur.StalledMS)
	}
	if current {
		out.StartAt, out.LiveAt, out.ReadUpToAt = httpx.MilliTime(cur.StartMS), httpx.MilliTime(cur.LiveMS), httpx.MilliTime(cur.Pos.TimeMS)
		out.AlertCounts, out.PageSize, out.CappedAt = cur.Counts, cur.PageSize, httpx.MilliTime(cur.CappedMS)
		out.PageShape = shapeNames[cur.PageShape]
		out.SweepStartAt, out.LastSweepAt, out.Sweeps = httpx.MilliTime(cur.SweepStartMS), httpx.MilliTime(cur.LastSweepStartMS), cur.Sweeps
		if out.State != "off" {
			out.LagSeconds = lagSeconds(s.o.Now().UnixMilli(), cur.CaughtUpMS, cur.StartMS)
			out.RereadLagSeconds = rereadLag(s.o.Now().UnixMilli(), cur)
		}
	}
	if r := s.alertRaiser(); r != nil {
		work, err := r.WorkOf(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		out.AlertWork = work
	}
	return out, nil
}

// ReaderStates are the states readerState answers.
var ReaderStates = []string{"off", "no_indexer", "no_agents", "no_group", "no_manager", "waiting_agents", "waiting", "ok", "behind",
	"rereading", "raising", "stalled", "failing"}

// readerState is the state of a connection's alert reader (AlertImport's
// State and Reason) from its settings, its last poll, its cursor (current:
// of the current feed) and how many rows wait for the rules.
func (s *Service) readerState(ctx context.Context, c *Connection, st AlertSettings, sync SyncState, cur *cursor, current bool, pending int64) (state, reason string, err error) {
	switch {
	case !c.Sync.Alerts || !c.Enabled:
		return "off", "", nil
	case !hasIndexerLogin(c):
		return "no_indexer", noIndexerForAlerts, nil
	case c.Scope == ScopeOrganization && !c.Sync.Agents:
		return "no_agents", noAgentsForAlerts, nil
	case c.Scope == ScopeOrganization && c.AgentGroup == "" && !c.WholeManager:
		return "no_group", noGroupForAlerts, nil
	}
	block, err := s.readBlock(ctx, c)
	if err != nil {
		return "", "", err
	}
	switch {
	case block == noManagerName:
		return "no_manager", block, nil
	case block == noAgentSync:
		return "waiting_agents", block, nil
	case !current || sync.LastRunMS == 0:
		return "waiting", "", nil
	case cur.Stalled != "":
		return "stalled", cur.Stalled, nil
	case pending >= int64(maxPendingAlerts):
		return "raising", "More alerts wait for the alert rules than the reader lets wait; it reads again once they are raised.", nil
	case sync.Error != "":
		return "failing", sync.Error, nil
	case rereadLag(s.o.Now().UnixMilli(), cur) > float64(st.ReachMinutes*60):
		reason = "The sweep that rereads for alerts the indexer took in late runs longer than the reach: what comes late is read, with that delay."
		if !sync.Complete {
			reason += " The reader is also behind with new alerts."
		}
		return "rereading", reason, nil
	case !sync.Complete:
		return "behind", "The indexer has more alerts than the reader's share of the request budget reads in one poll; it catches up when they slow down.", nil
	}
	return "ok", "", nil
}

// readerStates are the reader's state of every connection, for the
// metrics; a connection whose state can't be read is left out.
func (s *Service) readerStates(ctx context.Context) map[string]string {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, c := range conns {
		st, feed, err := s.alertSettings(ctx, s.o.DB, c.ID)
		if err != nil {
			continue
		}
		sync, err := s.SyncStateOf(ctx, c.ID, SyncAlerts)
		if err != nil {
			continue
		}
		cur, err := loadCursor(ctx, s.o.DB, c.ID)
		if err != nil {
			continue
		}
		pending, err := pendingAlerts(ctx, s.o.DB, c.ID)
		if err != nil {
			continue
		}
		if state, _, err := s.readerState(ctx, c, st, sync, cur, cur != nil && cur.Feed == feed, int64(pending)); err == nil {
			out[c.ID] = state
		}
	}
	return out
}

var shapeNames = map[AlertShape]string{AlertFull: "full", AlertLight: "light", AlertKeyOnly: "key_only"}

// rereadLag is how long the sweep in progress runs, in seconds; 0 when
// none does.
func rereadLag(now int64, cur *cursor) float64 {
	if cur == nil || cur.SweepStartMS == 0 {
		return 0
	}
	return float64(max(0, now-cur.SweepStartMS)) / 1000
}

// UpdateAlertImport changes a connection's import and answers the
// changed fields. Switching it on needs an indexer login, on an
// organization's connection also the agents sync, and starts a new feed:
// from now, or BackfillHours back; only alerts from now on raise. A
// setup that works on the connection is waited for a moment and then
// refuses it (saving).
func (s *Service) UpdateAlertImport(ctx context.Context, id string, in AlertImportInput) (c *Connection, changed []string, err error) {
	err = s.saving(ctx, id, func() error {
		c, changed, err = s.updateAlertImport(ctx, id, in)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return c, changed, nil
}

func (s *Service) updateAlertImport(ctx context.Context, id string, in AlertImportInput) (*Connection, []string, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	if s.orgMissing(ctx, c) {
		return nil, nil, errOrgGone
	}
	st, _, err := s.alertSettings(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	var changed []string
	switchedOn := false
	if in.Enabled != nil && *in.Enabled != c.Sync.Alerts {
		if *in.Enabled {
			if why := switchOnRefusal(c); why != "" {
				return nil, nil, invalid("enabled", why)
			}
		}
		c.Sync.Alerts, switchedOn = *in.Enabled, *in.Enabled
		changed = append(changed, "enabled")
	}
	if in.MinLevel != nil && *in.MinLevel != c.MinLevel {
		if *in.MinLevel < 0 || *in.MinLevel > 16 {
			return nil, nil, invalid("min_level", "The minimum level is a number from 0 to 16.")
		}
		c.MinLevel = *in.MinLevel
		changed = append(changed, "min_level")
	}
	if in.KeepDays != nil && *in.KeepDays != st.KeepDays {
		if *in.KeepDays < 1 || *in.KeepDays > MaxAlertKeepDays {
			return nil, nil, invalid("keep_days", "Imported alerts are kept from 1 to 365 days.")
		}
		st.KeepDays = *in.KeepDays
		changed = append(changed, "keep_days")
	}
	if in.BackfillHours != nil && *in.BackfillHours != st.BackfillHours {
		if *in.BackfillHours < 0 || *in.BackfillHours > MaxBackfillHours {
			return nil, nil, invalid("backfill_hours", "A switch-on reads from 0 to 24 hours back.")
		}
		st.BackfillHours = *in.BackfillHours
		changed = append(changed, "backfill_hours")
	}
	if in.ReachMinutes != nil && *in.ReachMinutes != st.ReachMinutes {
		if *in.ReachMinutes < 1 || *in.ReachMinutes > MaxReachMinutes {
			return nil, nil, invalid("reach_minutes", "The reader rereads from 1 to 1440 minutes back.")
		}
		st.ReachMinutes = *in.ReachMinutes
		changed = append(changed, "reach_minutes")
	}
	if len(changed) == 0 {
		return c, nil, nil
	}
	now := s.o.Now().UnixMilli()
	raw, _ := json.Marshal(st)
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := affected(tx.Exec(ctx, `UPDATE wazuh_connections SET sync_alerts = ?, min_level = ?, alert_settings = ?, updated_ms = ?,
			revision = revision + 1 WHERE id = ? AND revision = ? AND `+unclaimed(s.o.DB),
			boolInt(c.Sync.Alerts), c.MinLevel, string(raw), now, c.ID, c.Revision)); err != nil {
			return err
		}
		if !switchedOn {
			return nil
		}
		return newFeed(ctx, tx, c.ID, now-int64(st.BackfillHours)*time.Hour.Milliseconds(), now)
	})
	if err != nil {
		return nil, nil, err
	}
	c.Revision++
	c.UpdatedMS = now
	return c, changed, nil
}

// AlertFilter narrows a list of imported alerts. Empty members don't
// narrow.
type AlertFilter struct {
	ConnectionID string
	DeviceID     string
	MinLevel     int
	RuleID       string
	Group        string
	// From and To bound the time of a row's last alert.
	FromMS, ToMS int64
	// AboutNeoDesk is "yes" for the alerts about NeoDesk's events, "no"
	// for the others, "" for both.
	AboutNeoDesk string
	// Linked is "yes" for alerts of agents linked to a device, "no" for
	// the others, "" for both.
	Linked string
	// Connections, when not nil, are the only connections whose rows are
	// listed: the ones the account may see. Empty lists nothing.
	Connections []string
	// Devices, when not nil, keeps the alerts of these devices and those of
	// agents linked to none.
	Devices       []string
	Offset, Limit int
}

// MaxAlertList is the longest page of alerts a list answers.
const MaxAlertList = 200

// AlertView is an imported alert as the routes answer it.
type AlertView struct {
	ID             int64  `json:"id"`
	ConnectionID   string `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	// DashboardURL is the connection's dashboard address, "" for none
	DashboardURL string          `json:"dashboard_url"`
	Manager      string          `json:"manager"`
	AlertID      string          `json:"alert_id"`
	OccurredAt   httpx.MilliTime `json:"occurred_at"`
	FirstAt      httpx.MilliTime `json:"first_at"`
	LastAt       httpx.MilliTime `json:"last_at"`
	Count        int64           `json:"alert_count"`
	ImportedAt   httpx.MilliTime `json:"imported_at"`
	Live         bool            `json:"live"`
	Late         bool            `json:"late"`
	CurrentFeed  bool            `json:"current_feed"`
	AgentID      string          `json:"agent_id"`
	AgentName    string          `json:"agent_name"`
	DeviceID     string          `json:"device_id"`
	OrgID        string          `json:"org_id"`
	Level        int             `json:"level"`
	RuleID       string          `json:"rule_id"`
	Description  string          `json:"description"`
	Groups       []string        `json:"groups"`
	MITRE        []string        `json:"mitre_ids"`
	Data         json.RawMessage `json:"data"`
	AboutNeoDesk bool            `json:"about_neodesk"`
	OwnEvent     bool            `json:"own_event"`
	HiddenCount  int             `json:"hidden_count"`
	// RaiseState is none, pending, done, unfit or expired.
	RaiseState string `json:"raise_state"`
	// HeldBack names the rule whose cooldown held the row back, null when
	// none did or a rule raised an alert from it.
	HeldBack *HeldBack `json:"held_back"`
	// RaisedBy names the first rule that raised a NeoDesk alert from the
	// row, "" when none did.
	RaisedBy string `json:"raised_by"`
}

// HeldBack is a rule's cooldown that held an imported alert back: the
// rule raised an alert for the same device (or agent) and Wazuh rule
// after_ms before. RaisedBy, when the raiser reports it, names the rule
// that raised an alert from it instead (and then RuleName is empty).
type HeldBack struct {
	RuleName string `json:"rule_name"`
	AfterMS  int64  `json:"after_ms"`
	RaisedBy string `json:"-"`
}

// AlertList is a page of imported alerts and how many match.
type AlertList struct {
	Alerts []AlertView `json:"alerts"`
	Total  int64       `json:"total_count"`
	Offset int         `json:"offset"`
	Limit  int         `json:"limit"`
}

// visibleAlerts is the condition every list holds to (W60): on a
// connection of an organization, a row of a device that is no longer in
// that organization is hidden (the device's lifecycle removes such rows;
// this holds until it ran); on a connection of the server a row follows
// its device.
const visibleAlerts = `(c.scope = 'server' OR a.device_id = ''
	OR EXISTS (SELECT 1 FROM org_devices od WHERE od.device_id = a.device_id AND od.org_id = c.org_id))`

var raiseStates = map[int]string{RaiseNone: "none", RaisePending: "pending", RaiseDone: "done", RaiseUnfit: "unfit", RaiseExpired: "expired"}

// likeEscape escapes % and _ for LIKE ... ESCAPE '\'.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Alerts lists imported alerts, newest first.
func (s *Service) Alerts(ctx context.Context, f AlertFilter) (*AlertList, error) {
	where := []string{visibleAlerts}
	var args []any
	add := func(cond string, v ...any) {
		where = append(where, cond)
		args = append(args, v...)
	}
	if f.ConnectionID != "" {
		add(`a.connection_id = ?`, f.ConnectionID)
	}
	if f.Connections != nil {
		if len(f.Connections) == 0 {
			return &AlertList{Alerts: []AlertView{}, Offset: f.Offset, Limit: f.Limit}, nil
		}
		ids := make([]any, len(f.Connections))
		for i, id := range f.Connections {
			ids[i] = id
		}
		add(`a.connection_id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, ids...)
	}
	if f.DeviceID != "" {
		add(`a.device_id = ? AND a.device_id <> ''`, f.DeviceID)
	}
	if f.Devices != nil {
		add(ofDevices(s.o.DB, "a.device_id", f.Devices))
	}
	if f.MinLevel > 0 {
		add(`a.level >= ?`, f.MinLevel)
	}
	if f.RuleID != "" {
		add(`a.rule_id = ?`, f.RuleID)
	}
	if f.Group != "" {
		add(`a.rule_groups LIKE ? ESCAPE '\'`, "%,"+likeEscape(f.Group)+",%")
	}
	if f.FromMS > 0 {
		add(`a.last_ms >= ?`, f.FromMS)
	}
	if f.ToMS > 0 {
		add(`a.first_ms <= ?`, f.ToMS)
	}
	switch f.AboutNeoDesk {
	case "yes":
		add(`a.about_neodesk = 1`)
	case "no":
		add(`a.about_neodesk = 0`)
	}
	switch f.Linked {
	case "yes":
		add(`a.device_id <> ''`)
	case "no":
		add(`a.device_id = ''`)
	}
	if !orgDevicesExist(ctx, s.o.DB) {
		where[0] = `1 = 1`
	}
	cond := strings.Join(where, " AND ")
	from := ` FROM wazuh_alerts a JOIN wazuh_connections c ON c.id = a.connection_id WHERE ` + cond
	out := &AlertList{Alerts: []AlertView{}, Offset: f.Offset, Limit: f.Limit}
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*)`+from, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	cols := "a." + strings.ReplaceAll(strings.ReplaceAll(alertColumns, "\n\t", " "), ", ", ", a.")
	rows, err := s.o.DB.Query(ctx, `SELECT `+cols+`, c.name, c.dashboard_url, c.alert_feed`+from+` ORDER BY a.last_ms DESC, a.id DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, dashboard string
		var feed int64
		a, err := scanAlert(extraScanner{rows, []any{&name, &dashboard, &feed}})
		if err != nil {
			return nil, err
		}
		v := alertView(a, name)
		v.DashboardURL = dashboard
		v.CurrentFeed = a.Feed == feed
		out.Alerts = append(out.Alerts, v)
	}
	return out, rows.Err()
}

// extraScanner scans a row of alertColumns followed by more columns.
type extraScanner struct {
	row   scanner
	extra []any
}

func (e extraScanner) Scan(dest ...any) error { return e.row.Scan(append(dest, e.extra...)...) }

func alertView(a *AlertRow, connName string) AlertView {
	v := AlertView{ID: a.ID, ConnectionID: a.ConnectionID, ConnectionName: connName, Manager: a.Manager, AlertID: a.AlertID,
		OccurredAt: httpx.MilliTime(a.TimeMS), FirstAt: httpx.MilliTime(a.FirstMS), LastAt: httpx.MilliTime(a.LastMS), Count: a.Count,
		ImportedAt: httpx.MilliTime(a.ImportedMS), Live: a.Live, Late: a.Late, AgentID: a.AgentID, AgentName: a.AgentName, DeviceID: a.DeviceID,
		OrgID: a.OrgID, Level: a.Level, RuleID: a.RuleID, Description: a.Description, Groups: a.Groups, MITRE: a.MITRE,
		AboutNeoDesk: a.AboutNeoDesk, OwnEvent: a.OwnEvent, HiddenCount: a.Hidden, RaiseState: raiseStates[a.RaiseState],
		Data: json.RawMessage("{}")}
	if a.Data != "" && json.Valid([]byte(a.Data)) {
		v.Data = json.RawMessage(a.Data)
	}
	v.RaisedBy = a.RaisedRule
	if a.HeldRule != "" && a.RaisedRule == "" {
		v.HeldBack = &HeldBack{RuleName: a.HeldRule, AfterMS: a.HeldAfterMS}
	}
	if !alertIDPattern.MatchString(v.AlertID) {
		v.AlertID = ""
	}
	if !wazuhName.MatchString(v.Manager) {
		v.Manager = ""
	}
	return v
}

// orgDevicesExist reports whether the signal server's org_devices table
// is there: a console started without it has no organizations.
func orgDevicesExist(ctx context.Context, db *store.DB) bool {
	var exists bool
	err := db.QueryRow(ctx, db.Pick(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'org_devices')`,
		`SELECT to_regclass('org_devices') IS NOT NULL`)).Scan(&exists)
	return err == nil && exists
}

// WazuhNamePattern is what Wazuh allows in a name (a group, a node), for
// the routes' filters.
var WazuhNamePattern = wazuhName

// ---- retention

// deleteBatched runs a DELETE of at most pruneBatch rows of a table by a
// condition until fewer go, and answers how many went.
func deleteBatched(ctx context.Context, db *store.DB, table, key, where string, args ...any) (int64, error) {
	var total int64
	for {
		// a read connection looks first: the hourly run usually finds
		// nothing, and a delete takes the console's one write connection on
		// SQLite while it scans
		if found, err := db.WorthWriting(ctx, `SELECT 1 FROM `+table+` WHERE `+where+` LIMIT 1`, args...); err != nil || !found {
			return total, err
		}
		res, err := db.Exec(ctx, `DELETE FROM `+table+` WHERE `+key+` IN (SELECT `+key+` FROM `+table+` WHERE `+where+` LIMIT ?)`,
			append(args, pruneBatch)...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < int64(pruneBatch) || ctx.Err() != nil {
			return total, ctx.Err()
		}
	}
}

// capAlerts removes the oldest rows of a connection beyond the cap, never
// one that waits for the rules, and says so in the cursor.
func (s *Service) capAlerts(ctx context.Context, connID string, now time.Time) error {
	var rows int64
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_alerts WHERE connection_id = ?`, connID).Scan(&rows); err != nil {
		return err
	}
	over := rows - int64(maxAlertRows)
	if over <= 0 {
		return nil
	}
	var gone int64
	for over > 0 {
		n := min(over, int64(pruneBatch))
		res, err := s.o.DB.Exec(ctx, `DELETE FROM wazuh_alerts WHERE id IN (SELECT id FROM wazuh_alerts WHERE connection_id = ? AND raise_state <> ?
			ORDER BY last_ms, id LIMIT ?)`, connID, RaisePending, n)
		if err != nil {
			return err
		}
		d, _ := res.RowsAffected()
		gone += d
		over -= n
		if d == 0 {
			break
		}
	}
	if gone > 0 {
		_, err := s.o.DB.Exec(ctx, `UPDATE wazuh_cursors SET capped_count = capped_count + ?, capped_ms = ? WHERE connection_id = ?`,
			gone, now.UnixMilli(), connID)
		return err
	}
	return nil
}

// PruneAlerts removes, in batches, rows older than their connection keeps
// them (never one that waits for the rules), the oldest rows beyond
// MaxAlertRows, keys older than KeyKeep that no sweep has to reread any
// more, and keys of feeds older than the one it read at its start (never
// a newer one's: a feed can begin while it runs).
func (s *Service) PruneAlerts(ctx context.Context) error {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return err
	}
	now := s.o.Now()
	var errs []error
	for _, c := range conns {
		st, feed, err := s.alertSettings(ctx, s.o.DB, c.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cutoff := now.Add(-time.Duration(st.KeepDays) * 24 * time.Hour).UnixMilli()
		pruned, err := deleteBatched(ctx, s.o.DB, "wazuh_alerts", "id", `connection_id = ? AND last_ms < ? AND raise_state <> ?`, c.ID, cutoff, RaisePending)
		if err != nil {
			errs = append(errs, err)
		}
		if pruned > 0 {
			_ = count(ctx, s.o.DB, c.ID, "pruned_count", pruned)
		}
		if err := s.capAlerts(ctx, c.ID, now); err != nil {
			errs = append(errs, err)
		}
		keys, err := s.keyFloor(ctx, c.ID, feed, st, now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := s.pruneKeys(ctx, c.ID, `feed = ? AND time_ms < ?`, feed, keys); err != nil {
			errs = append(errs, err)
		}
		if err := s.pruneKeys(ctx, c.ID, `feed < ?`, feed); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// keyFloor is the time before which a connection's keys of a feed may
// go: KeyKeep ago, earlier while the sweep in progress or the next one
// still has to reread that time (the next one rereads from the current
// one's start minus the reach).
func (s *Service) keyFloor(ctx context.Context, connID string, feed int64, st AlertSettings, now time.Time) (int64, error) {
	floor := now.Add(-KeyKeep).UnixMilli()
	cur, err := loadCursor(ctx, s.o.DB, connID)
	if err != nil || cur == nil || cur.Feed != feed {
		return floor, err
	}
	reach := int64(st.ReachMinutes) * time.Minute.Milliseconds()
	if cur.SweepStartMS != 0 {
		floor = min(floor, cur.SweepFromMS, cur.SweepStartMS-reach)
	} else if cur.LastSweepStartMS != 0 {
		floor = min(floor, cur.LastSweepStartMS-reach)
	}
	return floor, nil
}

// pruneKeys removes a connection's keys a condition selects, at most
// pruneBatch at a time: each statement takes the keys up to the time of
// the pruneBatch-th oldest one.
func (s *Service) pruneKeys(ctx context.Context, connID, where string, args ...any) error {
	cond := `connection_id = ? AND ` + where
	all := append([]any{connID}, args...)
	for ctx.Err() == nil {
		var bound int64
		err := s.o.DB.QueryRow(ctx, `SELECT time_ms FROM wazuh_alert_keys WHERE `+cond+` ORDER BY time_ms LIMIT 1 OFFSET ?`,
			append(all, pruneBatch)...).Scan(&bound)
		if isNoRows(err) {
			// fewer than a batch: none at all, most hours
			found, err := s.o.DB.WorthWriting(ctx, `SELECT 1 FROM wazuh_alert_keys WHERE `+cond+` LIMIT 1`, all...)
			if err != nil || !found {
				return err
			}
			_, err = s.o.DB.Exec(ctx, `DELETE FROM wazuh_alert_keys WHERE `+cond, all...)
			return err
		}
		if err != nil {
			return err
		}
		if _, err := s.o.DB.Exec(ctx, `DELETE FROM wazuh_alert_keys WHERE `+cond+` AND time_ms <= ?`, append(all, bound)...); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// maxAlertRows is MaxAlertRows; tests lower it.
var maxAlertRows = MaxAlertRows

// RunAlertRetention prunes the imported alerts once an hour, on the
// instance that holds the lease wazuh-sync, until ctx ends.
func (s *Service) RunAlertRetention(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.o.SyncLease == nil || s.o.SyncLease() {
			_ = s.PruneAlerts(ctx)
		}
	}
}
