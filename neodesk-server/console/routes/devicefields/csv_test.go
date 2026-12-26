package devicefields_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// storedValues reads every stored value as "device key value" lines,
// sorted.
func storedValues(t *testing.T, w *routetest.World) []string {
	t.Helper()
	rows, err := w.DB.Query(context.Background(), `SELECT v.device_id, d.field_key, v.value FROM device_field_values v JOIN device_field_defs d ON d.id = v.field_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var device, key, value string
		if err := rows.Scan(&device, &key, &value); err != nil {
			t.Fatal(err)
		}
		out = append(out, device+" "+key+" "+value)
	}
	sort.Strings(out)
	return out
}

type planOut struct {
	Columns        []string `json:"columns"`
	UnknownColumns []string `json:"unknown_columns"`
	Rows           []struct {
		Line     int    `json:"line"`
		DeviceID string `json:"device_id"`
		Changes  []struct {
			Key string `json:"key"`
			Old string `json:"old"`
			New string `json:"new"`
		} `json:"changes"`
		Problems []struct {
			Key   string `json:"key"`
			Code  string `json:"code"`
			Error string `json:"error"`
		} `json:"problems"`
		Warnings []struct {
			Key  string `json:"key"`
			Code string `json:"code"`
		} `json:"warnings"`
	} `json:"rows"`
	Changes   int    `json:"changes"`
	BadRows   int    `json:"bad_rows"`
	Unchanged int    `json:"unchanged"`
	PlanID    string `json:"plan_id"`
	Applied   bool   `json:"applied"`
	Changed   int    `json:"changed"`
	Skipped   int    `json:"skipped"`
}

func importCSV(t *testing.T, a *routetest.Agent, query, csv string) (routetest.Answer, planOut) {
	t.Helper()
	got := a.Do("POST", "/api/device-fields/import"+query, csv, "Content-Type", "text/csv")
	var out planOut
	if got.Status == 200 {
		if err := json.Unmarshal(read(t, got).Data, &out); err != nil {
			t.Fatal(err)
		}
	}
	return got, out
}

// The dry run changes nothing and lists per line what would change and
// what is wrong; the import refuses while lines have problems, and with
// skip_bad_rows sets exactly what the dry run listed for the other lines,
// with one audit entry per value.
func TestImportDryRunAndRealRun(t *testing.T) {
	w := newWorld(t, nil)
	setup(t, w)
	admin := w.As("super_admin")
	createField(t, admin, `{"key":"until","label":"Warranty until","type":"date","required":true}`)
	csv := "\ufeffid;customer;price;acme_site;until\r\n" +
		"PC1;Acme Corp;;-;2027-01-31\r\n" + // customer changes, price stays, acme_site cleared
		"PC2;Initech;7;;\r\n" + // new values; until is required and stays empty
		"PC3;Globex;abc;;\r\n" + // price isn't a number
		"NOPE;x;;;\r\n" + // no such device
		"PC2;;;;\r\n" // PC2 twice
	before := storedValues(t, w)
	auditBefore := len(w.AuditRows())

	got, plan := importCSV(t, admin, "?dry_run=true", csv)
	if got.Status != 200 {
		t.Fatalf("dry run: %d %s", got.Status, got.Body)
	}
	if after := storedValues(t, w); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the dry run changed values:\nbefore %v\nafter  %v", before, after)
	}
	if len(w.AuditRows()) != auditBefore {
		t.Fatalf("the dry run wrote audit entries")
	}
	if plan.Applied || plan.BadRows != 3 || plan.Changes != 5 || len(plan.UnknownColumns) != 0 {
		t.Fatalf("plan: %s", got.Body)
	}
	listed := map[string]string{}
	problems := map[int]string{}
	warned := false
	for _, row := range plan.Rows {
		for _, c := range row.Changes {
			if len(row.Problems) == 0 {
				listed[row.DeviceID+" "+c.Key] = c.New
			}
		}
		for _, p := range row.Problems {
			problems[row.Line] += p.Code + " "
			if p.Error == "" {
				t.Errorf("problem %s of line %d has no text", p.Code, row.Line)
			}
		}
		for _, wn := range row.Warnings {
			warned = warned || row.DeviceID == "PC2" && wn.Key == "until" && wn.Code == "import_required_empty"
		}
	}
	wantListed := map[string]string{"PC1 customer": "Acme Corp", "PC1 acme_site": "", "PC1 until": "2027-01-31", "PC2 customer": "Initech", "PC2 price": "7"}
	if fmt.Sprint(listed) != fmt.Sprint(wantListed) {
		t.Fatalf("listed changes %v, want %v", listed, wantListed)
	}
	if problems[4] != "value_misfit " || problems[5] != "device_not_found " || problems[6] != "import_device_twice " {
		t.Fatalf("problems %v", problems)
	}
	if !warned {
		t.Errorf("no warning for the required field PC2 leaves empty: %s", got.Body)
	}

	// Lines with problems refuse the import, which changes nothing
	refused, _ := importCSV(t, admin, "", csv)
	if refused.Status != 400 || read(t, refused).Code != "device_field_import_has_problems" || read(t, refused).Count != 3 {
		t.Fatalf("import with problems: %d %s", refused.Status, refused.Body)
	}
	if after := storedValues(t, w); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the refused import changed values")
	}

	// skip_bad_rows sets exactly what the dry run listed
	got, done := importCSV(t, admin, "?skip_bad_rows=true&plan_id="+plan.PlanID, csv)
	if got.Status != 200 || !done.Applied || done.Changed != len(wantListed) || done.Skipped != 3 {
		t.Fatalf("import: %d %s", got.Status, got.Body)
	}
	want := map[string]string{}
	for _, line := range before {
		parts := strings.SplitN(line, " ", 3)
		want[parts[0]+" "+parts[1]] = parts[2]
	}
	for k, v := range wantListed {
		if v == "" {
			delete(want, k)
		} else {
			want[k] = v
		}
	}
	var wantLines []string
	for k, v := range want {
		wantLines = append(wantLines, k+" "+v)
	}
	sort.Strings(wantLines)
	if after := storedValues(t, w); strings.Join(after, "\n") != strings.Join(wantLines, "\n") {
		t.Fatalf("after the import:\n%v\nwant\n%v", after, wantLines)
	}
	var audited int
	for _, row := range w.AuditRows()[auditBefore:] {
		if strings.HasPrefix(row, "device_field_value_changed|") {
			audited++
		}
	}
	if audited != len(wantListed) {
		t.Fatalf("%d audit entries, want %d", audited, len(wantListed))
	}

	// The same file again changes nothing; a plan of a dry run before a
	// change in between is refused
	_, again := importCSV(t, admin, "?dry_run=true", "id,customer\nPC1,Acme Corp\nPC2,Initech\n")
	if again.Changes != 0 || again.Unchanged != 2 {
		t.Fatalf("second dry run: %+v", again)
	}
	_, stale := importCSV(t, admin, "?dry_run=true", "id,customer\nPC2,Hooli\n")
	mustDo(t, admin, 200, "PUT", "/api/devices/PC2/fields", `{"values":{"customer":"Umbrella"}}`)
	if got, _ := importCSV(t, admin, "?plan_id="+stale.PlanID, "id,customer\nPC2,Hooli\n"); got.Status != 409 || read(t, got).Code != "device_field_import_changed" {
		t.Fatalf("import of a stale plan: %d %s", got.Status, got.Body)
	}
}

// A column of a restricted field is refused for an account without "See
// restricted device fields" the same way as a column that is no field,
// and the export never has it; an account with the permission gets both.
func TestImportAndExportOfRestrictedFields(t *testing.T) {
	w := newWorld(t, nil)
	setup(t, w)
	operator := w.As("operator") // device.fields_edit, not device.fields_restricted

	got, plan := importCSV(t, operator, "?dry_run=true", "id,customer,price\nPC1,Acme,999\n")
	_, nosuch := importCSV(t, operator, "?dry_run=true", "id,customer,nosuch\nPC1,Acme,999\n")
	if got.Status != 200 || fmt.Sprint(plan.UnknownColumns) != "[price]" || fmt.Sprint(nosuch.UnknownColumns) != "[nosuch]" {
		t.Fatalf("dry run with the restricted column: %d %s", got.Status, got.Body)
	}
	if strings.Contains(got.Body, "120") {
		t.Fatalf("the dry run shows the restricted value: %s", got.Body)
	}
	before := storedValues(t, w)
	refused, _ := importCSV(t, operator, "", "id,customer,price\nPC1,Acme,999\n")
	other, _ := importCSV(t, operator, "", "id,customer,nosuch\nPC1,Acme,999\n")
	if refused.Status != 400 || read(t, refused).Code != "device_field_unknown_field" {
		t.Fatalf("import with the restricted column: %d %s", refused.Status, refused.Body)
	}
	if strings.ReplaceAll(refused.Body, "price", "nosuch") != other.Body {
		t.Fatalf("the refusals differ:\n%s\n%s", refused.Body, other.Body)
	}
	if after := storedValues(t, w); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the refused import changed values")
	}

	day := time.Now().In(otherDayZone(t)).Format(time.DateOnly)
	export := operator.Do("GET", "/api/device-fields/export", "")
	if got := export.Header.Get("Content-Disposition"); got != `attachment; filename="device-fields-`+day+`.csv"` {
		t.Errorf("Content-Disposition %q, want today in the server's time zone (%s)", got, day)
	}
	if export.Status != 200 || strings.Contains(export.Body, "price") || strings.Contains(export.Body, "120") {
		t.Fatalf("operator's export: %d %q", export.Status, export.Body)
	}
	if !strings.HasPrefix(export.Body, "\ufeffid,customer,acme_site\r\n") || !strings.Contains(export.Body, "PC1,Acme,Berlin\r\n") {
		t.Fatalf("operator's export: %q", export.Body)
	}
	if got := operator.Do("GET", "/api/device-fields/export?keys=customer,price", ""); got.Status != 400 || read(t, got).Code != "device_field_unknown_field" {
		t.Fatalf("export naming the restricted field: %d %s", got.Status, got.Body)
	}
	if got := operator.Do("GET", "/api/device-fields/export?f=price:min:1", ""); got.Status != 400 {
		t.Fatalf("export filtered by the restricted field: %d %s", got.Status, got.Body)
	}
	viewer := w.As("viewer") // member of Globex: no Acme field
	if got := viewer.Do("GET", "/api/device-fields/export", ""); got.Status != 200 || strings.Contains(got.Body, "acme_site") || strings.Contains(got.Body, "Berlin") || strings.Contains(got.Body, "price") {
		t.Fatalf("viewer's export: %d %q", got.Status, got.Body)
	}

	global := w.As("global_admin")
	if got := global.Do("GET", "/api/device-fields/export?sep=semicolon&keys=price", ""); got.Status != 200 || got.Body != "\ufeffid;price\r\nPC1;120\r\nPC2;\r\nPC3;80\r\n" {
		t.Fatalf("global admin's export: %d %q", got.Status, got.Body)
	}
}

// The export puts a single quote in front of a text a spreadsheet would
// read as a formula, and the import takes it off: an export imports back
// without changes.
func TestExportIsSafeInSpreadsheetsAndImportsBack(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	createField(t, admin, `{"key":"note","label":"Note","type":"text"}`)
	createField(t, admin, `{"key":"delta","label":"Delta","type":"number"}`)
	mustDo(t, admin, 200, "PUT", "/api/devices/PC1/fields", `{"values":{"note":"=HYPERLINK(\"http://x\")","delta":-5}}`)
	mustDo(t, admin, 200, "PUT", "/api/devices/PC2/fields", `{"values":{"note":"-"}}`)
	export := admin.Do("GET", "/api/device-fields/export", "")
	if !strings.Contains(export.Body, `PC1,"'=HYPERLINK(""http://x"")",-5`) || !strings.Contains(export.Body, "PC2,'-,") {
		t.Fatalf("export: %q", export.Body)
	}
	_, plan := importCSV(t, admin, "?dry_run=true", export.Body)
	if plan.Changes != 0 || plan.BadRows != 0 || plan.Unchanged != 3 {
		t.Fatalf("the export imports back with changes: %+v", plan)
	}
	// Multipart, as the console's page sends it
	body := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"v.csv\"\r\nContent-Type: text/csv\r\n\r\nid,note\r\nPC3,Lobby\r\n--b\r\nContent-Disposition: form-data; name=\"dry_run\"\r\n\r\ntrue\r\n--b--\r\n"
	got := admin.Do("POST", "/api/device-fields/import", body, "Content-Type", "multipart/form-data; boundary=b")
	if got.Status != 200 || !strings.Contains(got.Body, `"new":"Lobby"`) || !strings.Contains(got.Body, `"dry_run":true`) {
		t.Fatalf("multipart dry run: %d %s", got.Status, got.Body)
	}
	if strings.Contains(strings.Join(storedValues(t, w), "\n"), "Lobby") {
		t.Fatal("the multipart dry run set the value")
	}
	// JSON with the file as text
	js, _ := json.Marshal(map[string]any{"csv": "id,note\nPC3,Lobby\n"})
	if got := admin.Do("POST", "/api/device-fields/import", string(js)); got.Status != 200 || !strings.Contains(got.Body, `"changed":1`) {
		t.Fatalf("JSON import: %d %s", got.Status, got.Body)
	}
	for _, bad := range []struct{ csv, code string }{
		{"customer\nPC1\n", "device_field_import_no_id"},
		{"id\n", "device_field_import_empty"},
		{"id,note,Note\nPC1,a,b\n", "device_field_import_column_twice"},
		{"id,note\nPC1,\"open\n", "device_field_import_bad_csv"},
	} {
		got := admin.Do("POST", "/api/device-fields/import?dry_run=true", bad.csv, "Content-Type", "text/csv")
		if got.Status != 400 || read(t, got).Code != bad.code {
			t.Errorf("%q: %d %s, want %s", bad.csv, got.Status, got.Body, bad.code)
		}
	}
	big := "id,note\n" + strings.Repeat("PC1,"+strings.Repeat("x", 100)+"\n", 21000)
	got = admin.Do("POST", "/api/device-fields/import?dry_run=true", big, "Content-Type", "text/csv")
	if a := read(t, got); got.Status != 413 || a.Code != "device_field_import_too_large" || a.Error != "The file is larger than 2 MB." || a.Count != 0 {
		t.Errorf("a file over the limit: %d %.200s", got.Status, got.Body)
	}
}

// otherDayZone makes a zone whose date differs from UTC's right now the
// server's time zone, and returns it: Kiritimati (UTC+14) from 10:00 UTC
// on, Pago Pago (UTC-11) before.
func otherDayZone(t *testing.T) *time.Location {
	t.Helper()
	name := "Pacific/Kiritimati"
	if time.Now().UTC().Hour() < 10 {
		name = "Pacific/Pago_Pago"
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(loc))
	return loc
}
