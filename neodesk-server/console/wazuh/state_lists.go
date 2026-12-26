package wazuh

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

const (
	StateListLimit  = 50
	StateListWindow = 10_000
	stateCacheTTL   = time.Minute
	stateCachePages = 256
	stateCacheBytes = 8 << 20
)

const ListVulnerabilities = "vulnerabilities"
const ListSCAChecks = "sca-checks"

type StateListQuery struct {
	Kind, Policy, Severity, Text, Result string
	Offset, Limit                        int
}

var stateListKinds = []string{ListVulnerabilities, ListSCAChecks, "packages", "hotfixes", "services", "users", "browser-extensions", "network-cards"}

func (q StateListQuery) InvalidField() string {
	switch {
	case !slices.Contains(stateListKinds, q.Kind):
		return "kind"
	case q.Kind == ListSCAChecks && !scaPolicyID.MatchString(q.Policy):
		return "policy"
	case q.Severity != "" && (q.Kind != ListVulnerabilities || !slices.Contains(trackedSeverities, q.Severity)):
		return "severity"
	case q.Result != "" && (q.Kind != ListSCAChecks || !slices.Contains([]string{"passed", "failed", "not_applicable"}, q.Result)):
		return "result"
	case len(q.Text) > 64 || stateText(q.Text, 64) != q.Text:
		return "search"
	case q.Limit < 1 || q.Limit > StateListLimit:
		return "limit"
	case q.Offset < 0 || q.Offset > StateListWindow-q.Limit:
		return "offset"
	}
	return ""
}

type StateList struct {
	State        string          `json:"state"`
	ConnectionID string          `json:"connection_id,omitempty"`
	AgentID      string          `json:"agent_id,omitempty"`
	Offset       int             `json:"offset"`
	Limit        int             `json:"limit"`
	Total        int64           `json:"total_count"`
	CachedAt     httpx.MilliTime `json:"cached_at"`
	HasMore      bool            `json:"has_more"`
	Items        json.RawMessage `json:"items"`
}

func (q StateListQuery) feature() string {
	switch q.Kind {
	case ListVulnerabilities:
		return SyncVulnerabilities
	case ListSCAChecks:
		return SyncSCA
	default:
		return SyncInventory
	}
}

type stateCacheKey struct {
	connection, device, deviceKey, agent, registration string
	generation, revision, agentRevision                int64
	query                                              StateListQuery
}

type stateCachePage struct {
	key    stateCacheKey
	result StateList
	until  time.Time
}

// Only processed answers are cached. Cache keys bind a result to the
// feed, credentials, device identity, registration and link revision.
type stateListCache struct {
	mu    sync.Mutex
	order list.List
	items map[stateCacheKey]*list.Element
	bytes int
}

func (c *stateListCache) get(key stateCacheKey, now time.Time) (StateList, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.items[key]
	if el == nil {
		return StateList{}, false
	}
	entry := el.Value.(stateCachePage)
	if !now.Before(entry.until) {
		c.remove(el)
		return StateList{}, false
	}
	c.order.MoveToFront(el)
	return entry.result, true
}

func (c *stateListCache) put(key stateCacheKey, page StateList, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(page.Items) > stateCacheBytes {
		return
	}
	if c.items == nil {
		c.items = make(map[stateCacheKey]*list.Element)
	}
	if prev := c.items[key]; prev != nil {
		c.remove(prev)
	}
	c.items[key] = c.order.PushFront(stateCachePage{key, page, now.Add(stateCacheTTL)})
	c.bytes += len(page.Items)
	for c.bytes > stateCacheBytes || len(c.items) > stateCachePages {
		c.remove(c.order.Back())
	}
}

func (c *stateListCache) remove(el *list.Element) {
	page := el.Value.(stateCachePage)
	delete(c.items, page.key)
	c.bytes -= len(page.result.Items)
	c.order.Remove(el)
}

func (c *stateListCache) invalidate(connection string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if k.connection == connection {
			c.remove(el)
		}
	}
}

func (s *Service) stateListLink(ctx context.Context, deviceID, connID string) (*Connection, *AgentRow, device, string, error) {
	out := device{}
	links, err := loadAgents(ctx, s.o.DB, `device_id = ? AND gone_ms = 0 AND missed = 0 ORDER BY connection_id`, deviceID)
	if err != nil {
		return nil, nil, out, "", err
	}
	var conn *Connection
	var agent *AgentRow
	for _, a := range links {
		if connID != "" && a.ConnectionID != connID {
			continue
		}
		c, err := loadConnection(ctx, s.o.DB, a.ConnectionID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, out, "", err
		}
		if s.showsNothing(ctx, c) {
			continue
		}
		d, err := s.visibleDevice(ctx, c, deviceID)
		if err != nil || !linkFits(c, map[string]device{d.ID: d}, a) {
			continue
		}
		if conn != nil {
			return nil, nil, device{}, "connection_required", nil
		}
		conn, agent, out = c, a, d
	}
	if conn == nil {
		return nil, nil, out, "not_linked", nil
	}
	return conn, agent, out, "", nil
}

// DeviceStateList reads one page for a device after the caller authorizes
// the device. It verifies the link and feed again after the network read.
func (s *Service) DeviceStateList(ctx context.Context, deviceID, connID string, q StateListQuery) (StateList, error) {
	page := StateList{Offset: q.Offset, Limit: q.Limit, Items: json.RawMessage("[]")}
	if bad := q.InvalidField(); bad != "" {
		return page, invalid(bad, "Invalid state list query.")
	}
	c, a, d, reason, err := s.stateListLink(ctx, deviceID, connID)
	if err != nil || reason != "" {
		page.State = reason
		return page, err
	}
	page.ConnectionID, page.AgentID = c.ID, a.AgentID
	s.metrics.stateList(c.ID, q.Kind, false)
	cl := newestClient()
	v := s.stateVersion(ctx, c, cl)
	switch {
	case a.AgentID == cl.ManagerAgent() && q.feature() != SyncSCA:
		page.State = "manager_agent"
	case a.RegisteredMS <= 0:
		page.State = "awaiting_sync"
	default:
		page.State = stateAvailability(c, cl, v, q.feature())
	}
	if page.State != "" {
		return page, nil
	}
	if q.Kind == ListSCAChecks {
		var dev DeviceState
		if err := s.readSCAState(ctx, c, a, &dev, ""); err != nil {
			return page, err
		}
		if dev.SCA == nil {
			page.State = dev.SCAState
			return page, nil
		}
		if !slices.ContainsFunc(dev.SCA.Policies, func(p SCAPolicy) bool { return p.ID == q.Policy }) {
			page.State = "policy_missing"
			return page, nil
		}
	}
	key := stateCacheKey{connection: c.ID, device: d.ID, deviceKey: d.Key, agent: a.AgentID, registration: a.RowKey,
		generation: c.InventoryGen, revision: c.Revision, agentRevision: a.Rev, query: q}
	if got, ok := s.stateCache.get(key, s.o.Now()); ok {
		s.metrics.stateList(c.ID, q.Kind, true)
		return got, nil
	}
	cl, err = s.clientFor(c)
	if err != nil {
		return page, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	page, err = cl.StateList(ctx, v, c.StateManager, stateAgent{ID: a.AgentID, Name: a.Name, RegisteredMS: a.RegisteredMS}, q)
	current, link, dev, why, checkErr := s.stateListLink(ctx, deviceID, c.ID)
	if checkErr != nil {
		return StateList{}, checkErr
	}
	if why != "" || current.InventoryGen != key.generation || current.Revision != key.revision ||
		link.RowKey != key.registration || link.Rev != key.agentRevision || dev.Key != key.deviceKey {
		return StateList{State: "link_changed", Offset: q.Offset, Limit: q.Limit, Items: json.RawMessage("[]")}, nil
	}
	if err != nil {
		return page, err
	}
	page.ConnectionID, page.AgentID = c.ID, a.AgentID
	if page.State == "available" {
		now := s.o.Now()
		page.CachedAt = httpx.MilliTimeOf(now)
		s.stateCache.put(key, page, now)
	}
	return page, nil
}
