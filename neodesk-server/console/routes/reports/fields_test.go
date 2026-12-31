package reports_test

import (
	"context"
	"encoding/json"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail/mailtest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/reportschedule"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// fieldsWorld is a console with four devices and device fields:
//
//	PC1  Acme    online   customer Acme, price 120, acme_site Berlin, tags Gold and Silver
//	PC2  -       offline  banned, customer Zeta
//	PC3  Globex  online   customer Acme, price 80, a stale acme_site Paris
//	PC4  -       offline  no values
//
// price is restricted; acme_site is a field of Acme, so PC3 (of Globex)
// never shows its value. The operator (id 5) is an admin of Acme, the
// viewer (id 6) a member of Globex; neither has device.fields_restricted.
func fieldsWorld(t *testing.T, db *store.DB, smtp bool) (*routetest.World, *mailtest.Outbox) {
	t.Helper()
	api := routetest.NewAPI()
	api.On("GET /api/peers", 200, `[{"id":"PC1"},{"id":"PC2"},{"id":"PC3"},{"id":"PC4"}]`)
	w, box := scheduleWorld(t, db, api, smtp)
	ctx := context.Background()
	for _, statement := range []string{
		// the server's organization tables, as much of them as fields read
		`CREATE TABLE org_users (org_id TEXT NOT NULL, username TEXT NOT NULL, role TEXT, server_user_id INTEGER)`,
		`CREATE TABLE org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`,
		`INSERT INTO org_users (org_id, username, role, server_user_id) VALUES ('acme', 'e2e_operator', 'admin', 5), ('globex', 'e2e_viewer', 'user', 6)`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'PC1'), ('globex', 'PC3')`,
		`INSERT INTO peer (id, note, info, status_online, is_banned, banned_reason, is_deleted) VALUES
			('PC1', 'One', '{"os":"Windows"}', TRUE, FALSE, '', FALSE),
			('PC2', 'Two', '{"os":"Linux"}', FALSE, TRUE, 'Lost', FALSE),
			('PC3', 'Three', '{"os":"macOS"}', TRUE, FALSE, '', FALSE),
			('PC4', 'Four', '{"os":"Linux"}', FALSE, FALSE, '', FALSE)`,
	} {
		if _, err := w.DB.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	svc := w.Server.Deps().DeviceFields
	str := func(s string) *string { return &s }
	yes := true
	create := func(in devicefields.Input) *devicefields.Field {
		t.Helper()
		f, err := svc.Create(ctx, in)
		if err != nil {
			t.Fatalf("create %s: %v", *in.Key, err)
		}
		return f
	}
	customer := create(devicefields.Input{Key: str("customer"), Label: str("Customer"), Type: str("text")})
	price := create(devicefields.Input{Key: str("price"), Label: str("Contract price"), Type: str("number"), Restricted: &yes})
	site := create(devicefields.Input{Key: str("acme_site"), Label: str("Acme site"), Type: str("text"), OrgID: str("acme")})
	tags := create(devicefields.Input{Key: str("tags"), Label: str("Tags"), Type: str("choice"), Multiple: &yes,
		Choices: &[]devicefields.ChoiceInput{{Label: "Gold"}, {Label: "Silver"}}})
	var sets []devicefields.Set
	set := func(f *devicefields.Field, device string, v any) {
		t.Helper()
		p, err := f.Parse(v)
		if err != nil {
			t.Fatalf("%s on %s: %v", f.Key, device, err)
		}
		sets = append(sets, devicefields.Set{Field: f, DeviceID: device, Value: p})
	}
	set(customer, "PC1", "Acme")
	set(price, "PC1", 120.0)
	set(site, "PC1", "Berlin")
	set(tags, "PC1", []any{"Gold", "Silver"})
	set(customer, "PC2", "Zeta")
	set(customer, "PC3", "Acme")
	set(price, "PC3", 80.0)
	set(site, "PC3", "Paris")
	if _, err := svc.Write(ctx, sets, 0); err != nil {
		t.Fatal(err)
	}
	return w, box
}

// fieldReport is the part of a device report that device fields add.
type fieldReport struct {
	Filters map[string]any `json:"filters"`
	Data    struct {
		DeviceFields []struct {
			Key, Label, Type, Column string
		} `json:"device_fields"`
		Devices       []map[string]any `json:"devices"`
		BannedDevices []map[string]any `json:"banned_devices"`
		Groups        []map[string]any `json:"groups"`
	} `json:"data"`
}

func generateFields(t *testing.T, a *routetest.Agent, body string) fieldReport {
	t.Helper()
	got := a.Do("POST", "/api/reports/generate", body)
	if got.Status != 200 {
		t.Fatalf("generate %s: %d %s", body, got.Status, got.Body)
	}
	var out fieldReport
	if err := json.Unmarshal([]byte(got.Body), &out); err != nil {
		t.Fatalf("%v: %s", err, got.Body)
	}
	return out
}

// byID is the devices of a report by id.
func byID(rows []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, row := range rows {
		out[row["id"].(string)] = row
	}
	return out
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// The device report lists the devices with the picked fields as columns,
// their values as JSON gives them, and groups them by a field: by its
// text value, the devices without one last, each group with its counts.
func TestDeviceReportShowsAndGroupsByFields(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := fieldsWorld(t, db, false)
		r := generateFields(t, w.As("super_admin"), `{"type":"devices","fields":["customer","price","acme_site","tags"],"group_by":"customer"}`)
		if jsonOf(r.Filters) != `{"fields":["customer","price","acme_site","tags"],"group_by":"customer"}` {
			t.Errorf("filters: %s", jsonOf(r.Filters))
		}
		if len(r.Data.DeviceFields) != 4 || r.Data.DeviceFields[1].Label != "Contract price" || r.Data.DeviceFields[1].Column != "field_price" {
			t.Errorf("device_fields: %+v", r.Data.DeviceFields)
		}
		var order []string
		for _, row := range r.Data.Devices {
			order = append(order, row["id"].(string))
		}
		if strings.Join(order, ",") != "PC1,PC3,PC2,PC4" {
			t.Errorf("devices by customer: %v", order)
		}
		d := byID(r.Data.Devices)
		if jsonOf(d["PC1"]) != `{"banned":false,"field_acme_site":"Berlin","field_customer":"Acme","field_price":120,"field_tags":["Gold","Silver"],"hostname":"One","id":"PC1","online":true,"platform":"Windows"}` {
			t.Errorf("PC1: %s", jsonOf(d["PC1"]))
		}
		if d["PC3"]["field_acme_site"] != nil || d["PC3"]["field_price"] != 80.0 || d["PC4"]["field_customer"] != nil {
			t.Errorf("PC3 and PC4: %s %s", jsonOf(d["PC3"]), jsonOf(d["PC4"]))
		}
		if got := jsonOf(r.Data.Groups); got != `[{"banned":0,"devices":2,"offline":0,"online":2,"value":"Acme"},`+
			`{"banned":1,"devices":1,"offline":1,"online":0,"value":"Zeta"},{"banned":0,"devices":1,"offline":1,"online":0,"value":null}]` {
			t.Errorf("groups: %s", got)
		}

		// the security report's banned devices get the columns too
		sec := generateFields(t, w.As("super_admin"), `{"type":"security","fields":"customer, tags"}`)
		if len(sec.Data.BannedDevices) != 1 || sec.Data.BannedDevices[0]["field_customer"] != "Zeta" {
			t.Errorf("banned devices: %s", jsonOf(sec.Data.BannedDevices))
		}
		// a report without devices ignores them
		if got := w.As("super_admin").Do("POST", "/api/reports/generate", `{"type":"tickets","fields":["customer"]}`); got.Status != 200 || strings.Contains(got.Body, "customer") {
			t.Errorf("tickets with fields: %d %s", got.Status, got.Body)
		}
		// without fields the device report is as it was
		if got := w.As("super_admin").Do("POST", "/api/reports/generate", `{"type":"devices","fields":[]}`); got.Status != 200 ||
			strings.Contains(got.Body, `"devices":[`) || strings.Contains(got.Body, `"fields"`) {
			t.Errorf("devices without fields: %d %s", got.Status, got.Body)
		}
	})
}

// An account without device.fields_restricted neither gets nor may pick a
// restricted field: picking it is refused like a key no field has, and
// the list of fields a report can show leaves it out.
func TestRestrictedFieldsStayOutOfReports(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := fieldsWorld(t, db, false)
		viewer := w.As("viewer")
		for _, body := range []string{
			`{"type":"devices","fields":["customer","price"]}`,
			`{"type":"devices","group_by":"price"}`,
			`{"type":"security","fields":"price"}`,
		} {
			for _, path := range []string{"/api/reports/generate", "/api/reports/generate/csv"} {
				got := viewer.Do("POST", path, body)
				if got.Status != 400 || !strings.Contains(got.Body, `"code":"device_field_unknown_field"`) || !strings.Contains(got.Body, `"key":"price"`) {
					t.Errorf("%s %s as viewer: %d %s", path, body, got.Status, got.Body)
				}
			}
		}
		got := viewer.Do("POST", "/api/reports/generate", `{"type":"devices","fields":["customer"]}`)
		// ":120" is the price as a value; a bare "120" also matches a
		// generated_at that ends in .120Z
		if got.Status != 200 || strings.Contains(got.Body, "price") || strings.Contains(got.Body, ":120") || !strings.Contains(got.Body, `"field_customer":"Acme"`) {
			t.Errorf("devices as viewer: %d %s", got.Status, got.Body)
		}
		list := viewer.Do("GET", "/api/reports/device-fields", "")
		if list.Status != 200 || strings.Contains(list.Body, "price") || !strings.Contains(list.Body, `"key":"customer"`) {
			t.Errorf("fields as viewer: %d %s", list.Status, list.Body)
		}
		if list := w.As("global_admin").Do("GET", "/api/reports/device-fields", ""); list.Status != 200 || !strings.Contains(list.Body, `"key":"price","label":"Contract price","type":"number","org_id":"","restricted":true`) {
			t.Errorf("fields as global admin: %d %s", list.Status, list.Body)
		}
		if got := w.As("global_admin").Do("POST", "/api/reports/generate", `{"type":"devices","fields":["price"]}`); got.Status != 200 || !strings.Contains(got.Body, `"field_price":120`) {
			t.Errorf("devices as global admin: %d %s", got.Status, got.Body)
		}
	})
}

// A field of an organization has values only on that organization's
// devices, also for an account that sees every organization, and an
// account outside the organization can't pick it.
func TestOrganizationFieldsInReports(t *testing.T) {
	// The operator here stands for an account that reads reports, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "audit.view")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := fieldsWorld(t, db, false)
		for _, role := range []string{"operator", "super_admin"} {
			r := generateFields(t, w.As(role), `{"type":"devices","fields":["acme_site"]}`)
			d := byID(r.Data.Devices)
			if d["PC1"]["field_acme_site"] != "Berlin" || d["PC3"]["field_acme_site"] != nil || len(d) != 4 {
				t.Errorf("acme_site as %s: %s", role, jsonOf(r.Data.Devices))
			}
		}
		viewer := w.As("viewer")
		if got := viewer.Do("POST", "/api/reports/generate", `{"type":"devices","fields":["acme_site"]}`); got.Status != 400 || !strings.Contains(got.Body, `"key":"acme_site"`) {
			t.Errorf("acme_site as viewer: %d %s", got.Status, got.Body)
		}
		if got := viewer.Do("GET", "/api/reports/device-fields", ""); strings.Contains(got.Body, "acme_site") {
			t.Errorf("fields as viewer: %s", got.Body)
		}
	})
}

// The CSV of the device list carries the field columns with their values
// as text: several choices joined by "; ".
func TestDeviceFieldsInTheCSV(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := fieldsWorld(t, db, false)
		got := w.As("super_admin").Do("POST", "/api/reports/generate/csv", `{"type":"devices","section":"devices","fields":["customer","tags"]}`)
		lines := strings.Split(strings.TrimSuffix(strings.TrimPrefix(got.Body, "\xef\xbb\xbf"), "\r\n"), "\r\n")
		if got.Status != 200 || len(lines) != 5 || lines[0] != "id,hostname,platform,online,banned,field_customer,field_tags" ||
			lines[1] != "PC1,One,Windows,true,false,Acme,Gold; Silver" || lines[2] != "PC2,Two,Linux,false,true,Zeta," {
			t.Errorf("csv: %d %q", got.Status, got.Body)
		}
		got = w.As("super_admin").Do("POST", "/api/reports/generate/csv", `{"type":"devices","section":"groups","group_by":"customer"}`)
		if got.Status != 200 || got.Body != "\xef\xbb\xbfvalue,devices,online,offline,banned\r\nAcme,2,2,0,0\r\nZeta,1,0,1,1\r\n,1,0,1,0\r\n" {
			t.Errorf("csv of the groups: %d %q", got.Status, got.Body)
		}
	})
}

// A schedule keeps the field columns and the grouping it was saved with
// and runs with what its owner sees then: an owner without
// device.fields_restricted gets the report without the restricted column.
// Saving one with a field the account doesn't see is refused.
func TestScheduledReportShowsWhatTheOwnerSees(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, box := fieldsWorld(t, db, true)
		admin := w.As("admin")
		id := savedReport(t, admin, "devices", "Fleet")
		path := "/api/reports/saved/" + strconv.Itoa(id) + "/schedule"
		if got := admin.Do("PUT", path, `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"],"fields":["nope"]}`); got.Status != 400 ||
			!strings.Contains(got.Body, `"code":"device_field_unknown_field"`) {
			t.Fatalf("schedule with an unknown field: %d %s", got.Status, got.Body)
		}
		setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"],"fields":["customer","price"],"group_by":"customer"}`)
		if got := admin.Do("GET", path, ""); !strings.Contains(got.Body, `"fields":["customer","price"],"group_by":"customer"`) {
			t.Errorf("stored schedule: %s", got.Body)
		}
		slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
		file := func(now time.Time) string {
			t.Helper()
			if ran := runDue(t, w, now, time.UTC); ran != 1 {
				t.Fatalf("%d runs", ran)
			}
			mails := box.Take()["extern@example.test"]
			if len(mails) != 1 || len(mails[0].Attachments) != 1 {
				t.Fatalf("mails: %v", mails)
			}
			return string(mails[0].Attachments[0].Data)
		}
		if csv := file(slot); !strings.HasPrefix(csv, "\xef\xbb\xbfid,hostname,platform,online,banned,field_customer,field_price\r\nPC1,One,Windows,true,false,Acme,120\r\nPC3,") {
			t.Errorf("file as the admin: %q", csv)
		}
		// the viewer has audit.view but not device.fields_restricted
		setOwner(t, w, id, "viewer")
		csv := file(slot.AddDate(0, 0, 1))
		if !strings.HasPrefix(csv, "\xef\xbb\xbfid,hostname,platform,online,banned,field_customer\r\nPC1,One,Windows,true,false,Acme\r\nPC3,") || strings.Contains(csv, "120") {
			t.Errorf("file as the viewer: %q", csv)
		}
	})
}
