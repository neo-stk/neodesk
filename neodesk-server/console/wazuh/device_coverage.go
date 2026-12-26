package wazuh

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// DeviceCoverage counts devices by their Wazuh agent, over the
// connections that sync agents: each device once, also when several
// connections see it.
type DeviceCoverage struct {
	// Devices the connections see
	Devices int `json:"device_count"`
	// Linked devices have an agent; WithoutAgent have none
	Linked       int `json:"linked_count"`
	WithoutAgent int `json:"without_agent_count"`
	// Disconnected and Outdated devices have an agent that is
	// disconnected, or older than its manager
	Disconnected int `json:"disconnected_count"`
	Outdated     int `json:"outdated_count"`
}

// coverageCache holds the coverage of recent scopes for levelsCacheFor:
// an open dashboard asks every minute.
type coverageCache struct {
	mu   sync.Mutex
	byID map[string]cachedCoverage
}

type cachedCoverage struct {
	at       time.Time
	coverage DeviceCoverage
}

// DeviceCoverageOf counts the devices named, or every device when limited
// is false. connections, when not nil, are the only connections that
// count: the ones the account reads.
func (s *Service) DeviceCoverageOf(ctx context.Context, devices []string, limited bool, connections []string) (*DeviceCoverage, error) {
	key, now := scopeKey(devices, limited), s.o.Now()
	if connections != nil {
		key += "|" + scopeKey(connections, true)
	}
	cache := &s.coverages
	cache.mu.Lock()
	hit, ok := cache.byID[key]
	cache.mu.Unlock()
	if ok && now.Sub(hit.at) < levelsCacheFor && !now.Before(hit.at) {
		return &hit.coverage, nil
	}
	out, err := s.countDeviceCoverage(ctx, devices, limited, connections)
	if err != nil {
		return nil, err
	}
	cache.mu.Lock()
	if cache.byID == nil || len(cache.byID) >= levelsCacheMax {
		cache.byID = map[string]cachedCoverage{}
	}
	cache.byID[key] = cachedCoverage{at: now, coverage: *out}
	cache.mu.Unlock()
	return out, nil
}

func (s *Service) countDeviceCoverage(ctx context.Context, devices []string, limited bool, connections []string) (*DeviceCoverage, error) {
	counts := set(devices)
	reads := set(connections)
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil, err
	}
	type agentOf struct{ linked, disconnected, outdated bool }
	seen := map[string]agentOf{}
	for _, c := range conns {
		if !c.Enabled || !c.Sync.Agents || (connections != nil && !reads[c.ID]) || s.showsNothing(ctx, c) {
			continue
		}
		s.expireReports(ctx, c.ID)
		visible, err := s.visibleDevices(ctx, c)
		if err != nil {
			return nil, err
		}
		for id := range visible {
			if !limited || counts[id] {
				seen[id] = seen[id]
			}
		}
		agents, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0 AND device_id <> ''`, c.ID)
		if err != nil {
			return nil, err
		}
		managerNum := s.managerVersion(ctx, c)
		for _, a := range agents {
			d, ok := seen[a.DeviceID]
			if !ok || !linkFits(c, visible, a) {
				continue
			}
			d.linked = true
			d.disconnected = d.disconnected || a.Status == "disconnected"
			d.outdated = d.outdated || (a.VersionNum > 0 && managerNum > 0 && a.VersionNum < managerNum)
			seen[a.DeviceID] = d
		}
	}
	out := &DeviceCoverage{Devices: len(seen)}
	for _, d := range seen {
		if !d.linked {
			out.WithoutAgent++
			continue
		}
		out.Linked++
		if d.disconnected {
			out.Disconnected++
		}
		if d.outdated {
			out.Outdated++
		}
	}
	return out, nil
}

func set(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// DeviceWithoutAgent is a device a connection sees and no agent of it is
// linked to.
type DeviceWithoutAgent struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
}

// DeviceWithoutAgentList is a page of them and how many match.
type DeviceWithoutAgentList struct {
	Devices []DeviceWithoutAgent `json:"devices"`
	Total   int                  `json:"total_count"`
	Offset  int                  `json:"offset"`
	Limit   int                  `json:"limit"`
}

// DevicesWithoutAgent lists the devices a connection sees that no agent
// of it is linked to, by name: the devices its coverage counts as
// without an agent. search matches a device's id or name. devices, when
// limited, are the only ones listed.
func (s *Service) DevicesWithoutAgent(ctx context.Context, connID, search string, offset, limit int, devices []string, limited bool) (*DeviceWithoutAgentList, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	s.expireReports(ctx, c.ID)
	scope, args := scopeCondition(c)
	where := peersAlive(s.o.DB) + scope + ` AND NOT EXISTS (SELECT 1 FROM wazuh_agents a WHERE a.connection_id = ? AND a.device_id = p.id AND a.gone_ms = 0 AND ` +
		linkFitsSQL(c) + `)`
	args = append(args, c.ID)
	const name = `COALESCE(NULLIF(p.display_name, ''), p.hostname, '')`
	if q := strings.ToLower(strings.TrimSpace(search)); q != "" {
		like := "%" + likeEscape(q) + "%"
		where += ` AND (LOWER(p.id) LIKE ? ESCAPE '\' OR ` + store.FoldCaseSQL(s.o.DB.Dialect(), name) + ` LIKE ? ESCAPE '\')`
		args = append(args, like, like)
	}
	out := &DeviceWithoutAgentList{Devices: []DeviceWithoutAgent{}, Offset: max(offset, 0), Limit: limit}
	if out.Limit <= 0 {
		out.Limit = 50
	}
	out.Limit = min(out.Limit, MaxAgentList)
	query := `SELECT p.id, ` + name + ` AS name FROM peers p WHERE ` + where + ` ORDER BY LOWER(` + name + `), p.id`
	allowed := set(devices)
	if !limited {
		if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM peers p WHERE `+where, args...).Scan(&out.Total); err != nil {
			return nil, err
		}
		query += ` LIMIT ? OFFSET ?`
		args = append(args, out.Limit, out.Offset)
	}
	rows, err := s.o.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DeviceWithoutAgent
		if err := rows.Scan(&d.DeviceID, &d.DeviceName); err != nil {
			return nil, err
		}
		if limited {
			// An account that sees some devices only: the page is cut here
			if !allowed[d.DeviceID] {
				continue
			}
			out.Total++
			if out.Total <= out.Offset || len(out.Devices) == out.Limit {
				continue
			}
		}
		out.Devices = append(out.Devices, d)
	}
	return out, rows.Err()
}

// linkFitsSQL is linkFits for an agent a and a device p in SQL: on a
// connection of the server the row's organization is none or still one
// of the device's (W98).
func linkFitsSQL(c *Connection) string {
	if groupMissing(c) {
		return "1 = 0"
	}
	if c.Scope != ScopeServer {
		return "1 = 1"
	}
	return "(COALESCE(a.org_id, '') = '' OR EXISTS (SELECT 1 FROM org_devices oc WHERE oc.device_id = p.id AND oc.org_id = a.org_id))"
}
