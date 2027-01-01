package wazuh

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Device fields a connection keeps (B6). On request a connection makes
// three device fields and writes them after every agent sync, as the
// server: Wazuh agent (a choice: Active, Disconnected, Pending, Never
// connected, No agent), Wazuh agent version (text) and Wazuh agent
// outdated (yes for an agent older than its manager). They belong to the
// connection's scope: fields of the server for a connection of the
// server, of the organization for one of an organization. Each carries
// the mark kept_by "wazuh:<connection id>": while the connection keeps
// them, people can't change, delete or write them (devicefields refuses
// with kept), and the fields list tells them apart. With them the
// device groups by field, list columns, alert rules and webhook payloads
// work on Wazuh's agent state without code of their own.
//
// What happens to them:
//
//	sync_agents switched off, or the connection switched off
//	                           the values are cleared; the fields stay
//	                           kept and are written again once it is on
//	an agent unlinked          the device's values follow at once
//	                           (No agent, no version)
//	fields released, the connection deleted, or its organization found
//	missing                    in one transaction the values are cleared
//	                           and the mark taken off: the definitions stay
//	                           until an admin deletes them, which is
//	                           allowed from then on
//
// Asking a connection to keep its fields again adopts a released
// definition of the same key when its type and values fit, so groups and
// reports built on it keep working.

// Keys of the kept fields.
const (
	FieldAgent         = "wazuh_agent"
	FieldAgentVersion  = "wazuh_agent_version"
	FieldAgentOutdated = "wazuh_agent_outdated"
)

// Choices of the Wazuh agent field, by agent state; NoAgent for a device
// no agent is linked to.
var agentChoices = []struct{ state, label string }{
	{"active", "Active"},
	{"disconnected", "Disconnected"},
	{"pending", "Pending"},
	{"never_connected", "Never connected"},
	{"", "No agent"},
}

// KeptFields are the keys of the fields a connection keeps.
var KeptFields = []string{FieldAgent, FieldAgentVersion, FieldAgentOutdated, FieldCriticalVulnerabilities, FieldHighVulnerabilities, FieldSCAScore, FieldSerialNumber}

const keeperPrefix = "wazuh:"

// keeperOf is the kept_by mark of a connection's fields.
func keeperOf(connID string) string { return keeperPrefix + connID }

// ErrFieldsTaken is a field key of the scope that another field has.
var ErrFieldsTaken = errors.New("wazuh: a device field of that key exists")

// ErrNoFields is a service without device fields.
var ErrNoFields = errors.New("wazuh: device fields are not available")

// Keeps reports whether a kept_by mark is a connection's that still keeps
// its fields: the connection exists and its organization does. The
// device fields ask it before refusing a change, with the transaction of
// the change. When it can't be read the fields stay kept.
func (s *Service) Keeps(ctx context.Context, q store.Querier, keptBy string) bool {
	id, ok := strings.CutPrefix(keptBy, keeperPrefix)
	if !ok {
		return false
	}
	c, err := loadConnection(ctx, q, id)
	if err == nil {
		err = orgGone(ctx, q, c)
	}
	return !errors.Is(err, ErrNotFound) && !errors.Is(err, errOrgGone)
}

// FieldsView is what a connection keeps in device fields.
type FieldsView struct {
	ConnectionID string `json:"connection_id"`
	// Kept is true while the connection keeps its fields.
	Kept   bool                  `json:"kept"`
	Fields []*devicefields.Field `json:"fields"`
	// DeviceViewKeys are selected security and inventory fields that
	// everyone who can see the device may read.
	DeviceViewKeys []string `json:"visible_to_device_view,omitempty"`
}

// ActivePresetFields finds visible fields maintained by an active connection.
func (s *Service) ActivePresetFields(ctx context.Context, visible []*devicefields.Field, agentPresets bool) ([]*devicefields.Field, error) {
	var candidates []*devicefields.Field
	for _, f := range visible {
		if (f.Key == FieldCriticalVulnerabilities || (agentPresets && (f.Key == FieldAgent || f.Key == FieldAgentOutdated))) && strings.HasPrefix(f.KeptBy, keeperPrefix) {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	rows, err := s.o.DB.Query(ctx, `SELECT c.id, c.sync_vulnerabilities FROM wazuh_connections c
		WHERE c.enabled = 1 AND c.sync_agents = 1 AND (c.scope = 'server' OR EXISTS (
			SELECT 1 FROM organizations o WHERE o.id = c.org_id))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := map[string]bool{}
	for rows.Next() {
		var id string
		var vulnerabilities int
		if err := rows.Scan(&id, &vulnerabilities); err != nil {
			return nil, err
		}
		active[keeperOf(id)] = vulnerabilities != 0
	}
	var fields []*devicefields.Field
	for _, f := range candidates {
		if vulnerabilities, ok := active[f.KeptBy]; ok && (f.Key != FieldCriticalVulnerabilities || vulnerabilities) {
			fields = append(fields, f)
		}
	}
	return fields, rows.Err()
}

func (s *Service) fieldsOf(ctx context.Context, q store.Querier, connID string) ([]*devicefields.Field, error) {
	if s.o.Fields == nil {
		return nil, ErrNoFields
	}
	return devicefields.KeptFieldsIn(ctx, q, keeperOf(connID))
}

// Fields says which device fields a connection keeps.
func (s *Service) Fields(ctx context.Context, connID string) (*FieldsView, error) {
	if _, err := loadConnection(ctx, s.o.DB, connID); err != nil {
		return nil, err
	}
	fields, err := s.fieldsOf(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	return &FieldsView{ConnectionID: connID, Kept: len(fields) > 0, Fields: fields}, nil
}

// keptHelp is the help text of the kept fields; it doesn't name the
// connection, which people who see the field may not know of.
const keptHelp = "Kept by a Wazuh connection: written after each agent sync, not by hand."

// KeepFields makes the connection's device fields, takes up the ones it
// keeps already, or adopts released ones of the same key whose type and
// values fit (devicefields.Service.KeepFieldsIn), and writes their values.
// Anything else of one of their keys is ErrFieldsTaken with the key and the
// reason: kept_taken (another integration keeps it) or kept_misfit
// (people's field, or another type or other values).
func (s *Service) KeepFields(ctx context.Context, connID string) (*FieldsView, error) {
	return s.KeepSelectedFields(ctx, connID, nil)
}

// KeepSelectedFields takes up a set of keys atomically. An omitted
// selection keeps the agent's fields.
func (s *Service) KeepSelectedFields(ctx context.Context, connID string, keys []string) (*FieldsView, error) {
	return s.EditKeptFields(ctx, connID, keys, nil, nil)
}

// EditKeptFields applies a console selection under the connection lock.
func (s *Service) EditKeptFields(ctx context.Context, connID string, keys, release, expected []string) (*FieldsView, error) {
	c, err := s.usableConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if s.o.Fields == nil {
		return nil, ErrNoFields
	}
	if keys == nil && expected == nil {
		keys = []string{FieldAgent, FieldAgentVersion, FieldAgentOutdated}
	}
	if len(keys)+len(release) == 0 || len(keys)+len(release) > len(KeptFields) || (len(release) > 0 && expected == nil) {
		return nil, invalid("keys", "Select one or more Wazuh device fields.")
	}
	for _, key := range slices.Concat(keys, release) {
		if !contains(KeptFields, key) || (contains(keys, key) && contains(release, key)) {
			return nil, invalid("keys", "Select valid Wazuh device fields.")
		}
	}
	org := c.OrgID
	specs := []devicefields.Input{agentFieldInput(org, keptHelp), versionFieldInput(org, keptHelp), outdatedFieldInput(org, keptHelp),
		keptStateInput(org, FieldCriticalVulnerabilities, "Critical vulnerabilities", devicefields.TypeNumber),
		keptStateInput(org, FieldHighVulnerabilities, "High vulnerabilities", devicefields.TypeNumber),
		keptStateInput(org, FieldSCAScore, "SCA score", devicefields.TypeNumber),
		keptStateInput(org, FieldSerialNumber, "Serial number", devicefields.TypeText)}
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := lockConnection(connID)(ctx, tx); err != nil {
			return err
		}
		current, err := loadConnection(ctx, tx, connID)
		if err != nil {
			return err
		}
		if current.Revision != c.Revision {
			return ErrChanged
		}
		if expected != nil {
			kept, err := devicefields.KeptFieldsIn(ctx, tx, keeperOf(connID))
			if err != nil {
				return err
			}
			actual := make([]string, 0, len(kept))
			for _, field := range kept {
				actual = append(actual, field.Key)
			}
			want := slices.Clone(expected)
			slices.Sort(actual)
			slices.Sort(want)
			if !slices.Equal(actual, want) {
				return ErrChanged
			}
		}
		if len(release) > 0 {
			if _, err := s.o.Fields.ReleaseKeptIn(ctx, tx, keeperOf(connID), release); err != nil {
				return err
			}
		}
		if len(keys) == 0 {
			return nil
		}
		var selected []devicefields.Input
		for _, spec := range specs {
			if contains(keys, *spec.Key) {
				selected = append(selected, spec)
			}
		}
		fields, err := s.o.Fields.KeepFieldsIn(ctx, tx, selected, keeperOf(connID))
		if err != nil {
			if r := devicefields.IsRefusal(err); r != nil && (r.Code == "kept_taken" || r.Code == "kept_misfit" || r.Code == "key_taken" || r.Code == "too_many_fields") {
				return &fieldsTakenError{key: r.Key, reason: r.Code}
			}
			return err
		}
		return s.seedKeptState(ctx, tx, c, fields)
	})
	if err != nil {
		return nil, err
	}
	if err := s.writeFields(ctx, c, nil); err != nil && !errors.Is(err, errFieldsChanged) {
		return nil, err
	}
	view, err := s.Fields(ctx, connID)
	if err != nil {
		return nil, err
	}
	for _, key := range KeptFields {
		if fieldStateKind(key) != "" && contains(keys, key) {
			view.DeviceViewKeys = append(view.DeviceViewKeys, key)
		}
	}
	return view, nil
}

type fieldsTakenError struct{ key, reason string }

func (e *fieldsTakenError) Error() string {
	return ErrFieldsTaken.Error() + ": " + e.key + " (" + e.reason + ")"
}
func (e *fieldsTakenError) Unwrap() error { return ErrFieldsTaken }

// TakenReason is the reason of an ErrFieldsTaken, "" for another error.
func TakenReason(err error) string {
	var e *fieldsTakenError
	if errors.As(err, &e) {
		return e.reason
	}
	return ""
}

// TakenKey is the key of an ErrFieldsTaken, "" for another error.
func TakenKey(err error) string {
	var e *fieldsTakenError
	if errors.As(err, &e) {
		return e.key
	}
	return ""
}

func ptrTo[T any](v T) *T { return &v }

func agentFieldInput(org, help string) devicefields.Input {
	choices := make([]devicefields.ChoiceInput, len(agentChoices))
	for i, c := range agentChoices {
		choices[i] = devicefields.ChoiceInput{Label: c.label}
	}
	return devicefields.Input{OrgID: ptrTo(org), Key: ptrTo(FieldAgent), Label: ptrTo("Wazuh agent"), Type: ptrTo(devicefields.TypeChoice),
		Help: ptrTo(help), Choices: &choices}
}

func versionFieldInput(org, help string) devicefields.Input {
	return devicefields.Input{OrgID: ptrTo(org), Key: ptrTo(FieldAgentVersion), Label: ptrTo("Wazuh agent version"),
		Type: ptrTo(devicefields.TypeText), Help: ptrTo(help)}
}

func outdatedFieldInput(org, help string) devicefields.Input {
	return devicefields.Input{OrgID: ptrTo(org), Key: ptrTo(FieldAgentOutdated), Label: ptrTo("Wazuh agent outdated"),
		Type: ptrTo(devicefields.TypeYesNo), Help: ptrTo(help)}
}

// ReleaseFields stops keeping a connection's fields: their values are
// cleared and the mark taken off, the definitions stay. It answers how
// many fields were released.
func (s *Service) ReleaseFields(ctx context.Context, connID string) (int, error) {
	if s.o.Fields == nil {
		return 0, ErrNoFields
	}
	return s.o.Fields.Release(ctx, keeperOf(connID), lockConnection(connID))
}

// lockConnection is the guard of a release: it locks the connection's
// row first, the head of the lock order of kept fields (connection,
// definitions, values), which a keeper's write takes too (stillKeeper).
func lockConnection(connID string) func(ctx context.Context, tx *store.Tx) error {
	return func(ctx context.Context, tx *store.Tx) error {
		res, err := tx.Exec(ctx, `UPDATE wazuh_connections SET revision = revision WHERE id = ?`, connID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	}
}

// errFieldsChanged is a keeper's write that found a link or a device of
// the connection changed since it computed the values: it writes
// nothing, and the next sync writes them from what is there then.
var errFieldsChanged = errors.New("wazuh: the kept device fields were not written: a link or a device changed meanwhile; the next sync writes them")

// linkSeen is a link as writeFields read it.
type linkSeen struct {
	deviceID, rowKey string
	rev              int64
}

// writeFields writes the kept fields of every device the connection
// sees: its linked agent's state, version and whether it is older than the
// manager, or No agent, as the keeper
// (devicefields.WriteKept). The write holds only while the connection is
// still the keeper with the agent sync on: a release, a switch-off or an
// orphaned organization that commits first wins, and the write changes
// nothing. A link counts only while it fits the device's organization.
// Under the connection's lock the write checks that the links (each by
// its row and revision) and, for a connection of an organization, its
// devices are still the ones it computed from; errFieldsChanged when
// not. A sync's write (run) also needs the sync's generation and claim.
func (s *Service) writeFields(ctx context.Context, c *Connection, run *syncRun) error {
	if s.o.Fields == nil {
		return nil
	}
	fields, err := s.fieldsOf(ctx, s.o.DB, c.ID)
	if err != nil || len(fields) == 0 {
		return err
	}
	agentFields := fields[:0]
	for _, f := range fields {
		if fieldStateKind(f.Key) == "" {
			agentFields = append(agentFields, f)
		}
	}
	fields = agentFields
	if !c.Enabled || !c.Sync.Agents || len(fields) == 0 {
		return nil
	}
	devices, err := s.visibleDevices(ctx, c)
	if err != nil {
		return err
	}
	linked, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0 AND device_id <> ''`, c.ID)
	if err != nil {
		return err
	}
	seen := map[string]linkSeen{}
	for _, a := range linked {
		seen[a.AgentID] = linkSeen{a.DeviceID, a.RowKey, a.Rev}
	}
	byDevice := map[string]*AgentRow{}
	for _, a := range linked {
		if linkFits(c, devices, a) {
			byDevice[a.DeviceID] = a
		}
	}
	managerNum := s.managerVersion(ctx, c)
	var sets []devicefields.Set
	for _, f := range fields {
		for id := range devices {
			a := byDevice[id]
			var v any
			switch f.Key {
			case FieldAgent:
				state := ""
				if a != nil {
					state = a.Status
					if state == "" {
						state = "unknown"
					}
				}
				for _, ch := range agentChoices {
					if ch.state == state {
						v = ch.label
					}
				}
			case FieldAgentVersion:
				if a != nil {
					v = a.Version
				}
			case FieldAgentOutdated:
				if a != nil && a.VersionNum > 0 && managerNum > 0 {
					v = a.VersionNum < managerNum
				}
			default:
				continue
			}
			parsed, err := f.Parse(v)
			if err != nil {
				continue
			}
			sets = append(sets, devicefields.Set{Field: f, DeviceID: id, Value: parsed})
		}
	}
	// Devices the connection no longer sees lose the values
	stale, err := s.o.Fields.DevicesWithValues(ctx, fields)
	if err != nil {
		return err
	}
	for _, d := range stale {
		if _, ok := devices[d.DeviceID]; !ok {
			sets = append(sets, devicefields.Set{Field: d.Field, DeviceID: d.DeviceID, Value: devicefields.Parsed{Empty: true}})
		}
	}
	if s.beforeFieldsWrite != nil {
		s.beforeFieldsWrite()
	}
	_, err = s.o.Fields.WriteKept(ctx, keeperOf(c.ID), func(ctx context.Context, tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		if err := stillKeeper(ctx, tx, c.ID); err != nil {
			return err
		}
		return s.sameLinks(ctx, tx, c, seen, devices)
	}, sets)
	if errors.Is(err, devicefields.ErrNotKeeper) {
		return nil
	}
	return err
}

// sameLinks checks in tx, under shared locks of the rows on PostgreSQL,
// that the connection's links are the ones seen, each on the row and at
// the revision read (a device that changed organization or was deleted
// ended its link and moved the revision), and for a connection of an
// organization that its devices are the ones read (a device moving out
// waits for this write and then clears its values).
func (s *Service) sameLinks(ctx context.Context, tx *store.Tx, c *Connection, seen map[string]linkSeen, devices map[string]device) error {
	share := s.o.DB.Pick("", " FOR SHARE")
	rows, err := tx.Query(ctx, `SELECT agent_id, device_id, row_key, rev FROM wazuh_agents
		WHERE connection_id = ? AND gone_ms = 0 AND device_id <> ''`+share, c.ID)
	if err != nil {
		return err
	}
	now := map[string]linkSeen{}
	for rows.Next() {
		var id string
		var l linkSeen
		if err := rows.Scan(&id, &l.deviceID, &l.rowKey, &l.rev); err != nil {
			rows.Close()
			return err
		}
		now[id] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(now) != len(seen) {
		return errFieldsChanged
	}
	for id, l := range seen {
		if now[id] != l {
			return errFieldsChanged
		}
	}
	if c.Scope != ScopeOrganization {
		return nil
	}
	rows, err = tx.Query(ctx, `SELECT device_id FROM org_devices WHERE org_id = ?`+share, c.OrgID)
	if err != nil {
		return err
	}
	in := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		in[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id := range devices {
		if !in[id] {
			return errFieldsChanged
		}
	}
	return nil
}

// stillKeeper locks the connection's row in tx and checks that it keeps
// its fields: switched on, the agent sync on, its organization there.
// A switch-off writes the same row, so the two never interleave.
func stillKeeper(ctx context.Context, tx *store.Tx, connID string) error {
	res, err := tx.Exec(ctx, `UPDATE wazuh_connections SET revision = revision WHERE id = ? AND enabled = 1 AND sync_agents = 1
		AND (scope = 'server' OR EXISTS (SELECT 1 FROM organizations o WHERE o.id = wazuh_connections.org_id))`, connID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return devicefields.ErrNotKeeper
	}
	return nil
}

// clearFields removes the values of the connection's kept fields with q,
// the transaction of a switch-off; the fields stay kept.
func (s *Service) clearFields(ctx context.Context, q store.Querier, connID string) error {
	if s.o.Fields == nil {
		return nil
	}
	fields, err := s.fieldsOf(ctx, q, connID)
	if err != nil {
		return err
	}
	return devicefields.ClearValuesIn(ctx, q, fields)
}
