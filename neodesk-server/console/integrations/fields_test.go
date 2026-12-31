package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// fieldsSetup makes the organizations acme and globex, the device A in
// acme, B in both and N in none, and fields with values: customer and
// warranty_until of the server, price of the server but restricted, site
// of acme and floor of globex. N has a stored site from before it left
// acme.
func fieldsSetup(t *testing.T, db *store.DB, s *Service) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`)
	mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'A'), ('acme', 'B'), ('globex', 'B')`)
	fs := devicefields.New(db)
	s.o.Fields = func() *devicefields.Service { return fs }
	field := func(org, key, typ string, restricted bool) *devicefields.Field {
		f, err := fs.Create(ctx, devicefields.Input{OrgID: ptr(org), Key: ptr(key), Label: ptr(key), Type: ptr(typ), Restricted: ptr(restricted)})
		if err != nil {
			t.Fatalf("field %s: %v", key, err)
		}
		return f
	}
	customer := field("", "customer", "text", false)
	warranty := field("", "warranty_until", "date", false)
	price := field("", "price", "number", true)
	site := field("acme", "site", "text", false)
	floor := field("globex", "floor", "text", false)
	var sets []devicefields.Set
	set := func(f *devicefields.Field, device string, v any) {
		p, err := f.Parse(v)
		if err != nil {
			t.Fatal(err)
		}
		sets = append(sets, devicefields.Set{Field: f, DeviceID: device, Value: p})
	}
	set(customer, "A", "Acme")
	set(warranty, "A", "2027-01-31")
	set(price, "A", 4711)
	set(site, "A", "AcmeSiteBerlin")
	set(customer, "B", "Both")
	set(price, "B", 4712)
	set(site, "B", "AcmeSiteHamburg")
	set(floor, "B", "GlobexFloorNine")
	set(site, "N", "LeftAcmeSite")
	if _, err := fs.Write(ctx, sets, 1); err != nil {
		t.Fatal(err)
	}
}

// byDevice reads the payloads by their device's id.
func byDevice(t *testing.T, bodies [][]byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, b := range bodies {
		var p Payload
		if err := json.Unmarshal(b, &p); err != nil || p.Event.Device == nil {
			t.Fatalf("payload %s: %v", b, err)
		}
		out[p.Event.Device.ID] = string(b)
	}
	return out
}

func fieldsOf(t *testing.T, body string) map[string]any {
	t.Helper()
	var p struct {
		Event struct {
			Device map[string]json.RawMessage `json:"device"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	raw, ok := p.Event.Device["fields"]
	if !ok {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// carriesPrice tells whether a payload holds the restricted price of A or
// B, as a value or by its key. The delivery's and the event's ids are
// random hex and may hold the digits 4711 or 4712 (as dlv_...-4712 did
// in CI run 46788215885), so a value counts only as a JSON value.
func carriesPrice(body string) bool {
	for _, v := range []string{"4711", "4712"} {
		for _, quoted := range []string{":" + v, `"` + v + `"`, "[" + v, "," + v} {
			if strings.Contains(body, quoted) {
				return true
			}
		}
	}
	return strings.Contains(body, `"price"`)
}

// A webhook gets the device's field values; never a restricted one, an
// organization's only on that organization's devices, and a webhook of an
// organization never another organization's.
func TestWebhookPayloadCarriesTheDevicesFields(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		fieldsSetup(t, db, s)
		all, acme := newReceiver(t, 200), newReceiver(t, 200)
		webhook(t, s, all.srv.URL, DeviceOffline)
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: ptr("acme"), URL: ptr(acme.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: ptr(ScopeOrganization), ScopeID: ptr("acme")}, "a"); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"A", "B", "N"} {
			s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: id}})
		}
		step(s)
		if all.count() != 3 || acme.count() != 2 {
			t.Fatalf("all got %d, acme got %d", all.count(), acme.count())
		}
		got := byDevice(t, all.bodies)
		if f := fieldsOf(t, got["A"]); !reflect.DeepEqual(f, map[string]any{"customer": "Acme", "warranty_until": "2027-01-31", "site": "AcmeSiteBerlin"}) {
			t.Errorf("A carries %v", f)
		}
		if f := fieldsOf(t, got["B"]); !reflect.DeepEqual(f, map[string]any{"customer": "Both", "site": "AcmeSiteHamburg", "floor": "GlobexFloorNine"}) {
			t.Errorf("B carries %v", f)
		}
		// N has only a value of acme's field and isn't in acme: no fields
		if strings.Contains(got["N"], "LeftAcmeSite") || strings.Contains(got["N"], `"fields"`) {
			t.Errorf("N carries %s", got["N"])
		}
		for id, body := range got {
			if carriesPrice(body) {
				t.Errorf("the restricted price of %s left the server: %s", id, body)
			}
		}

		scoped := byDevice(t, acme.bodies)
		if f := fieldsOf(t, scoped["B"]); !reflect.DeepEqual(f, map[string]any{"customer": "Both", "site": "AcmeSiteHamburg"}) {
			t.Errorf("acme's webhook gets for B %v", f)
		}
		if strings.Contains(scoped["B"], "GlobexFloorNine") {
			t.Errorf("globex's field reached acme's webhook: %s", scoped["B"])
		}

		// the queue keeps no field values
		rows, err := db.Query(ctx, `SELECT body FROM integration_events`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var body string
			if err := rows.Scan(&body); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(body, "fields") {
				t.Errorf("stored event %s", body)
			}
		}
	})
}

// A syslog target with JSON gets the fields too, without restricted ones.
func TestSyslogJSONCarriesTheDevicesFields(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		fieldsSetup(t, db, s)
		l := listenSyslog(t, "udp", nil, "")
		syslogTarget(t, s, "udp://"+l.addr, nil, DeviceOnline)
		s.Emit(context.Background(), Event{Type: DeviceOnline, Device: &Device{ID: "A"}})
		step(s)
		body := parse5424(t, l.wait(1)[0]).body
		if f := fieldsOf(t, body); !reflect.DeepEqual(f, map[string]any{"customer": "Acme", "warranty_until": "2027-01-31", "site": "AcmeSiteBerlin"}) {
			t.Errorf("the SIEM gets %v", f)
		}
		if carriesPrice(body) {
			t.Errorf("the restricted price left the server: %s", body)
		}
	})
}

// FieldsFor is what a sink of another package (the Wazuh target) calls:
// the same rules as for webhooks, without a delivery.
func TestFieldsForAnotherSink(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		fieldsSetup(t, db, s)
		all := &Target{ScopeType: ScopeAll}
		acme := &Target{ScopeType: ScopeOrganization, ScopeID: "acme"}
		ev := Event{Type: DeviceOnline, Device: &Device{ID: "B", Fields: map[string]any{"stale": "x"}}}
		if f := s.FieldsFor(ctx, all, ev).Device.Fields; !reflect.DeepEqual(f, map[string]any{"customer": "Both", "site": "AcmeSiteHamburg", "floor": "GlobexFloorNine"}) {
			t.Errorf("a server-wide target gets %v", f)
		}
		if f := s.FieldsFor(ctx, acme, ev).Device.Fields; !reflect.DeepEqual(f, map[string]any{"customer": "Both", "site": "AcmeSiteHamburg"}) {
			t.Errorf("acme's target gets %v", f)
		}
		if ev.Device.Fields["stale"] != "x" {
			t.Error("FieldsFor changed the event it was given")
		}
		if f := s.FieldsFor(ctx, all, Event{Type: DeviceOnline, Device: &Device{ID: "N"}}).Device.Fields; f != nil {
			t.Errorf("N gets %v", f)
		}
	})
}

// A sink that needs numbers exactly (the Wazuh target) reads them from
// ExactData; Data keeps float64 for the other readers.
func TestExactDataKeepsNumbersAsWritten(t *testing.T) {
	body := []byte(`{"id":"e1","type":"audit.entry","occurred_at":"2026-12-05T10:15:00.123Z",` +
		`"data":{"audit":{"seq":9007199254740993,"x":1.0000000000000001},"n":7}}`)
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		t.Fatal(err)
	}
	if _, ok := ev.Data["n"].(float64); !ok {
		t.Fatalf("Data has %T", ev.Data["n"])
	}
	exact := ev.ExactData()
	audit := exact["audit"].(map[string]any)
	if audit["seq"] != json.Number("9007199254740993") || audit["x"] != json.Number("1.0000000000000001") || exact["n"] != json.Number("7") {
		t.Fatalf("exact data %v", exact)
	}
	// a copy keeps it; data changed after the read is not answered from
	// the stale copy
	cp := ev
	if cp.ExactData()["audit"].(map[string]any)["seq"] != json.Number("9007199254740993") {
		t.Fatal("a copy lost the exact data")
	}
	cp.Data["audit"].(map[string]any)["seq"] = 5.0
	if got := cp.ExactData()["audit"].(map[string]any)["seq"]; got != json.Number("5") {
		t.Fatalf("data changed in place gives %v", got)
	}
	cp.Data = map[string]any{"other": int64(1) << 60}
	if got := cp.ExactData(); got["other"] != json.Number("1152921504606846976") || got["audit"] != nil {
		t.Fatalf("changed data gives %v", got)
	}
	// an event that never went through the queue
	if got := (Event{Data: map[string]any{"seq": int64(9007199254740993)}}).ExactData(); got["seq"] != json.Number("9007199254740993") {
		t.Fatalf("emitted event gives %v", got)
	}
	// the stored form is unchanged
	again, _ := json.Marshal(ev)
	if !bytes.Contains(again, []byte(`"data":{"audit":{`)) || bytes.Contains(again, []byte("rawData")) {
		t.Fatalf("marshalled %s", again)
	}
}
