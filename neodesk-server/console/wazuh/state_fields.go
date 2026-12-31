package wazuh

import (
	"context"
	"encoding/json"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const (
	FieldCriticalVulnerabilities = "wazuh_critical_vulnerabilities"
	FieldHighVulnerabilities     = "wazuh_high_vulnerabilities"
	FieldSCAScore                = "wazuh_sca_score"
	FieldSerialNumber            = "wazuh_serial_number"
)

// StateFieldKeys are the kept fields that hold security and inventory
// data. Once a connection keeps one, everyone who can see the device can
// read it, like any other device field.
func StateFieldKeys() []string {
	return []string{FieldCriticalVulnerabilities, FieldHighVulnerabilities, FieldSCAScore, FieldSerialNumber}
}

func fieldStateKind(key string) string {
	switch key {
	case FieldCriticalVulnerabilities, FieldHighVulnerabilities:
		return SyncVulnerabilities
	case FieldSCAScore:
		return SyncSCA
	case FieldSerialNumber:
		return SyncInventory
	}
	return ""
}

func keptStateInput(org, key, label, typ string) devicefields.Input {
	return devicefields.Input{OrgID: new(org), Key: new(key), Label: new(label), Type: new(typ),
		Help: new("Kept by a Wazuh connection from the device's last security or inventory sync.")}
}

func parseKeptState(f *devicefields.Field, value any) (devicefields.Parsed, error) {
	var v any
	switch x := value.(type) {
	case VulnerabilityState:
		if f.Key == FieldCriticalVulnerabilities {
			v = x.Critical
		} else {
			v = x.High
		}
	case SCAState:
		if x.Score != nil {
			v = *x.Score
		}
	case InventoryState:
		v = x.Serial
	}
	return f.Parse(v)
}

func (s *Service) seedKeptState(ctx context.Context, tx *store.Tx, c *Connection, fields []*devicefields.Field) error {
	var sets []devicefields.Set
	for _, f := range fields {
		kind := fieldStateKind(f.Key)
		if kind == "" || !stateEnabled(c, kind) {
			continue
		}
		rows, err := tx.Query(ctx, `SELECT p.id, s.payload FROM wazuh_device_state s
			JOIN wazuh_agents a ON a.connection_id = s.connection_id AND a.agent_id = s.agent_id
			JOIN wazuh_connections c ON c.id = s.connection_id JOIN peers p ON p.id = s.device_id
			WHERE `+stateLinks+` AND s.connection_id = ? AND s.kind = ? AND s.observed_ms > 0
				AND a.gone_ms = 0 AND `+peersAlive(s.o.DB)+stateScope()+s.o.DB.Pick("", " FOR SHARE OF a"), c.ID, kind)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return err
			}
			value, err := decodeStateValue(kind, raw)
			if err != nil {
				rows.Close()
				return err
			}
			parsed, err := parseKeptState(f, value)
			if err != nil {
				rows.Close()
				return err
			}
			sets = append(sets, devicefields.Set{Field: f, DeviceID: id, Value: parsed})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	_, err := s.o.Fields.WriteKeptIn(ctx, tx, keeperOf(c.ID), sets)
	return err
}

func decodeStateValue(kind, raw string) (any, error) {
	switch kind {
	case SyncVulnerabilities:
		var v VulnerabilityState
		err := json.Unmarshal([]byte(raw), &v)
		return v, err
	case SyncSCA:
		var v SCAState
		err := json.Unmarshal([]byte(raw), &v)
		return v, err
	case SyncInventory:
		var v InventoryState
		err := json.Unmarshal([]byte(raw), &v)
		return v, err
	}
	return nil, nil
}

func (s *Service) clearStateFields(ctx context.Context, tx *store.Tx, connID string, kinds []string) error {
	if s.o.Fields == nil {
		return nil
	}
	fields, err := devicefields.KeptFieldsIn(ctx, tx, keeperOf(connID))
	if err != nil {
		return err
	}
	var clear []*devicefields.Field
	for _, f := range fields {
		if contains(kinds, fieldStateKind(f.Key)) {
			clear = append(clear, f)
		}
	}
	return devicefields.ClearValuesIn(ctx, tx, clear)
}

func (s *Service) deleteAgentState(ctx context.Context, tx *store.Tx, connID, agentID, keepDevice string) error {
	if s.o.Fields != nil {
		_, err := tx.Exec(ctx, `DELETE FROM device_field_values WHERE field_id IN (
			SELECT id FROM device_field_defs WHERE kept_by = ? AND field_key IN (?, ?, ?, ?))
			AND device_id IN (SELECT device_id FROM wazuh_device_state WHERE connection_id = ? AND agent_id = ? AND device_id <> ?)`,
			keeperOf(connID), FieldCriticalVulnerabilities, FieldHighVulnerabilities, FieldSCAScore, FieldSerialNumber, connID, agentID, keepDevice)
		if err != nil {
			return err
		}
	}
	res, err := tx.Exec(ctx, `DELETE FROM wazuh_device_state WHERE connection_id = ? AND agent_id = ? AND device_id <> ?`, connID, agentID, keepDevice)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return resetSCASchedule(ctx, tx, connID, agentID)
	}
	return nil
}

func (s *Service) writeDeviceLink(ctx context.Context, tx *store.Tx, a *AgentRow) error {
	if err := writeLink(ctx, tx, a); err != nil {
		return err
	}
	return s.deleteAgentState(ctx, tx, a.ConnectionID, a.AgentID, a.DeviceID)
}
