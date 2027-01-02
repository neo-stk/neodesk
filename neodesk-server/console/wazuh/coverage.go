package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/internal/anylist"
)

// ---- views of agents, suggestions and coverage, as the routes answer

// AgentOSView is an agent's operating system.
type AgentOSView struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
}

// AgentView is an agent as the routes answer it.
type AgentView struct {
	AgentVersion string      `json:"agent_version"`
	ConnectionID string      `json:"connection_id"`
	AgentID      string      `json:"agent_id"`
	Name         string      `json:"name"`
	IP           string      `json:"ip"`
	RegisterIP   string      `json:"register_ip"`
	OS           AgentOSView `json:"os"`
	Version      string      `json:"version"`
	// Outdated is true when the agent is older than the manager.
	Outdated bool `json:"outdated"`
	// Manager is true for the manager's own agent.
	Manager         bool            `json:"manager"`
	Status          string          `json:"status"`
	LastKeepAliveAt httpx.MilliTime `json:"last_keepalive_at"`
	RegisteredAt    httpx.MilliTime `json:"registered_at"`
	Groups          []string        `json:"groups"`
	Node            string          `json:"node"`
	GroupConfig     string          `json:"group_config"`
	HiddenCount     int             `json:"hidden_count"`
	LabelDeviceID   string          `json:"label_device_id"`
	LabelReadAt     httpx.MilliTime `json:"label_read_at"`
	DeviceID        string          `json:"device_id"`
	DeviceName      string          `json:"device_name"`
	LinkKind        string          `json:"link_kind"`
	LinkedAt        httpx.MilliTime `json:"linked_at"`
	LinkedBy        string          `json:"linked_by"`
	OrgID           string          `json:"org_id"`
	FirstSeenAt     httpx.MilliTime `json:"first_seen_at"`
	LastSeenAt      httpx.MilliTime `json:"last_seen_at"`
	GoneAt          httpx.MilliTime `json:"gone_at"`
}

// managerVersion is the version agents are compared with: the manager's
// own agent's, or what the last test found.
func (s *Service) managerVersion(ctx context.Context, c *Connection) int64 {
	var n int64
	cl, err := s.clientFor(c)
	if err == nil && cl.ManagerAgent() != "" {
		_ = s.o.DB.QueryRow(ctx, `SELECT version_num FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`,
			c.ID, cl.ManagerAgent()).Scan(&n)
	}
	if n == 0 {
		if v, ok := ParseVersion(c.Version); ok {
			n = versionNum(v)
		}
	}
	return n
}

// managerAgentOf is the ID of the manager's own agent, which depends only
// on the version the last test found. It reads nothing from the database:
// links are written in transactions that ask for it.
func (s *Service) managerAgentOf(c *Connection) string {
	return clientForVersion(storedVersion(c)).ManagerAgent()
}

func (s *Service) viewOf(a *AgentRow, managerNum int64, managerID, deviceName string) AgentView {
	return AgentView{
		AgentVersion: agentReviewVersion(a.RowKey, a.Rev),
		ConnectionID: a.ConnectionID, AgentID: a.AgentID, Name: a.Name, IP: a.IP, RegisterIP: a.RegisterIP,
		OS:      AgentOSView{Name: a.OSName, Platform: a.OSPlatform, Version: a.OSVersion, Arch: a.OSArch},
		Version: a.Version, Outdated: a.VersionNum > 0 && managerNum > 0 && a.VersionNum < managerNum,
		Manager: a.AgentID == managerID, Status: a.Status, LastKeepAliveAt: httpx.MilliTime(a.LastKeepAliveMS),
		RegisteredAt: httpx.MilliTime(a.RegisteredMS), Groups: a.Groups, Node: a.Node, GroupConfig: a.GroupConfig,
		HiddenCount: a.HiddenCount, LabelDeviceID: a.LabelDeviceID, LabelReadAt: httpx.MilliTime(a.LabelReadMS),
		DeviceID: a.DeviceID, DeviceName: deviceName, LinkKind: a.LinkKind, LinkedAt: httpx.MilliTime(a.LinkedMS),
		LinkedBy: a.LinkedBy, OrgID: a.OrgID, FirstSeenAt: httpx.MilliTime(a.FirstSeenMS), LastSeenAt: httpx.MilliTime(a.LastSeenMS),
		GoneAt: httpx.MilliTime(a.GoneMS),
	}
}

// deviceNames reads the host names of devices.
func (s *Service) deviceNames(ctx context.Context, ids []string) map[string]string {
	out := map[string]string{}
	if len(ids) == 0 {
		return out
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := anylist.Of(ids)
	rows, err := s.o.DB.Query(ctx, `SELECT id, COALESCE(hostname, '') FROM peers WHERE id IN (`+marks+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if rows.Scan(&id, &name) == nil {
			out[id] = name
		}
	}
	return out
}

// AgentFilter picks agents of a connection.
type AgentFilter struct {
	// Status keeps agents in these states.
	Status []string
	// Linked is "yes" or "no"; "" keeps both. The manager is omitted from "no".
	Linked string
	// LinkKind keeps agents linked this way.
	LinkKind string
	// OrgID keeps the rows of an organization; "none" the rows of none.
	OrgID string
	// Outdated is "yes" (agents older than the manager), "no" (the
	// others) or "" (both).
	Outdated string
	// Gone is "no" (the default), "yes" (only gone ones) or "all".
	Gone string
	// Search matches the agent's id, name or address, or the linked
	// device's id.
	Search string
	// Devices, when not nil, keeps the agents linked to these devices and
	// those linked to none.
	Devices       []string
	Offset, Limit int
}

// ofDevices is the condition that keeps the rows whose column names one of
// the devices or none, with its argument.
func ofDevices(db *store.DB, column string, devices []string) (string, any) {
	if devices == nil {
		devices = []string{}
	}
	list, err := json.Marshal(devices)
	if err != nil {
		panic(err)
	}
	return "(" + column + " = '' OR " + column + db.Pick(" IN (SELECT value FROM json_each(?))",
		" IN (SELECT jsonb_array_elements_text(CAST(CAST(? AS TEXT) AS JSONB)))") + ")", string(list)
}

// AgentList is a page of agents and how many match.
type AgentList struct {
	Agents []AgentView `json:"agents"`
	Total  int         `json:"total_count"`
	Offset int         `json:"offset"`
	Limit  int         `json:"limit"`
}

// MaxAgentList is the largest page the agents route answers.
const MaxAgentList = 500

// Agents lists a connection's agents.
func (s *Service) Agents(ctx context.Context, connID string, f AgentFilter) (*AgentList, error) {
	s.expireReports(ctx, connID)
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	managerNum := s.managerVersion(ctx, c)
	managerID := s.managerAgentOf(c)
	where := []string{"connection_id = ?"}
	args := []any{c.ID}
	switch f.Gone {
	case "yes":
		where = append(where, "gone_ms <> 0")
	case "all":
	default:
		where = append(where, "gone_ms = 0")
	}
	if len(f.Status) > 0 {
		where = append(where, "status IN ("+strings.TrimSuffix(strings.Repeat("?,", len(f.Status)), ",")+")")
		for _, st := range f.Status {
			args = append(args, st)
		}
	}
	switch f.Linked {
	case "yes":
		where = append(where, "device_id <> ''")
	case "no":
		where, args = append(where, "device_id = '' AND agent_id <> ?"), append(args, managerID)
	}
	if f.LinkKind != "" {
		where, args = append(where, "link_kind = ?"), append(args, f.LinkKind)
	}
	switch f.OrgID {
	case "":
	case "none":
		where = append(where, "org_id IS NULL")
	default:
		where, args = append(where, "org_id = ?"), append(args, f.OrgID)
	}
	switch f.Outdated {
	case "yes":
		where, args = append(where, "version_num > 0 AND version_num < ?"), append(args, managerNum)
	case "no":
		where, args = append(where, "NOT (version_num > 0 AND version_num < ?)"), append(args, managerNum)
	}
	if q := strings.ToLower(strings.TrimSpace(f.Search)); q != "" {
		like := "%" + store.EscapeLike(q) + "%"
		where = append(where, `(LOWER(agent_id) LIKE ? ESCAPE '\' OR LOWER(name) LIKE ? ESCAPE '\' OR LOWER(ip) LIKE ? ESCAPE '\' OR LOWER(device_id) LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like, like)
	}
	if f.Devices != nil {
		keep, arg := ofDevices(s.o.DB, "device_id", f.Devices)
		where, args = append(where, keep), append(args, arg)
	}
	cond := strings.Join(where, " AND ")
	out := &AgentList{Agents: []AgentView{}, Offset: max(f.Offset, 0), Limit: f.Limit}
	if out.Limit <= 0 {
		out.Limit = 50
	}
	out.Limit = min(out.Limit, MaxAgentList)
	if groupMissing(c) {
		return out, nil
	}
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE `+cond, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := loadAgents(ctx, s.o.DB, cond+` ORDER BY agent_id LIMIT ? OFFSET ?`, append(args, out.Limit, out.Offset)...)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, a := range rows {
		if a.DeviceID != "" {
			ids = append(ids, a.DeviceID)
		}
	}
	names := s.deviceNames(ctx, ids)
	for _, a := range rows {
		out.Agents = append(out.Agents, s.viewOf(a, managerNum, managerID, names[a.DeviceID]))
	}
	return out, nil
}

// Agent reads one agent of a connection.
func (s *Service) Agent(ctx context.Context, connID, agentID string) (*AgentView, error) {
	s.expireReports(ctx, connID)
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	if groupMissing(c) {
		return nil, ErrAgentNotFound
	}
	a, err := loadAgent(ctx, s.o.DB, connID, agentID)
	if err != nil {
		return nil, err
	}
	v := s.viewOf(a, s.managerVersion(ctx, c), s.managerAgentOf(c), s.deviceNames(ctx, []string{a.DeviceID})[a.DeviceID])
	return &v, nil
}

// SuggestionView is a suggestion as the routes answer it.
type SuggestionView struct {
	AgentVersion      string   `json:"agent_version"`
	SuggestionVersion string   `json:"suggestion_version"`
	AgentID           string   `json:"agent_id"`
	AgentName         string   `json:"agent_name"`
	AgentIP           string   `json:"agent_ip"`
	DeviceID          string   `json:"device_id"`
	DeviceName        string   `json:"device_name"`
	OrgID             string   `json:"org_id"`
	Score             int      `json:"score"`
	Reasons           []string `json:"reasons"`
	// Candidates is how many open suggestions the agent has: more than
	// one needs a person's choice.
	Candidates int             `json:"candidate_count"`
	State      string          `json:"state"`
	CreatedAt  httpx.MilliTime `json:"created_at"`
	DecidedAt  httpx.MilliTime `json:"decided_at"`
	DecidedBy  string          `json:"decided_by"`
}

// SuggestionList is a page of suggestions.
type SuggestionList struct {
	Suggestions []SuggestionView `json:"suggestions"`
	Total       int              `json:"total_count"`
	Offset      int              `json:"offset"`
	Limit       int              `json:"limit"`
}

// scopeSuggestions limits candidates to live devices in their current scope;
// a connection without its group has none.
func scopeSuggestions(db *store.DB, c *Connection, alias string) (string, []any) {
	if groupMissing(c) {
		return " AND 1 = 0 ", nil
	}
	cond, args := scopeCondition(c)
	// a server connection's suggestion holds while its organization is
	// none or still one of the device's (W98), like its links
	org := "(COALESCE(" + alias + ".org_id, '') = '' OR EXISTS (SELECT 1 FROM org_devices os WHERE os.device_id = p.id AND os.org_id = " + alias + ".org_id))"
	if c.Scope == ScopeOrganization {
		org = "1 = 1"
	}
	return ` AND EXISTS (SELECT 1 FROM peers p WHERE p.id = ` + alias + `.device_id AND ` + peersAlive(db) + cond + ` AND ` + org + `) `, args
}

// Suggestions lists a connection's suggestions in a state (open by
// default, rejected, or all), best first.
func (s *Service) Suggestions(ctx context.Context, connID, state string, offset, limit int, forDevice ...string) (*SuggestionList, error) {
	return s.SuggestionsOf(ctx, connID, state, offset, limit, nil, forDevice...)
}

// SuggestionsOf is Suggestions for the devices of a list, every device when
// it is nil.
func (s *Service) SuggestionsOf(ctx context.Context, connID, state string, offset, limit int, devices []string, forDevice ...string) (*SuggestionList, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	cond, args := `s.connection_id = ?`, []any{connID}
	scope, scopeArgs := scopeSuggestions(s.o.DB, c, "s")
	cond, args = cond+scope, append(args, scopeArgs...)
	if len(forDevice) > 0 && forDevice[0] != "" {
		cond, args = cond+" AND s.device_id = ?", append(args, forDevice[0])
	}
	if devices != nil {
		keep, arg := ofDevices(s.o.DB, "s.device_id", devices)
		cond, args = cond+" AND "+keep, append(args, arg)
	}
	otherScope, otherArgs := scopeSuggestions(s.o.DB, c, "o")
	switch state {
	case "all":
	case "rejected":
		cond += ` AND s.state = 'rejected'`
	default:
		cond += ` AND s.state = 'open'`
	}
	out := &SuggestionList{Suggestions: []SuggestionView{}, Offset: max(offset, 0), Limit: limit}
	if out.Limit <= 0 {
		out.Limit = 50
	}
	out.Limit = min(out.Limit, MaxAgentList)
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_link_suggestions s WHERE `+cond, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT s.agent_id, COALESCE(a.name, ''), COALESCE(a.ip, ''), s.device_id, COALESCE(s.org_id, ''), s.score,
		s.reasons, s.state, s.created_ms, s.decided_ms, s.decided_by, s.review_key, COALESCE(a.row_key, ''), COALESCE(a.rev, 0),
		(SELECT COUNT(*) FROM wazuh_link_suggestions o WHERE o.connection_id = s.connection_id AND o.agent_id = s.agent_id AND o.state = 'open'`+otherScope+`)
		FROM wazuh_link_suggestions s LEFT JOIN wazuh_agents a ON a.connection_id = s.connection_id AND a.agent_id = s.agent_id
		WHERE `+cond+` ORDER BY s.score DESC, s.agent_id, s.device_id LIMIT ? OFFSET ?`, append(append(otherArgs, args...), out.Limit, out.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var v SuggestionView
		var reasons string
		var created, decided, rev int64
		var rowKey string
		if err := rows.Scan(&v.AgentID, &v.AgentName, &v.AgentIP, &v.DeviceID, &v.OrgID, &v.Score, &reasons, &v.State, &created, &decided,
			&v.DecidedBy, &v.SuggestionVersion, &rowKey, &rev, &v.Candidates); err != nil {
			return nil, err
		}
		v.AgentVersion = agentReviewVersion(rowKey, rev)
		v.Reasons = splitGroups(reasons)
		v.CreatedAt, v.DecidedAt = httpx.MilliTime(created), httpx.MilliTime(decided)
		out.Suggestions = append(out.Suggestions, v)
		ids = append(ids, v.DeviceID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := s.deviceNames(ctx, ids)
	for i := range out.Suggestions {
		out.Suggestions[i].DeviceName = names[out.Suggestions[i].DeviceID]
	}
	return out, nil
}

// ---- coverage

// CoverageNumbers are the coverage of one connection, or of one of its
// organizations.
type CoverageNumbers struct {
	// Devices the connection sees, and how many have no linked agent.
	Devices             int `json:"device_count"`
	DevicesWithoutAgent int `json:"devices_without_agent_count"`
	// Agents Wazuh lists (gone ones not counted), and how many are linked
	// to no device.
	Agents              int `json:"agent_count"`
	AgentsWithoutDevice int `json:"agents_without_device_count"`
	Active              int `json:"active_count"`
	Disconnected        int `json:"disconnected_count"`
	// DisconnectedSince is the oldest last contact of a disconnected
	// agent: the longest one is disconnected since then.
	DisconnectedSince httpx.MilliTime `json:"oldest_disconnected_at"`
	Pending           int             `json:"pending_count"`
	NeverConnected    int             `json:"never_connected_count"`
	// Outdated agents are older than the manager.
	Outdated int `json:"outdated_count"`
}

// OrgCoverage is the coverage of one organization; OrgID "" holds the
// agents a connection of the server has not linked yet.
type OrgCoverage struct {
	OrgID string `json:"org_id"`
	CoverageNumbers
}

// Coverage is a connection's coverage.
type Coverage struct {
	ConnectionID string `json:"connection_id"`
	CoverageNumbers
	ManagerVersion   string          `json:"manager_version"`
	ManagerAgentID   string          `json:"manager_agent_id"`
	SuggestionsOpen  int             `json:"suggestions_open_count"`
	LastSyncAt       httpx.MilliTime `json:"last_sync_at"`
	LastSyncOKAt     httpx.MilliTime `json:"last_sync_ok_at"`
	LastSyncError    string          `json:"last_sync_error"`
	LastSyncComplete bool            `json:"last_sync_complete"`
	// HasAgentData guards changes that clear inventory and its sync history.
	HasAgentData bool `json:"has_agent_data"`
	// LastSyncNotes are what the last sync named for people: a link a
	// proof replaced.
	LastSyncNotes []string      `json:"last_sync_notes"`
	Organizations []OrgCoverage `json:"organizations"`
	// LeftInWazuh are registrations NeoDesk made for installs that
	// ended and listed for the admin instead of removing them (W74).
	LeftInWazuh []LeftRegistration `json:"left_in_wazuh"`
}

// Coverage counts a connection's coverage in two grouped queries: the
// devices it sees with and without a linked agent, and its live agents by
// state, by organization.
func (s *Service) Coverage(ctx context.Context, connID string) (*Coverage, error) {
	s.expireReports(ctx, connID)
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	managerNum := s.managerVersion(ctx, c)
	out := &Coverage{ConnectionID: c.ID, ManagerAgentID: s.managerAgentOf(c), Organizations: []OrgCoverage{}}
	if out.LeftInWazuh, err = leftRegistrations(ctx, s.o.DB, c.ID, ""); err != nil {
		return nil, err
	}
	if managerNum > 0 {
		out.ManagerVersion = strconv.FormatInt(managerNum/1_000_000, 10) + "." + strconv.FormatInt(managerNum/1_000%1_000, 10) + "." +
			strconv.FormatInt(managerNum%1_000, 10)
	}
	orgs := map[string]*OrgCoverage{}
	org := func(id string) *OrgCoverage {
		o := orgs[id]
		if o == nil {
			o = &OrgCoverage{OrgID: id}
			orgs[id] = o
		}
		return o
	}
	// Devices; the table may be missing on a console without the signal
	// server's schema, which counts as no devices
	cond, condArgs := scopeCondition(c)
	// A link counts while it fits
	fitsSQL := linkFitsSQL(c)
	orgExpr, args := deviceOrg, []any{}
	if c.Scope == ScopeOrganization {
		orgExpr, args = `CAST(? AS TEXT)`, append(args, c.OrgID)
	}
	args = append(append(args, c.ID), condArgs...)
	haveDevices, err := tableThere(ctx, s.o.DB, "peers")
	if err != nil {
		return nil, err
	}
	if haveDevices {
		rows, err := s.o.DB.Query(ctx, `SELECT org, COUNT(*), SUM(CASE WHEN linked = 0 THEN 1 ELSE 0 END) FROM (
			SELECT `+orgExpr+` AS org, CASE WHEN EXISTS (SELECT 1 FROM wazuh_agents a WHERE a.connection_id = ? AND a.device_id = p.id
				AND a.gone_ms = 0 AND `+fitsSQL+`) THEN 1 ELSE 0 END AS linked
			FROM peers p WHERE `+peersAlive(s.o.DB)+cond+`) d GROUP BY org`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var n, without int
			if err := rows.Scan(&id, &n, &without); err != nil {
				return nil, err
			}
			o := org(id)
			o.Devices, o.DevicesWithoutAgent = n, without
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	shown := ""
	if groupMissing(c) {
		shown = " AND 1 = 0"
	}
	var arows *sql.Rows
	arows, err = s.o.DB.Query(ctx, `SELECT COALESCE(org_id, ''), COUNT(*),
			SUM(CASE WHEN device_id = '' AND agent_id <> ? THEN 1 ELSE 0 END),
			SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END),
			SUM(CASE WHEN status = 'disconnected' THEN 1 ELSE 0 END),
			COALESCE(MIN(CASE WHEN status = 'disconnected' AND last_keepalive_ms > 0 THEN last_keepalive_ms END), 0),
			SUM(CASE WHEN status = 'pending' THEN 1 ELSE 0 END),
			SUM(CASE WHEN status = 'never_connected' THEN 1 ELSE 0 END),
			SUM(CASE WHEN version_num > 0 AND version_num < ? THEN 1 ELSE 0 END)
		FROM wazuh_agents WHERE connection_id = ? AND gone_ms = 0`+shown+` GROUP BY COALESCE(org_id, '')`, out.ManagerAgentID, managerNum, c.ID)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		var id string
		var since int64
		var n CoverageNumbers
		if err := arows.Scan(&id, &n.Agents, &n.AgentsWithoutDevice, &n.Active, &n.Disconnected, &since, &n.Pending, &n.NeverConnected,
			&n.Outdated); err != nil {
			arows.Close()
			return nil, err
		}
		o := org(id)
		devices, without := o.Devices, o.DevicesWithoutAgent
		o.CoverageNumbers = n
		o.Devices, o.DevicesWithoutAgent = devices, without
		o.DisconnectedSince = httpx.MilliTime(since)
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return nil, err
	}
	for _, o := range orgs {
		t := &out.CoverageNumbers
		t.Devices += o.Devices
		t.DevicesWithoutAgent += o.DevicesWithoutAgent
		t.Agents += o.Agents
		t.AgentsWithoutDevice += o.AgentsWithoutDevice
		t.Active += o.Active
		t.Disconnected += o.Disconnected
		t.Pending += o.Pending
		t.NeverConnected += o.NeverConnected
		t.Outdated += o.Outdated
		if o.DisconnectedSince != 0 && (t.DisconnectedSince == 0 || o.DisconnectedSince < t.DisconnectedSince) {
			t.DisconnectedSince = o.DisconnectedSince
		}
		out.Organizations = append(out.Organizations, *o)
	}
	sort.Slice(out.Organizations, func(i, j int) bool { return out.Organizations[i].OrgID < out.Organizations[j].OrgID })
	if haveDevices {
		scope, args := scopeSuggestions(s.o.DB, c, "s")
		if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_link_suggestions s WHERE s.connection_id = ? AND s.state = 'open'`+scope,
			append([]any{c.ID}, args...)...).Scan(&out.SuggestionsOpen); err != nil {
			return nil, err
		}
	}

	if err := s.o.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wazuh_agents WHERE connection_id = ?
		UNION ALL SELECT 1 FROM wazuh_link_suggestions WHERE connection_id = ?
		UNION ALL SELECT 1 FROM wazuh_syncs WHERE connection_id = ? AND kind = ? AND last_ok_ms > 0)`,
		c.ID, c.ID, c.ID, SyncAgents).Scan(&out.HasAgentData); err != nil {
		return nil, err
	}
	st, err := s.SyncStateOf(ctx, c.ID, SyncAgents)
	if err != nil {
		return nil, err
	}
	out.LastSyncAt, out.LastSyncOKAt, out.LastSyncError, out.LastSyncComplete = httpx.MilliTime(st.LastRunMS), httpx.MilliTime(st.LastOKMS), st.Error, st.Complete
	out.LastSyncNotes = st.Notes
	return out, nil
}

// DeviceAgent is an agent linked to a device, with its connection.
type DeviceAgent struct {
	// ConnectionID is the connection the agent came through; the routes
	// hold the row to the account's reach with it.
	ConnectionID   string       `json:"-"`
	ConnectionName string       `json:"connection_name"`
	ConnectionURL  string       `json:"dashboard_url"`
	State          *DeviceState `json:"state"`
	// Alerts sums up the device's imported alerts from this connection;
	// null when the connection doesn't import alerts and none are stored.
	Alerts *DeviceAlerts `json:"alerts"`
	AgentView
}

// AgentSyncAvailable reports whether an active connection syncs Wazuh agents.
func (s *Service) AgentSyncAvailable(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.o.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wazuh_connections c
		WHERE c.enabled = 1 AND c.sync_agents = 1 AND (c.scope = 'server' OR EXISTS (
			SELECT 1 FROM organizations o WHERE o.id = c.org_id)))`).Scan(&enabled)
	return enabled, err
}

// DeviceAgentSync reports whether an enabled connection syncs agents for this device.
func (s *Service) DeviceAgentSync(ctx context.Context, deviceID string) (bool, error) {
	var enabled bool
	err := s.o.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wazuh_connections c
		WHERE c.enabled = 1 AND c.sync_agents = 1 AND (c.scope = 'server' OR EXISTS (
			SELECT 1 FROM org_devices od JOIN organizations o ON o.id = od.org_id
			WHERE od.device_id = ? AND od.org_id = c.org_id)))`, deviceID).Scan(&enabled)
	return enabled, err
}

// DeviceAgents lists the live agents linked to a device, over every
// connection. Only linked agents: a suggestion is no proof that an agent
// runs on the device, and on a connection of the server it may be
// another organization's machine of the same name.
// A link whose device moved out of the connection's scope or to another
// organization is left out.
func (s *Service) DeviceAgents(ctx context.Context, deviceID string) ([]DeviceAgent, error) {
	s.expireReports(ctx, "")
	rows, err := loadAgents(ctx, s.o.DB, `device_id = ? AND gone_ms = 0 ORDER BY connection_id, agent_id`, deviceID)
	if err != nil {
		return nil, err
	}
	out := []DeviceAgent{}
	conns := map[string]*Connection{}
	for _, a := range rows {
		c := conns[a.ConnectionID]
		if c == nil {
			if c, err = loadConnection(ctx, s.o.DB, a.ConnectionID); err != nil {
				continue
			}
			conns[a.ConnectionID] = c
		}
		// An agent that left the connection's group is not shown (W94)
		if s.showsNothing(ctx, c) || (c.AgentGroup != "" && a.Missed > 0) {
			continue
		}
		// The link holds only while the device is one the connection sees
		// and, for a connection of the server, still of the row's
		// organization: a device moved elsewhere shows nothing, also
		// before the next sync
		if d, err := s.visibleDevice(ctx, c, deviceID); err != nil || !linkFits(c, map[string]device{d.ID: d}, a) {
			continue
		}
		state, err := s.deviceState(ctx, c, a)
		if err != nil {
			return nil, err
		}
		alerts, err := s.deviceAlerts(ctx, c, deviceID)
		if err != nil {
			return nil, err
		}
		out = append(out, DeviceAgent{ConnectionID: c.ID, ConnectionName: c.Name, ConnectionURL: c.DashboardURL, State: state, Alerts: alerts,
			AgentView: s.viewOf(a, s.managerVersion(ctx, c), s.managerAgentOf(c), "")})
	}
	return out, nil
}
