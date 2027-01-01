package wazuh

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const inventoryBatchSize = 100

type NetworkCard struct {
	Name string `json:"name"`
	MAC  string `json:"mac_address"`
}

type InventoryState struct {
	NetworkCards      []NetworkCard `json:"network_cards,omitempty"`
	NetworkCardCount  *int64        `json:"network_card_count,omitempty"`
	Serial            string        `json:"serial_number"`
	MACs              []string      `json:"mac_addresses"`
	Hotfixes          int64         `json:"hotfix_count"`
	Services          *int64        `json:"service_count"`
	Users             *int64        `json:"user_count"`
	BrowserExtensions *int64        `json:"browser_extension_count"`
}

func normalizedMAC(s string) string { return macWithout(s, 1) }

// macWithout is s as a MAC address, "" for one with any of the bits set in
// its first byte.
func macWithout(s string, bits byte) string {
	if len(s) > 24 {
		return ""
	}
	mac, err := net.ParseMAC(s)
	if err != nil || len(mac) != 6 || mac[0]&bits != 0 || mac.String() == "00:00:00:00:00:00" {
		return ""
	}
	return mac.String()
}

// A locally administered address can be shared by unrelated guests or
// virtual adapters. It remains visible in inventory.
func scoringMAC(raw string) string {
	if len(raw) > 24 {
		return ""
	}
	return macWithout(strings.Trim(raw, " "), 3)
}

// Inventory targets include unlinked agents for MAC suggestions. Only
// a verified live link gets the rest of the inventory or a device row.
func (s *Service) inventoryTargets(ctx context.Context, c *Connection, manager string, due int64, limit int) ([]stateTarget, error) {
	db := s.o.DB
	rows, err := db.Query(ctx, `SELECT a.agent_id, a.name, a.registered_ms, a.row_key, a.rev, COALESCE(a.org_id, ''),
		COALESCE(p.id, ''), `+deviceKey+`
		FROM wazuh_agents a JOIN wazuh_connections c ON c.id = a.connection_id
		LEFT JOIN peers p ON p.id = a.device_id AND `+peersAlive(db)+stateScope()+`
		LEFT JOIN wazuh_device_state s ON `+stateLinks+` AND s.kind = ?
		WHERE c.id = ? AND c.inventory_gen = ? AND a.gone_ms = 0 AND a.missed = 0 AND a.agent_id <> ?
		AND a.name <> '' AND a.registered_ms > 0 AND (c.scope = 'server' OR c.org_id = a.org_id)
		AND (CASE WHEN p.id IS NULL THEN a.inventory_attempt_ms ELSE COALESCE(s.attempt_ms, 0) END) <= ?
		ORDER BY CASE WHEN p.id IS NULL THEN a.inventory_attempt_ms ELSE COALESCE(s.attempt_ms, 0) END, a.agent_id LIMIT ?`,
		SyncInventory, c.ID, c.InventoryGen, manager, due, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stateTarget
	for rows.Next() {
		var t stateTarget
		if err := rows.Scan(&t.agentID, &t.name, &t.registeredMS, &t.rowKey, &t.rev, &t.device.OrgID, &t.device.ID, &t.device.Key); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) writeInventoryMACs(ctx context.Context, run *syncRun, targets []stateTarget, found map[string]InventoryState, now int64) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		for _, t := range targets {
			v, ok := found[t.agentID]
			macs, _ := json.Marshal(v.MACs)
			_, err := tx.Exec(ctx, `UPDATE wazuh_agents SET inventory_attempt_ms = ?,
				inventory_macs = CASE WHEN ? = 1 THEN ? ELSE inventory_macs END
				WHERE connection_id = ? AND agent_id = ? AND row_key = ? AND rev = ? AND gone_ms = 0 AND missed = 0`,
				now, store.BoolInt(ok), string(macs), run.connID, t.agentID, t.rowKey, t.rev)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) syncInventoryState(ctx context.Context, c *Connection, limit int) (*SyncResult, error) {
	return s.runDeviceState(ctx, c, SyncInventory, func(ctx context.Context, cl Client, run *syncRun, started time.Time, res *SyncResult) error {
		size, err := s.statePageSize(ctx, run, inventoryBatchSize)
		if err != nil {
			return err
		}
		res.PageSize = size
		targets, err := s.inventoryTargets(ctx, c, cl.ManagerAgent(), started.Add(-stateEvery).UnixMilli(), size*limit)
		if err != nil {
			return err
		}
		if len(targets) > 0 {
			if err := s.beginStateRound(ctx, run, cl.ManagerAgent(), started.UnixMilli()); err != nil {
				return err
			}
		}
		version := s.stateVersion(ctx, c, cl)
		var failed error
		for i := 0; i < len(targets); i += size {
			batch := targets[i:min(i+size, len(targets))]
			agents := make([]stateAgent, 0, len(batch))
			var linked []stateTarget
			for _, t := range batch {
				agents = append(agents, stateAgent{ID: t.agentID, Name: t.name, Linked: t.device.ID != ""})
				if t.device.ID != "" {
					linked = append(linked, t)
				}
			}
			found, readErr := cl.InventorySummary(ctx, version, c.StateManager, agents)
			if readErr != nil {
				failed = readErr
				res.PageSize = min(res.PageSize, smallerStatePage(size, readErr))
			}
			if err := s.writeInventoryMACs(ctx, run, batch, found, started.UnixMilli()); err != nil {
				return err
			}
			observations := make(map[string]stateObservation, len(linked))
			for _, t := range linked {
				if value, ok := found[t.agentID]; ok {
					observations[t.agentID] = stateObservation{value: value}
				}
			}
			n, err := s.writeState(ctx, c, run, linked, observations, started.UnixMilli(), true)
			if err != nil {
				return err
			}
			res.Agents += n
		}
		if failed == nil && len(targets) > 0 {
			res.PageSize = min(inventoryBatchSize, size*2)
		}
		return failed
	})
}

func (s *Service) readInventoryState(ctx context.Context, c *Connection, a *AgentRow, out *DeviceState, unavailable string) error {
	out.InventoryState = unavailable
	if unavailable != "" {
		return nil
	}
	out.InventoryState = "awaiting_sync"
	raw, observed, err := s.statePayload(ctx, c, a, SyncInventory)
	if err != nil {
		return err
	}
	if observed == 0 {
		st, err := s.SyncStateOf(ctx, c.ID, SyncInventory)
		if err == nil && st.Error == errStateIndexMissing.Error() {
			out.InventoryState = "index_missing"
		}
		return err
	}
	if err := json.Unmarshal([]byte(raw), &out.Inventory); err != nil {
		return err
	}
	out.InventoryAt, out.InventoryState = httpx.MilliTime(observed), "available"
	return nil
}

// candidateMACMatches checks unique addresses only for unlinked agents
// that already have name or label candidates.
func (s *Service) candidateMACMatches(ctx context.Context, agents []*AgentRow, candidates func(*AgentRow) []candidate) map[suggestionKey]bool {
	owners := make(map[string]string)
	for _, a := range agents {
		for _, raw := range a.InventoryMACs {
			mac := scoringMAC(raw)
			if mac == "" {
				continue
			}
			if previous, ok := owners[mac]; !ok {
				owners[mac] = a.AgentID
			} else if previous != a.AgentID {
				owners[mac] = ""
			}
		}
	}
	wanted := make(map[string]string)
	deviceIDs := make(map[string]bool)
	for _, a := range agents {
		if a.DeviceID != "" || len(a.InventoryMACs) == 0 {
			continue
		}
		possible := candidates(a)
		if len(possible) == 0 {
			continue
		}
		found := false
		for _, raw := range a.InventoryMACs {
			if mac := scoringMAC(raw); mac != "" && owners[mac] == a.AgentID {
				wanted[strings.ReplaceAll(mac, ":", "")] = a.AgentID
				found = true
			}
		}
		if found {
			for _, candidate := range possible {
				deviceIDs[candidate.deviceID] = true
			}
		}
	}
	matches := make(map[suggestionKey]bool)
	for mac, deviceID := range s.uniqueDeviceMACs(ctx, wanted, deviceIDs) {
		matches[suggestionKey{wanted[mac], deviceID}] = true
	}
	return matches
}

// uniqueDeviceMACs looks up candidate inventories first. It checks addresses
// found there for collisions across live device inventory, projecting only
// matching MACs and device IDs.
func (s *Service) uniqueDeviceMACs(ctx context.Context, wanted map[string]string, devices map[string]bool) map[string]string {
	if len(wanted) == 0 {
		return nil
	}
	keys := make([]string, 0, len(wanted))
	for key := range wanted {
		keys = append(keys, key)
	}
	ids := make([]string, 0, len(devices))
	for id := range devices {
		ids = append(ids, id)
	}
	addresses, _ := json.Marshal(keys)
	candidateIDs, _ := json.Marshal(ids)
	db := s.o.DB
	// SQLite can still contain legacy JSON text and malformed records.
	// PostgreSQL's native JSONB inventory always has valid JSON.
	sources := db.Pick(
		`json_each(CASE
			WHEN NOT json_valid(i.hardware) THEN '{}'
			WHEN json_type(i.hardware) = 'text' AND json_valid(json_extract(i.hardware, '$'))
				THEN json_extract(i.hardware, '$')
			ELSE i.hardware END, '$.network_interfaces') AS nic`,
		`jsonb_array_elements(CASE WHEN jsonb_typeof(i.hardware->'network_interfaces') = 'array'
			THEN i.hardware->'network_interfaces' ELSE '[]'::jsonb END) AS nic(value)`)
	address := db.Pick(`CASE WHEN nic.type = 'object' THEN json_extract(nic.value, '$.mac') END`, `nic.value->>'mac'`)
	array := db.Pick(`json_each(?)`, `jsonb_array_elements_text(CAST(? AS jsonb))`)
	raw := "CAST(" + address + " AS TEXT)"
	mac := "trim(" + raw + ")"
	canonical := "lower(replace(replace(replace(" + mac + ", ':', ''), '-', ''), '.', ''))"
	// The wanted value checks the hex digits. Check separator placement
	// here so this comparison accepts the same six-byte forms as net.ParseMAC.
	shape := db.Pick(
		"("+mac+" GLOB '??:??:??:??:??:??' OR "+mac+" GLOB '??-??-??-??-??-??' OR "+mac+" GLOB '????.????.????')",
		mac+" ~ '^(.{2}(:.{2}){5}|.{2}(-.{2}){5}|.{4}([.].{4}){2})$'")
	shape = "length(" + raw + ") <= 24 AND " + shape
	rows, err := db.Query(ctx, `WITH candidate_macs AS MATERIALIZED (
		SELECT DISTINCT wanted.value FROM device_inventory i
		JOIN `+array+` AS candidate ON candidate.value = i.device_id
		CROSS JOIN `+sources+` JOIN `+array+` AS wanted ON wanted.value = `+canonical+`
		WHERE `+shape+`
	)
	SELECT wanted.value, MIN(i.device_id)
	FROM device_inventory i JOIN peers p ON p.id = i.device_id
	CROSS JOIN `+sources+` JOIN candidate_macs wanted ON wanted.value = `+canonical+`
	WHERE `+peersAlive(db)+` AND `+shape+` GROUP BY wanted.value HAVING COUNT(DISTINCT i.device_id) = 1`, string(candidateIDs), string(addresses))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var mac, id string
		if err := rows.Scan(&mac, &id); err != nil {
			return nil
		}
		if devices[id] {
			out[mac] = id
		}
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}
