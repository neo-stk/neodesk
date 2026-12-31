package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// fieldFleet is a fleet whose service keeps device fields, with the
// keeper wired as the server wires it.
func fieldFleet(t *testing.T, db *store.DB) (*fleet, *devicefields.Service) {
	fl := newFleet(t, db)
	df := devicefields.New(db)
	df.SetKeeper(fl.s.Keeps)
	fl.s.o.Fields = df
	return fl, df
}

// A connection keeps two device fields on request and writes them after
// each sync; people can't change, delete or write them while it keeps
// them, and a field group by "Wazuh agent = Disconnected" finds the
// devices without code of its own.
func TestKeptFieldsAreWrittenByTheSyncAndRefusedToPeople(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		storetest.OneConnection(t, db)
		fl, df := fieldFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "acme")
		fl.device("100000003", "pc-03", "", "")
		c, f := fl.connection(ScopeServer, "", active("001", "pc-01", ""),
			Agent{ID: "002", Name: "pc-02", Status: "disconnected", Version: "Wazuh v4.10.5"})
		fl.sync(c)
		fl.register(c, "001", "100000001")
		fl.next()
		fl.sync(c)
		ctx := t.Context()
		if _, err := fl.s.Link(ctx, c.ID, "002", "100000002", "admin"); err != nil {
			t.Fatal(err)
		}
		view, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !view.Kept || len(view.Fields) != 3 || view.Fields[0].Key != FieldAgent || view.Fields[1].Key != FieldAgentVersion ||
			view.Fields[2].Key != FieldAgentOutdated ||
			view.Fields[0].KeptBy != keeperOf(c.ID) || view.Fields[0].OrgID != "" || view.Fields[0].Help != keptHelp ||
			strings.Contains(view.Fields[0].Help, c.Name) {
			t.Fatalf("kept fields: %+v", view)
		}
		want := "100000001 wazuh_agent=Active,100000001 wazuh_agent_outdated=false,100000001 wazuh_agent_version=4.14.11," +
			"100000002 wazuh_agent=Disconnected,100000002 wazuh_agent_outdated=true,100000002 wazuh_agent_version=4.10.5,100000003 wazuh_agent=No agent"
		if got := strings.Join(keptValuesText(t, df, c.ID), ","); got != want {
			t.Errorf("values:\n got  %s\n want %s", got, want)
		}
		// Asking again takes them up, nothing doubles
		if again, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil); err != nil || len(again.Fields) != 3 {
			t.Errorf("keep again: %+v %v", again, err)
		}
		agent := view.Fields[0]
		// People are refused; the server writes
		if _, err := df.Update(ctx, agent.ID, devicefields.Input{Label: new("Mine now")}); !isKept(err) {
			t.Errorf("update by a person: %v", err)
		}
		if _, _, err := df.Delete(ctx, agent.ID); !isKept(err) {
			t.Errorf("delete by a person: %v", err)
		}
		parsed, _ := agent.Parse("Pending")
		if _, err := df.Write(ctx, []devicefields.Set{{Field: agent, DeviceID: "100000003", Value: parsed}}, 5); !isKept(err) {
			t.Errorf("write by a person: %v", err)
		}
		// A field group by the state, through the existing filter
		members, err := df.GroupMembers(ctx, "wazuh_agent:eq:Disconnected", []string{"100000001", "100000002", "100000003"})
		if err != nil || strings.Join(members, ",") != "100000002" {
			t.Errorf("field group Wazuh agent = Disconnected: %v %v", members, err)
		}
		// The agent's state changes in Wazuh: the next sync writes it
		f.set(active("001", "pc-01", ""), active("002", "pc-02", ""))
		fl.now = fl.now.Add(AgentSyncEvery)
		fl.sync(c)
		if members, _ := df.GroupMembers(ctx, "wazuh_agent:eq:Disconnected", []string{"100000001", "100000002", "100000003"}); len(members) != 0 {
			t.Errorf("after reconnecting: %v", members)
		}
	})
}

func keptValuesText(t *testing.T, df *devicefields.Service, connID string) []string {
	t.Helper()
	fields, err := df.KeptFields(t.Context(), keeperOf(connID))
	if err != nil {
		t.Fatal(err)
	}
	vals, _, err := df.Values(t.Context(), devicefields.System, []string{"100000001", "100000002", "100000003", "100000004"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for dev, byKey := range vals {
		for _, f := range fields {
			if v, ok := byKey[f.Key]; ok && v != nil {
				text, _ := v.(string)
				if yes, ok := v.(bool); ok {
					text = strconv.FormatBool(yes)
				}
				out = append(out, dev+" "+f.Key+"="+text)
			}
		}
	}
	sort.Strings(out)
	return out
}

func isKept(err error) bool {
	r := devicefields.IsRefusal(err)
	return r != nil && r.Code == "kept"
}

// What happens to the fields: the switch off clears the values and keeps
// the fields; an unlink writes No agent at once; releasing clears the
// values and takes the mark off, after which people may delete the field;
// deleting the connection releases them; an orphaned connection no longer
// keeps them; another connection can't take the keys.
func TestKeptFieldsWhenTheSwitchTheLinkOrTheConnectionGoes(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		storetest.OneConnection(t, db)
		fl, df := fieldFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		c, _ := fl.connection(ScopeServer, "", active("001", "pc-01", ""))
		fl.sync(c)
		ctx := t.Context()
		fl.register(c, "001", "100000001")
		fl.next()
		fl.sync(c)
		if _, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		// Another connection of the server can't take the same keys
		other, _ := fl.connection(ScopeServer, "")
		if _, err := fl.s.EditKeptFields(ctx, other.ID, nil, nil, nil); !errors.Is(err, ErrFieldsTaken) || TakenKey(err) != FieldAgent {
			t.Errorf("second connection: %v", err)
		}
		// Switch off: values gone, fields still kept
		if _, _, err := fl.s.Update(ctx, c.ID, Input{Sync: syncAgents(false)}); err != nil {
			t.Fatal(err)
		}
		if got := keptValuesText(t, df, c.ID); len(got) != 0 {
			t.Errorf("values with the sync off: %v", got)
		}
		if v, _ := fl.s.Fields(ctx, c.ID); !v.Kept {
			t.Error("fields not kept with the sync off")
		}
		// On again: the next sync writes them
		if _, _, err := fl.s.Update(ctx, c.ID, Input{Sync: syncAgents(true)}); err != nil {
			t.Fatal(err)
		}
		fl.now = fl.now.Add(AgentSyncEvery)
		fl.sync(c)
		if got := strings.Join(keptValuesText(t, df, c.ID), ","); got != "100000001 wazuh_agent=Active,100000001 wazuh_agent_outdated=false,100000001 wazuh_agent_version=4.14.11" {
			t.Errorf("values after switching on: %s", got)
		}
		// Unlink: No agent at once
		if _, _, err := fl.s.Unlink(ctx, c.ID, "001", "admin"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(keptValuesText(t, df, c.ID), ","); got != "100000001 wazuh_agent=No agent" {
			t.Errorf("values after unlink: %s", got)
		}
		// Release: values gone, mark off, a person may delete
		fields, _ := df.KeptFields(ctx, keeperOf(c.ID))
		if n, err := fl.s.ReleaseFields(ctx, c.ID); err != nil || n != 3 {
			t.Fatalf("release: %d %v", n, err)
		}
		if v, _ := fl.s.Fields(ctx, c.ID); v.Kept {
			t.Error("still kept after release")
		}
		for _, field := range fields {
			after, err := df.Field(ctx, field.ID)
			if err != nil || after.KeptBy != "" {
				t.Errorf("released field: %+v %v", after, err)
			}
			if n, _ := df.CountValues(ctx, field.ID); n != 0 {
				t.Errorf("released field %s keeps %d values", field.Key, n)
			}
		}
		if _, _, err := df.Delete(ctx, fields[1].ID); err != nil {
			t.Errorf("a person deletes a released field: %v", err)
		}
		if _, _, err := df.Delete(ctx, fields[0].ID); err != nil {
			t.Fatal(err)
		}

		// Deleting the connection releases its fields
		if _, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		kept, _ := df.KeptFields(ctx, keeperOf(c.ID))
		if _, _, err := fl.s.Delete(ctx, c.ID, AdminLogin{}); err != nil {
			t.Fatal(err)
		}
		for _, field := range kept {
			after, err := df.Field(ctx, field.ID)
			if err != nil || after.KeptBy != "" {
				t.Errorf("field after the connection was deleted: %+v %v", after, err)
			}
			if _, _, err := df.Delete(ctx, field.ID); err != nil {
				t.Errorf("deleting it: %v", err)
			}
		}

		// A connection of an organization keeps the organization's fields;
		// once the organization is gone they are no longer kept
		acme, _ := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""))
		fl.sync(acme)
		if _, err := fl.s.Link(ctx, acme.ID, "001", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		view, err := fl.s.EditKeptFields(ctx, acme.ID, nil, nil, nil)
		if err != nil || len(view.Fields) != 3 || view.Fields[0].OrgID != "acme" {
			t.Fatalf("organization's fields: %+v %v", view, err)
		}
		if got := keptValuesText(t, df, acme.ID); len(got) == 0 {
			t.Fatal("no values before the organization went")
		}
		// An organizations table that can't be read for a moment releases
		// nothing and lets nobody change the fields
		fl.exec(`ALTER TABLE organizations RENAME TO organizations_away`)
		fl.s.PruneOrganizations(ctx)
		keeps := fl.s.Keeps(ctx, db, keeperOf(acme.ID))
		fl.exec(`ALTER TABLE organizations_away RENAME TO organizations`)
		if got := keptValuesText(t, df, acme.ID); len(got) == 0 || !keeps {
			t.Fatalf("after a failed read of the organization: values %v, kept %v", got, keeps)
		}
		fl.exec(`DELETE FROM org_devices WHERE org_id = 'acme'`)
		fl.exec(`DELETE FROM organizations WHERE id = 'acme'`)
		if !fl.s.Keeps(context.Background(), db, keeperOf(other.ID)) || fl.s.Keeps(ctx, db, keeperOf(acme.ID)) {
			t.Error("an orphaned connection still keeps its fields")
		}
		// The minute's look at organizations releases them at once: values
		// cleared and the mark off together, not a day later over people's
		// edits
		fl.s.PruneOrganizations(ctx)
		for _, field := range view.Fields {
			after, _ := df.Field(ctx, field.ID)
			if after.KeptBy != "" {
				t.Errorf("an orphaned connection's field is still marked: %+v", after)
			}
			if n, _ := df.CountValues(ctx, field.ID); n != 0 {
				t.Errorf("an orphaned connection's field keeps %d values", n)
			}
		}
		if _, err := df.Update(ctx, view.Fields[1].ID, devicefields.Input{Label: new("Version")}); err != nil {
			t.Errorf("an orphaned connection's field can't be changed: %v", err)
		}
	})
}

func syncAgents(on bool) *struct {
	Agents          *bool `json:"agents"`
	Alerts          *bool `json:"alerts"`
	Vulnerabilities *bool `json:"vulnerabilities"`
	SCA             *bool `json:"sca"`
	Inventory       *bool `json:"inventory"`
} {
	return &struct {
		Agents          *bool `json:"agents"`
		Alerts          *bool `json:"alerts"`
		Vulnerabilities *bool `json:"vulnerabilities"`
		SCA             *bool `json:"sca"`
		Inventory       *bool `json:"inventory"`
	}{Agents: &on}
}

// A keeper's write holds only while it is the keeper with the sync on:
// a release or a switch-off that lands while a sync works wins. Nobody
// but the keeper writes a kept field, not even the server for a preset.
func TestKeptFieldsOnlyTheKeeperWritesAndALateSyncLoses(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, df := fieldFleet(t, db)
		fl.device("100000001", "pc-01", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "pc-01", ""))
		fl.sync(c)
		ctx := t.Context()
		if _, err := fl.s.Link(ctx, c.ID, "001", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		view, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		agent := view.Fields[0]
		parsed, _ := agent.Parse("Pending")
		if _, err := df.Write(ctx, []devicefields.Set{{Field: agent, DeviceID: "100000001", Value: parsed}}, 0); !isKept(err) {
			t.Errorf("the server wrote a kept field outside the keeper: %v", err)
		}
		// The sync switched off while a sync works: the sync writes nothing
		fl.exec(`DELETE FROM device_field_values`)
		fl.s.beforeFieldsWrite = func() {
			if _, _, err := fl.s.Update(ctx, c.ID, Input{Sync: syncAgents(false)}); err != nil {
				t.Errorf("switch off: %v", err)
			}
		}
		fl.next()
		fl.sync(c)
		fl.s.beforeFieldsWrite = nil
		if got := keptValuesText(t, df, c.ID); len(got) != 0 {
			t.Errorf("a sync wrote after the switch-off: %v", got)
		}
		if _, _, err := fl.s.Update(ctx, c.ID, Input{Sync: syncAgents(true)}); err != nil {
			t.Fatal(err)
		}
		// Released while a sync works: the values stay cleared, the
		// field is people's
		fl.s.beforeFieldsWrite = func() {
			if _, err := fl.s.ReleaseFields(ctx, c.ID); err != nil {
				t.Errorf("release: %v", err)
			}
		}
		fl.next()
		fl.sync(c)
		fl.s.beforeFieldsWrite = nil
		if n, _ := df.CountValues(ctx, agent.ID); n != 0 {
			t.Errorf("a sync wrote %d values after the release", n)
		}
		if after, _ := df.Field(ctx, agent.ID); after.KeptBy != "" {
			t.Errorf("the release lost: %+v", after)
		}
	})
}

// Taking up kept fields again adopts the released definition of the same
// key when its type and values fit, so a group built on it keeps working;
// a people's field of another type is refused with the reason.
func TestKeepFieldsAdoptsAFittingReleasedDefinition(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, df := fieldFleet(t, db)
		fl.device("100000001", "pc-01", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "pc-01", ""))
		fl.sync(c)
		ctx := t.Context()
		first, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.ReleaseFields(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		again, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.Fields[0].ID != first.Fields[0].ID || again.Fields[1].ID != first.Fields[1].ID || again.Fields[0].KeptBy != keeperOf(c.ID) {
			t.Errorf("not adopted: %+v then %+v", first.Fields, again.Fields)
		}
		// A people's field of another type under the key is refused
		if _, err := fl.s.ReleaseFields(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := df.Delete(ctx, first.Fields[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := df.Create(ctx, devicefields.Input{Key: new(FieldAgent), Label: new("Agent"), Type: new(devicefields.TypeText)}); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil); !errors.Is(err, ErrFieldsTaken) || TakenKey(err) != FieldAgent || TakenReason(err) != "kept_misfit" {
			t.Errorf("a misfit was taken up: %v", err)
		}
	})
}

// Kept values follow the link and the organization: a keeper's write
// computed before a person unlinked the agent, or before a device left
// the connection's organization, writes nothing; the next sync writes
// what is there then.
func TestKeptValuesFollowTheLinkAndTheOrganization(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, df := fieldFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "acme")
		c, f := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""))
		fl.sync(c)
		if _, err := fl.s.Link(ctx, c.ID, "001", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.EditKeptFields(ctx, c.ID, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		// A person unlinks the agent while the sync computes its values
		newer := active("001", "pc-01", "")
		newer.Version = "Wazuh v4.14.12"
		f.set(newer)
		fl.s.beforeFieldsWrite = func() {
			if _, _, err := fl.s.Unlink(ctx, c.ID, "001", "admin"); err != nil {
				t.Errorf("unlink: %v", err)
			}
		}
		fl.next()
		res := fl.sync(c)
		fl.s.beforeFieldsWrite = nil
		want := "100000001 wazuh_agent=No agent,100000002 wazuh_agent=No agent"
		if got := strings.Join(keptValuesText(t, df, c.ID), ","); got != want {
			t.Errorf("after the unlink:\n got  %s\n want %s", got, want)
		}
		if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "kept device fields were not written") {
			t.Errorf("notes: %q", res.Notes)
		}
		// Device 2 moves to globex while the sync computes: what the move
		// does in its transaction (db package), values cleared
		fl.s.beforeFieldsWrite = func() {
			fl.exec(`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '100000002'`)
			fl.exec(`DELETE FROM device_field_values WHERE device_id = '100000002'`)
		}
		fl.next()
		fl.sync(c)
		fl.s.beforeFieldsWrite = nil
		if got := strings.Join(keptValuesText(t, df, c.ID), ","); got != "100000001 wazuh_agent=No agent" {
			t.Errorf("after the move: %s", got)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM device_field_values WHERE device_id = '100000002'`); n != 0 {
			t.Errorf("the moved device has %d values of acme's connection", n)
		}
	})
}

// The devices list offers the critical vulnerabilities preset only while
// an active connection keeps that field and reads vulnerabilities, and
// the kept count sorts as a number.
func TestCriticalPresetFollowsTheVulnerabilitySync(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, df := fieldFleet(t, db)
		c, _, _ := fl.linkedStateFixture(ScopeServer, "")
		ctx := t.Context()
		if _, err := fl.s.syncVulnerabilityState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.EditKeptFields(ctx, c.ID, []string{FieldAgent, FieldAgentVersion, FieldCriticalVulnerabilities}, nil, nil); err != nil {
			t.Fatal(err)
		}
		presets := func(agentPresets bool) string {
			t.Helper()
			kept, err := df.KeptFields(ctx, keeperOf(c.ID))
			if err != nil {
				t.Fatal(err)
			}
			fields, err := fl.s.ActivePresetFields(ctx, kept, agentPresets)
			if err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, f := range fields {
				keys = append(keys, f.Key)
			}
			slices.Sort(keys)
			return strings.Join(keys, ",")
		}
		if got := presets(false); got != FieldCriticalVulnerabilities {
			t.Fatalf("presets without security view: %q", got)
		}
		if got := presets(true); got != FieldAgent+","+FieldCriticalVulnerabilities {
			t.Fatalf("presets with security view: %q", got)
		}

		kept, err := df.KeptFields(ctx, keeperOf(c.ID))
		if err != nil {
			t.Fatal(err)
		}
		critical := devicefields.ByKey(kept, FieldCriticalVulnerabilities)
		ids := []string{"200000009", "200000100", "200000010"}
		if err := db.InTx(ctx, func(tx *store.Tx) error {
			var sets []devicefields.Set
			for _, id := range ids {
				n, _ := strconv.Atoi(strings.TrimLeft(id[1:], "0"))
				p, err := critical.Parse(n)
				if err != nil {
					return err
				}
				sets = append(sets, devicefields.Set{Field: critical, DeviceID: id, Value: p})
			}
			_, err := df.WriteKeptIn(ctx, tx, keeperOf(c.ID), sets)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		values, _, err := df.ListValues(ctx, devicefields.System, ids)
		if err != nil {
			t.Fatal(err)
		}
		critical.SortByValue(ids, values, true)
		if got := strings.Join(ids, ","); got != "200000100,200000010,200000009" {
			t.Fatalf("critical counts sorted as %s", got)
		}

		var off Input
		_ = json.Unmarshal([]byte(`{"sync":{"vulnerabilities":false}}`), &off)
		if _, _, err := fl.s.Update(ctx, c.ID, off); err != nil {
			t.Fatal(err)
		}
		if got := presets(true); got != FieldAgent {
			t.Fatalf("presets after the vulnerability sync stopped: %q", got)
		}
	})
}
