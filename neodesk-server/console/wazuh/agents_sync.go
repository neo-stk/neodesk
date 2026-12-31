package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// How the agent sync runs (B2).
const (
	// AgentSyncEvery is how often each connection with sync_agents on is
	// read.
	AgentSyncEvery = 5 * time.Minute
	// AgentGrace is how long an agent Wazuh stopped listing is kept,
	// marked gone, with its link and its rejected suggestions: an agent
	// that is back within it keeps them.
	AgentGrace = 7 * 24 * time.Hour
	// LabelRecheck is how often the labels of a connected agent are read
	// again when nothing about it changed.
	LabelRecheck = 24 * time.Hour
	// labelRetry is how long an agent waits that didn't answer for its
	// labels twice in a row. After the first time the next sync asks it.
	labelRetry = time.Hour
	// agentSyncDeadline bounds one sync; agentSyncClaim is how long its
	// claim lasts.
	agentSyncDeadline = 4 * time.Minute
	agentSyncClaim    = 5 * time.Minute
	// maxAgentPages bounds a listing whose total keeps growing.
	maxAgentPages = 400
	// SyncAgents is the kind of the agent sync in wazuh_syncs.
	SyncAgents = "agents"
)

// LabelDeviceID is the agent label that names the NeoDesk device an
// agent runs on; NeoDesk's rollout writes it (C1).
const LabelDeviceID = "neodesk.device_id"

// What values from Wazuh must look like before they are stored or shown
// (W36). The rest is stored empty and counted.
var (
	agentNamePattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	osNamePattern     = regexp.MustCompile(`^[A-Za-z0-9 ._()/+,-]{1,100}$`)
	osPlatformPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	osVersionPattern  = regexp.MustCompile(`^[A-Za-z0-9 ._()+-]{1,64}$`)
	osArchPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)
	agentVersion      = regexp.MustCompile(`^(?:Wazuh )?v?([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$`)
	groupConfigValues = map[string]bool{"synced": true, "not synced": true}
	// DeviceIDPattern is what a NeoDesk device id looks like.
	DeviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// cleanAgent turns what Wazuh said about an agent into a row: each value
// that fails its pattern is left empty and counted. ok is false for an
// agent whose id is not one Wazuh gives: it can't be stored at all.
func cleanAgent(a Agent) (row AgentRow, ok bool) {
	if !agentIDPattern.MatchString(a.ID) {
		return row, false
	}
	row.AgentID = a.ID
	keep := func(dst *string, v string, ok bool) {
		if v == "" {
			return
		}
		if ok {
			*dst = v
		} else {
			row.HiddenCount++
		}
	}
	keep(&row.Name, a.Name, agentNamePattern.MatchString(a.Name))
	for _, addr := range []struct {
		dst *string
		raw string
	}{{&row.IP, a.IP}, {&row.RegisterIP, a.RegisterIP}} {
		if clean, ok := cleanAddress(addr.raw); ok {
			*addr.dst = clean
		} else {
			row.HiddenCount++
		}
	}
	keep(&row.OSName, a.OS.Name, osNamePattern.MatchString(a.OS.Name))
	keep(&row.OSPlatform, a.OS.Platform, osPlatformPattern.MatchString(a.OS.Platform))
	keep(&row.OSVersion, a.OS.Version, osVersionPattern.MatchString(a.OS.Version))
	keep(&row.OSArch, a.OS.Arch, osArchPattern.MatchString(a.OS.Arch))
	if a.Version != "" {
		if v, ok := ParseVersion(a.Version); ok && agentVersion.MatchString(a.Version) {
			row.Version, row.VersionNum = v.String(), versionNum(v)
		} else {
			row.HiddenCount++
		}
	}
	keep(&row.Status, a.Status, agentStates[a.Status])
	keep(&row.Node, a.Node, wazuhName.MatchString(a.Node))
	keep(&row.GroupConfig, a.GroupConfig, groupConfigValues[a.GroupConfig])
	row.Groups = []string{}
	for _, g := range a.Groups {
		if wazuhName.MatchString(g) && len(row.Groups) < 64 {
			row.Groups = append(row.Groups, g)
		} else {
			row.HiddenCount++
		}
	}
	var hidden bool
	row.LastKeepAliveMS, hidden = wazuhTime(a.LastKeepAlive)
	if hidden {
		row.HiddenCount++
	}
	row.RegisteredMS, hidden = wazuhTime(a.DateAdd)
	if hidden {
		row.HiddenCount++
	}
	return row, true
}

// cleanAddress takes "any", an address or a network, and drops the zone.
func cleanAddress(s string) (string, bool) {
	if s == "" || s == "any" {
		return s, true
	}
	if len(s) > 64 {
		return "", false
	}
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return a.Unmap().String(), true
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.String(), true
	}
	return "", false
}

// wazuhTime reads Wazuh's times. A time in the year 9999 (the manager's
// own agent never misses a keepalive) is 0, like no time; hidden is true
// for a value that can't be read.
func wazuhTime(s string) (ms int64, hidden bool) {
	if s == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || len(s) > 40 {
		return 0, true
	}
	if t.Year() >= 9999 || t.Year() < 2000 {
		return 0, false
	}
	return t.UnixMilli(), false
}

// versionNum makes a version comparable in SQL.
func versionNum(v Version) int64 {
	return int64(v.Major)*1_000_000 + int64(v.Minor)*1_000 + int64(v.Patch)
}

// SyncResult is what one agent sync did.
type SyncResult struct {
	ConnectionID string `json:"connection_id"`
	// Complete is true when the whole list was read: only then do
	// agents Wazuh no longer lists count as missed.
	Complete bool `json:"complete"`
	// Capped is true when Wazuh lists more agents than one connection
	// keeps (MaxAgentsPerConnection): the rest are not read, and the run
	// is not complete.
	Capped bool `json:"capped"`
	// Agents is how many agents were read, Total how many Wazuh said it
	// has.
	Agents int `json:"agent_count"`
	Total  int `json:"total_count"`
	// New counts agents seen for the first time, Reregistered agents
	// whose id Wazuh gave to a new registration (their rows start
	// afresh), Gone agents marked gone, Removed agents removed after
	// their grace period.
	New          int `json:"new_count"`
	Reregistered int `json:"reregistered_count"`
	Gone         int `json:"gone_count"`
	Removed      int `json:"removed_count"`
	// LabelsRead is how many agents' labels were read, LabelsLeft how
	// many still wait for the next sync because of the budget.
	LabelsRead int `json:"labels_read_count"`
	LabelsLeft int `json:"labels_left_count"`
	// Linked and Unlinked count links the sync made and removed;
	// Suggested the open suggestions it added.
	Linked    int `json:"linked_count"`
	Unlinked  int `json:"unlinked_count"`
	Suggested int `json:"suggested_count"`
	// Hidden counts values Wazuh sent that failed their pattern and were
	// left out.
	Hidden int `json:"hidden_count"`
	// Requests is how many HTTP requests the sync sent to Wazuh,
	// sign-ins and repeats included.
	Requests   int    `json:"request_count"`
	PageSize   int    `json:"-"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
	// Notes name what the sync did that a person may want to know: a
	// link a proof replaced.
	Notes []string `json:"notes"`
}

// ErrSyncOff is a sync asked of a connection that is switched off, has
// sync_agents off, or whose organization is missing.
var ErrSyncOff = errors.New("wazuh: the agent sync is off for this connection")

// ErrSyncRunning is a sync asked while one of the same kind runs.
var ErrSyncRunning = errors.New("wazuh: a sync of this connection is running")

// syncReserve is the part of a sync's time kept for the database work
// after the last request to Wazuh: storing, linking, the record and the
// claim's release never run on an expired context.
const syncReserve = 45 * time.Second

// MaxAgentsPerConnection bounds what one connection keeps: a bigger list
// is read up to it and the run counts as not complete.
const MaxAgentsPerConnection = 50_000

// maxAgentsPerConnection is MaxAgentsPerConnection; tests lower it.
var maxAgentsPerConnection = MaxAgentsPerConnection

// SyncAgentsByHand is the sync a person starts (Sync now). It asks the
// agents that didn't answer for their labels too, however long they still
// wait, after the others.
func (s *Service) SyncAgentsByHand(ctx context.Context, connID string) (*SyncResult, error) {
	s.mu.Lock()
	for key, w := range s.labelWaits {
		if strings.HasPrefix(key, connID+"/") {
			w.until, w.pause = 0, 0
			s.labelWaits[key] = w
		}
	}
	s.mu.Unlock()
	return s.SyncAgentsNow(ctx, connID)
}

// SyncAgentsNow runs the agent sync of one connection unless one is
// running already (ErrSyncRunning), and stores its outcome.
func (s *Service) SyncAgentsNow(ctx context.Context, connID string) (*SyncResult, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	if !c.Enabled || !c.Sync.Agents {
		return nil, ErrSyncOff
	}
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	if err := s.claimSyncFor(ctx, connID, SyncAgents, token, agentSyncClaim); err != nil {
		return nil, err
	}
	// Wazuh gets the sync's time but a reserve; the database work after
	// it has a context of its own
	base := context.WithoutCancel(ctx)
	wazuhCtx, cancelWazuh := context.WithTimeout(base, agentSyncDeadline-syncReserve)
	defer cancelWazuh()
	var requests int64
	wazuhCtx = withRequestCounter(wazuhCtx, &requests)
	dbCtx, cancelDB := context.WithTimeout(base, agentSyncDeadline)
	defer cancelDB()
	started := s.o.Now()
	run := &syncRun{connID: c.ID, gen: c.InventoryGen, token: token, kind: SyncAgents, db: s.o.DB}
	res := s.syncAgents(wazuhCtx, dbCtx, c, run, &requests)
	res.Requests = int(atomic.LoadInt64(&requests))
	res.DurationMS = s.o.Now().Sub(started).Milliseconds()
	// The record and the claim's release have a short context of their
	// own, also when the sync used all of its time
	final, cancelFinal := context.WithTimeout(base, 15*time.Second)
	defer cancelFinal()
	s.storeSync(final, c, run, SyncAgents, started, res)
	s.releaseSync(final, connID, SyncAgents, token)
	s.metrics.agentSync(c.ID, res.Error == "" && res.Complete, float64(res.DurationMS)/1000, s.o.Now())
	return res, nil
}

// syncAgents reads the agents with wazuhCtx, writes them with dbCtx,
// reads due labels within what is left of the budget, and then links and
// suggests from what is stored.
func (s *Service) syncAgents(wazuhCtx, dbCtx context.Context, c *Connection, run *syncRun, requests *int64) *SyncResult {
	res := &SyncResult{ConnectionID: c.ID, Notes: []string{}}
	if groupMissing(c) {
		res.Error = fmt.Sprintf(refusalNoGroup, OrgGroupName(c.OrgID))
		return res
	}
	cl, err := s.clientFor(c)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	// The version the manager answers now: a manager that moved to
	// Wazuh 5 gets the Wazuh 5 client from here on, without a test
	chosen, root, rootRead := answeredClient(wazuhCtx, cl)
	if rootRead {
		cl = chosen
		if v := root.Version; v.String() != c.Version {
			if _, err := s.o.DB.Exec(dbCtx, `UPDATE wazuh_connections SET version = ? WHERE id = ?`, v.String(), c.ID); err == nil {
				c.Version = v.String()
			}
		}
	}
	if c.IndexerURL != "" && (c.Sync.Vulnerabilities || c.Sync.Inventory || c.Sync.Alerts) {
		if err := s.refreshStateManager(wazuhCtx, dbCtx, cl, c, run); err != nil {
			res.Error = stateError(err)
			return res
		}
	}
	seen, complete, err := listAgents(wazuhCtx, cl, c.AgentGroup, res)
	if err != nil {
		res.Error = err.Error()
	} else {
		// Signed in under its own login: the connection counts on its
		// manager from now, and only now may it hear about the others
		// (a refusal before any login would let an address be probed).
		// What the manager said of itself in this run's root read goes
		// with the proof (W98); the write holds only while the address
		// and login are still the ones this run signed in with
		s.proveBySync(dbCtx, c, root, rootRead)
		if refusal, err := s.sharedRefusal(dbCtx, c); err != nil || refusal != "" {
			res.Error, res.Complete = refusal, false
			if err != nil {
				res.Error = err.Error()
			}
			return res
		}
		// The agents NeoDesk registered that wait for the organization's
		// group join it once they connected; the next sync lists them. An
		// agent whose check isn't done, or that was taken out again, is
		// not stored, also when the group listed it this time
		hold, err := s.moveWaitingRegistrations(wazuhCtx, dbCtx, cl, c, seen, res)
		if err != nil {
			res.Error, res.Complete = err.Error(), false
			return res
		}
		for id := range hold {
			delete(seen, id)
		}
	}
	// On a version NeoDesk doesn't support, what is stored stays as it is:
	// nothing is marked gone, relinked or suggested
	if errors.Is(err, ErrNotInWazuh5) {
		return res
	}
	res.Complete = complete && err == nil
	if s.afterAgentList != nil {
		s.afterAgentList()
	}
	now := s.o.Now().UnixMilli()
	stop := func(err error) bool {
		if err == nil {
			return false
		}
		if errors.Is(err, errSuperseded) {
			res.Error, res.Complete = errSuperseded.Error(), false
			return true
		}
		if res.Error == "" {
			res.Error = err.Error()
		}
		return false
	}
	if err := s.writeAgents(dbCtx, c, run, seen, res.Complete, now, res); err != nil {
		stop(err)
		if res.Error == "" {
			res.Error = err.Error()
		}
		return res
	}
	for id, a := range seen {
		if a.Status != "active" {
			s.labelsAnswered(c.ID, id)
		}
	}
	left := labelCap(c) - int(atomic.LoadInt64(requests))
	if stop(s.readLabels(wazuhCtx, dbCtx, c, run, cl, left, now, res)) {
		return res
	}
	if stop(s.relink(dbCtx, c, run, now, res)) {
		return res
	}
	switch err := s.writeFields(dbCtx, c, run); {
	case err == nil:
	case errors.Is(err, errFieldsChanged):
		res.Notes = append(res.Notes, "the kept device fields were not written: a link or a device changed meanwhile; the next sync writes them")
	case errors.Is(err, errSuperseded):
		stop(err)
	case res.Error == "":
		res.Error = "the kept device fields can't be written: " + err.Error()
	}
	return res
}

// errSuperseded is a sync whose connection changed (another API address
// or agent group) or that lost its claim while it ran: it writes nothing
// more and records nothing.
var errSuperseded = errors.New("superseded: the connection changed or another sync took over while this one ran")

// syncRun is one sync: its connection, the inventory generation it
// started under, and its claim.
type syncRun struct {
	connID string
	gen    int64
	token  string
	db     *store.DB
	kind   string
}

// guard runs first in every transaction of the sync. It locks the
// connection's row (the settings transaction that changes the address or
// the group writes the same row, so the two never interleave) and checks
// that the generation is the one the sync started under and that the
// sync still holds its claim; errSuperseded otherwise. A nil run (a
// relink on request) checks nothing.
func (r *syncRun) guard(ctx context.Context, q store.Querier) error {
	if r == nil {
		return nil
	}
	res, err := q.Exec(ctx, `UPDATE wazuh_connections SET inventory_gen = inventory_gen WHERE id = ? AND inventory_gen = ?`, r.connID, r.gen)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSuperseded
	}
	res, err = q.Exec(ctx, `UPDATE wazuh_syncs SET claim_token = claim_token WHERE connection_id = ? AND kind = ? AND claim_token = ?
		AND claim_until_ms >= `+dbNow(r.db), r.connID, r.kind, r.token)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSuperseded
	}
	return nil
}

// listAgents pages through the agents (of one group when group is set).
// Wazuh's total can change between pages (an agent added or removed
// meanwhile shifts the pages), so the list counts as complete only when
// no page failed or came back in part, every page said the same total, as
// many distinct agents were read as that total, nothing was left out for
// MaxAgentsPerConnection, and, without a group, the manager's own agent
// is among them: a role narrowed to some agents answers with fewer items
// instead of refusing. A list that is complete by these rules can still
// miss an agent that moved between pages, so an agent counts as gone only
// after two complete lists in a row (writeAgents).
func listAgents(ctx context.Context, cl Client, group string, res *SyncResult) (map[string]Agent, bool, error) {
	seen := map[string]Agent{}
	complete, total, offset := true, -1, 0
	for page := 0; ; page++ {
		if page >= maxAgentPages {
			return seen, false, nil
		}
		p, err := cl.Agents(ctx, AgentQuery{Offset: offset, Limit: MaxAgentPage, Group: group})
		if err != nil {
			return seen, false, err
		}
		if p.Partial || len(p.Failed) > 0 {
			complete = false
		}
		if total >= 0 && p.Total != total {
			complete = false
		}
		total = p.Total
		for _, a := range p.Agents {
			if _, dup := seen[a.ID]; dup {
				complete = false
			}
			if len(seen) >= maxAgentsPerConnection {
				res.Capped, res.Complete, complete = true, false, false
				break
			}
			seen[a.ID] = a
		}
		offset += len(p.Agents)
		if res.Capped || len(p.Agents) == 0 || offset >= p.Total {
			break
		}
	}
	res.Total = max(total, 0)
	res.Agents = len(seen)
	if len(seen) != res.Total {
		complete = false
	}
	if m := cl.ManagerAgent(); m != "" && group == "" {
		if _, ok := seen[m]; !ok {
			complete = false
		}
	}
	return seen, complete, nil
}

// writeAgents stores the agents read. An agent is its id together with
// its registration: when Wazuh gave the id to a new registration, the old
// row goes with its link, proofs, refusals, label and suggestions, and the
// agent starts afresh. Rows whose values didn't change are only marked
// seen. After a complete read, an agent Wazuh doesn't list counts as
// missed; missed in two complete reads in a row it is gone and its link
// ends; gone longer than AgentGrace it is removed.
func (s *Service) writeAgents(ctx context.Context, c *Connection, run *syncRun, seen map[string]Agent, complete bool, now int64, res *SyncResult) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		return s.writeAgentsIn(ctx, tx, c, seen, complete, now, res)
	})
}

// writeAgentsIn is writeAgents in tx. The rows a connection keeps are
// capped at maxAgentsPerConnection: past it no new row is made and the
// run is not complete, also when one listing alone was within it.
func (s *Service) writeAgentsIn(ctx context.Context, db *store.Tx, c *Connection, seen map[string]Agent, complete bool, now int64, res *SyncResult) error {
	known, err := loadAgents(ctx, db, `connection_id = ?`, c.ID)
	if err != nil {
		return err
	}
	byID := make(map[string]*AgentRow, len(known))
	for _, a := range known {
		byID[a.AgentID] = a
	}
	var unchanged []string
	stored := len(known)
	for _, a := range seen {
		row, ok := cleanAgent(a)
		if !ok {
			res.Hidden++
			continue
		}
		res.Hidden += row.HiddenCount
		row.ConnectionID, row.LastSeenMS = c.ID, now
		old := byID[row.AgentID]
		if old != nil && old.RegisteredMS != 0 && row.RegisteredMS != 0 && old.RegisteredMS != row.RegisteredMS {
			if err := s.removeAgentIn(ctx, db, c.ID, old.AgentID); err != nil {
				return err
			}
			res.Reregistered++
			stored--
			old = nil
		}
		if old != nil {
			if old.GoneMS == 0 && old.Missed == 0 && sameFromWazuh(old, &row) {
				unchanged = append(unchanged, row.AgentID)
				continue
			}
			if err := updateSeen(ctx, db, &row); err != nil {
				return err
			}
			// Phase 5 names agents <host>-<device id>: a renamed agent may
			// carry another label, so it is read again
			if old.Name != row.Name {
				if _, err := db.Exec(ctx, `UPDATE wazuh_agents SET label_read_ms = 0 WHERE connection_id = ? AND agent_id = ?`, c.ID, row.AgentID); err != nil {
					return err
				}
			}
			continue
		}
		if stored >= maxAgentsPerConnection {
			res.Capped, res.Complete, complete = true, false, false
			continue
		}
		stored++
		row.FirstSeenMS = now
		if c.Scope == ScopeOrganization {
			row.OrgID = c.OrgID
		}
		if err := insertAgent(ctx, db, &row); err != nil {
			return err
		}
		res.New++
	}
	if err := touchSeen(ctx, db, c.ID, unchanged, now); err != nil {
		return err
	}
	if !complete {
		return nil
	}
	for _, a := range known {
		if _, ok := seen[a.AgentID]; ok {
			continue
		}
		switch {
		case a.GoneMS == 0 && a.Missed+1 < 2:
			if _, err := db.Exec(ctx, `UPDATE wazuh_agents SET missed = missed + 1 WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`,
				c.ID, a.AgentID); err != nil {
				return err
			}
		case a.GoneMS == 0:
			// Gone: its link ends with it
			if _, err := db.Exec(ctx, `UPDATE wazuh_agents SET gone_ms = ?, missed = missed + 1, device_id = '', link_kind = '', linked_ms = 0,
				linked_by = '', org_id = ?, rev = rev + 1 WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`,
				now, nullable(rowOrg(c, nil, "")), c.ID, a.AgentID); err != nil {
				return err
			}
			if err := s.deleteAgentState(ctx, db, c.ID, a.AgentID, ""); err != nil {
				return err
			}
			res.Gone++
			if a.DeviceID != "" {
				res.Unlinked++
			}
		case now-a.GoneMS >= AgentGrace.Milliseconds():
			if err := s.removeAgentIn(ctx, db, c.ID, a.AgentID); err != nil {
				return err
			}
			res.Removed++
		}
	}
	return nil
}

// removeAgentIn removes an agent's row with its suggestions in q, a
// transaction of the caller's: a registration and its suggestions go
// together.
func (s *Service) removeAgentIn(ctx context.Context, q *store.Tx, connID, agentID string) error {
	if _, err := q.Exec(ctx, `DELETE FROM wazuh_link_suggestions WHERE connection_id = ? AND agent_id = ?`, connID, agentID); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `DELETE FROM wazuh_agents WHERE connection_id = ? AND agent_id = ?`, connID, agentID); err != nil {
		return err
	}
	return s.deleteAgentState(ctx, q, connID, agentID, "")
}

// labelCap is how many requests one sync may send for listing and
// labels together: half of what the connection's budget allows between
// two syncs, the other half staying free for the rest of NeoDesk's
// requests. The label reads get what the listing left of it.
func labelCap(c *Connection) int {
	n := c.Budget * int(AgentSyncEvery/time.Minute) / 2
	return max(n, 1)
}

// readLabels reads the labels of the connected agents that are due: never
// read, read before their name changed, or read longer ago than
// LabelRecheck. Wazuh answers only for connected agents, so an agent that
// is not keeps the label last read. At most limit reads, oldest first.
//
// An agent that hangs keeps Wazuh's API busy for a minute, and nobody else
// gets an answer meanwhile (timedOut). So the reading ends there for this
// sync, which is no error. That agent then comes after all others, so the
// next sync goes on with them, and waits when it doesn't answer that one
// either (labelWait). The notes name it until it answers or loses its
// connection.
func (s *Service) readLabels(wazuhCtx, dbCtx context.Context, c *Connection, run *syncRun, cl Client, limit int, now int64, res *SyncResult) error {
	due, err := loadAgents(dbCtx, s.o.DB, `connection_id = ? AND gone_ms = 0 AND status = 'active' AND agent_id <> ?
		AND (label_read_ms = 0 OR label_read_ms < ?) ORDER BY label_read_ms, agent_id`,
		c.ID, cl.ManagerAgent(), now-LabelRecheck.Milliseconds())
	if err != nil {
		return err
	}
	due, silent := s.labelsDue(due, now)
	waiting := len(silent)
	res.LabelsLeft = waiting
	type read struct {
		a  *AgentRow
		id string
	}
	var reads []read
	var readErr error
	for i, a := range due {
		if i >= limit {
			res.LabelsLeft = waiting + len(due) - i
			break
		}
		labels, err := cl.AgentLabels(wazuhCtx, a.AgentID)
		if errors.Is(err, ErrAgentNotActive) {
			continue
		}
		if err != nil {
			res.LabelsLeft = waiting + len(due) - i
			if timedOut(err) && wazuhCtx.Err() == nil {
				s.labelsWait(a, now)
				silent = append(silent, a)
			} else {
				readErr = err
			}
			break
		}
		s.labelsAnswered(c.ID, a.AgentID)
		id := strings.TrimSpace(labels[LabelDeviceID])
		if id != "" && !DeviceIDPattern.MatchString(id) {
			id = ""
			res.Hidden++
		}
		reads = append(reads, read{a, id})
	}
	if len(silent) > 0 {
		res.Notes = append(res.Notes, silentAgentsNote(silent))
	}
	if len(reads) > 0 {
		// The labels read go in together, each onto the row it was read
		// for: a row removed or registered anew meanwhile keeps its own.
		err := s.o.DB.InTx(dbCtx, func(tx *store.Tx) error {
			if err := run.guard(dbCtx, tx); err != nil {
				return err
			}
			for _, r := range reads {
				out, err := tx.Exec(dbCtx, `UPDATE wazuh_agents SET label_device_id = ?, label_read_ms = ?, rev = rev + 1
					WHERE connection_id = ? AND agent_id = ? AND row_key = ?`, r.id, now, c.ID, r.a.AgentID, r.a.RowKey)
				if err != nil {
					return err
				}
				if n, _ := out.RowsAffected(); n > 0 {
					res.LabelsRead++
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return readErr
}

// labelWait is an agent that didn't answer for its labels: its
// registration, when it is asked again, and the pause that led there. It is
// kept in memory only: after a restart each such agent is asked once more.
type labelWait struct {
	rowKey string
	until  int64
	pause  time.Duration
}

func labelWaitKey(connID, agentID string) string { return connID + "/" + agentID }

// labelsDue are the agents of due that can be asked now, the ones that
// didn't answer the last time at the end, and those that still wait.
func (s *Service) labelsDue(due []*AgentRow, now int64) (ask, silent []*AgentRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last []*AgentRow
	for _, a := range due {
		switch w, ok := s.labelWaits[labelWaitKey(a.ConnectionID, a.AgentID)]; {
		case !ok || w.rowKey != a.RowKey:
			ask = append(ask, a)
		case w.until <= now:
			last = append(last, a)
		default:
			silent = append(silent, a)
		}
	}
	return append(ask, last...), silent
}

// labelsWait notes that an agent didn't answer. The next sync asks it
// again: Wazuh is slow with the first requests after a start. From the
// second time in a row on it waits labelRetry, doubled each time up to
// LabelRecheck.
func (s *Service) labelsWait(a *AgentRow, now int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.labelWaits == nil {
		s.labelWaits = map[string]labelWait{}
	}
	key := labelWaitKey(a.ConnectionID, a.AgentID)
	var pause time.Duration
	if w, ok := s.labelWaits[key]; ok && w.rowKey == a.RowKey {
		pause = min(max(2*w.pause, labelRetry), LabelRecheck)
	}
	s.labelWaits[key] = labelWait{rowKey: a.RowKey, until: now + pause.Milliseconds(), pause: pause}
}

// labelsAnswered ends an agent's wait: it answered, or it lost its
// connection, so it is asked as soon as it is back.
func (s *Service) labelsAnswered(connID, agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.labelWaits, labelWaitKey(connID, agentID))
}

// silentAgentsNote names the agents that didn't answer for their labels,
// the first few of many. It puts it as what Wazuh got: Wazuh gives up in the
// same way when somebody else keeps its API busy at that moment.
func silentAgentsNote(silent []*AgentRow) string {
	const most = 5
	names := make([]string, 0, most)
	for _, a := range silent[:min(len(silent), most)] {
		name := a.AgentID
		if a.Name != "" {
			name += " (" + a.Name + ")"
		}
		names = append(names, name)
	}
	if len(silent) == 1 {
		return "Wazuh got no answer in time when it asked agent " + names[0] + " for its labels. The other agents were synced. NeoDesk asks again by itself, after a while and when the agent reconnects."
	}
	list := strings.Join(names, ", ")
	if n := len(silent) - most; n > 0 {
		list += fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf("Wazuh got no answer in time when it asked %d agents for their labels: %s. The other agents were synced. NeoDesk asks again by itself, after a while and when they reconnect.", len(silent), list)
}

// ---- the record of each sync

// SyncState is what wazuh_syncs holds of one kind of sync.
type SyncState struct {
	LastRunMS  int64
	LastOKMS   int64
	DurationMS int64
	Requests   int
	Complete   bool
	Hidden     int
	Error      string
	Running    bool
	Capped     bool
	// Notes are what the last run named for people (SyncResult.Notes)
	Notes       []string
	DeviceCount int
}

func (s *Service) ensureSyncRow(ctx context.Context, connID, kind string) {
	_, _ = s.o.DB.Exec(ctx, `INSERT INTO wazuh_syncs (connection_id, kind) VALUES (?, ?) ON CONFLICT DO NOTHING`, connID, kind)
}

// claimSyncFor takes the claim of a connection's sync of a kind for d by
// the database's clock; ErrSyncRunning when another run holds it.
func (s *Service) claimSyncFor(ctx context.Context, connID, kind, token string, d time.Duration) error {
	s.ensureSyncRow(ctx, connID, kind)
	db := s.o.DB
	err := affected(db.Exec(ctx, `UPDATE wazuh_syncs SET claim_token = ?, claim_until_ms = `+dbNow(db)+` + ?
		WHERE connection_id = ? AND kind = ? AND (claim_token = '' OR claim_until_ms < `+dbNow(db)+`)`,
		token, d.Milliseconds(), connID, kind))
	if errors.Is(err, ErrChanged) {
		return ErrSyncRunning
	}
	return err
}

func (s *Service) releaseSync(ctx context.Context, connID, kind, token string) {
	_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_syncs SET claim_token = '', claim_until_ms = 0 WHERE connection_id = ? AND kind = ? AND claim_token = ?`,
		connID, kind, token)
}

// maxStoredNotes is how many notes of a run its record keeps.
const maxStoredNotes = 50

// notesJSON is the notes as the record keeps them: the first ones, each
// clipped, and how many more there were.
func notesJSON(notes []string) string {
	kept := []string{}
	for _, n := range notes[:min(len(notes), maxStoredNotes)] {
		kept = append(kept, clip(n, 1000))
	}
	if more := len(notes) - len(kept); more > 0 {
		kept = append(kept, fmt.Sprintf("and %d more", more))
	}
	raw, _ := json.Marshal(kept)
	return string(raw)
}

// storeSync writes the run's record, only while the run still holds its
// claim under the generation it started with. A superseded run writes
// none: a changed address or group dropped the record with the
// inventory, and a lost claim belongs to the run that took it over. Its
// result (the answer of a sync on request) says "superseded".
func (s *Service) storeSync(ctx context.Context, c *Connection, run *syncRun, kind string, started time.Time, res *SyncResult) {
	// The last success moves on only for a run that read the whole list
	// without an error
	okMS := "last_ok_ms"
	ok := res.Error == "" && res.Complete
	if ok {
		okMS = "?"
	}
	args := []any{nullable(c.OrgID), started.UnixMilli(), res.DurationMS, res.Requests, boolInt(res.Complete), boolInt(res.Capped),
		res.Hidden, res.Agents, boolInt(res.Error != ""), res.PageSize, clip(res.Error, 500), notesJSON(res.Notes)}
	if ok {
		args = append([]any{s.o.Now().UnixMilli()}, args...)
	}
	_ = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_syncs SET last_ok_ms = `+okMS+`, org_id = ?, last_run_ms = ?, duration_ms = ?, requests = ?,
			complete = ?, capped = ?, hidden_count = ?, device_count = ?, error_count = error_count + ?, page_size = ?, error = ?, notes = ? WHERE connection_id = ? AND kind = ?`, append(args, c.ID, kind)...)
		return err
	})
}

// SyncStateOf reads the record of a connection's sync of a kind; the
// zero state before the first.
func (s *Service) SyncStateOf(ctx context.Context, connID, kind string) (SyncState, error) {
	var st SyncState
	var complete, capped int
	var token, notes string
	var until int64
	err := s.o.DB.QueryRow(ctx, `SELECT last_run_ms, last_ok_ms, duration_ms, requests, complete, capped, hidden_count, device_count, error, notes,
		claim_token, claim_until_ms FROM wazuh_syncs WHERE connection_id = ? AND kind = ?`, connID, kind).Scan(&st.LastRunMS, &st.LastOKMS,
		&st.DurationMS, &st.Requests, &complete, &capped, &st.Hidden, &st.DeviceCount, &st.Error, &notes, &token, &until)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return st, nil
		}
		return st, err
	}
	st.Complete, st.Capped = complete != 0, capped != 0
	st.Notes = []string{}
	if notes != "" {
		_ = json.Unmarshal([]byte(notes), &st.Notes)
	}
	st.Running = token != "" && until > s.o.Now().UnixMilli()
	return st, nil
}

// RunAgentSync runs the agent sync of every connection that is due, every
// minute, on the instance that holds the lease wazuh-sync, until ctx
// ends.
func (s *Service) RunAgentSync(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if s.o.SyncLease == nil || s.o.SyncLease() {
			s.SyncDue(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// SyncDue runs the agent sync of each connection whose last run is
// AgentSyncEvery or longer ago.
func (s *Service) SyncDue(ctx context.Context) {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return
	}
	now := s.o.Now().UnixMilli()
	for _, c := range conns {
		if ctx.Err() != nil {
			return
		}
		if !c.Enabled || !c.Sync.Agents {
			continue
		}
		st, err := s.SyncStateOf(ctx, c.ID, SyncAgents)
		if err != nil || now-st.LastRunMS < AgentSyncEvery.Milliseconds() {
			continue
		}
		_, _ = s.SyncAgentsNow(ctx, c.ID)
	}
}

// agentGauges counts the agents, links and open suggestions of every
// connection for the metrics, in three grouped queries. A connection
// whose rows can't be read has none.
func (s *Service) agentGauges() *agentGauges {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := &agentGauges{agents: map[[2]string]float64{}, links: map[[2]string]float64{}, suggestions: map[string]float64{}}
	read := func(query string, fn func(conn, label string, n float64)) {
		rows, err := s.o.DB.Query(ctx, query)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var conn, label string
			var n int64
			if rows.Scan(&conn, &label, &n) == nil {
				fn(conn, label, float64(n))
			}
		}
	}
	read(`SELECT connection_id, CASE WHEN gone_ms <> 0 THEN 'gone' WHEN status = '' THEN 'unknown' ELSE status END, COUNT(*)
		FROM wazuh_agents GROUP BY 1, 2`, func(conn, st string, n float64) { g.agents[[2]string{conn, st}] = n })
	read(`SELECT connection_id, link_kind, COUNT(*) FROM wazuh_agents WHERE gone_ms = 0 AND device_id <> '' GROUP BY 1, 2`,
		func(conn, kind string, n float64) { g.links[[2]string{conn, kind}] = n })
	read(`SELECT connection_id, 'open', COUNT(*) FROM wazuh_link_suggestions WHERE state = 'open' GROUP BY 1`,
		func(conn, _ string, n float64) { g.suggestions[conn] = n })
	return g
}

// proveBySync keeps a sync's sign-in as the connection's API proof, with
// the identity the root answered in the same run. A client of no base (a
// test's) reads no root: the proof is kept without an identity, which
// ties no connection to another.
func (s *Service) proveBySync(ctx context.Context, c *Connection, root Info, rootRead bool) {
	host, cert := c.ManagerHost, c.APICertSHA256
	if rootRead {
		host, cert = root.Hostname, root.CertSHA256
	}
	proven := c.ProvenMS
	if proven == 0 {
		proven = s.o.Now().UnixMilli()
	}
	if proven == c.ProvenMS && host == c.ManagerHost && cert == c.APICertSHA256 {
		return
	}
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET proven_ms = ?, manager_host = ?, api_cert_sha256 = ?
		WHERE id = ? AND api_url = ? AND api_user = ? AND api_password_sealed = ?`,
		proven, host, cert, c.ID, c.APIURL, c.APIUser, c.APIPasswordSealed)
	if err != nil {
		return
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		c.ProvenMS, c.ManagerHost, c.APICertSHA256 = proven, host, cert
	}
}
