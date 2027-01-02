package tokens_test

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// presetWorld is a console with a made-up API server that keeps token 9
// of Acme, and four fields: customer (the server's), price (restricted),
// acme_site (Acme's) and globex_room (Globex's). The operator may manage
// tokens here.
func presetWorld(t *testing.T) (*routetest.World, *routetest.API) {
	t.Helper()
	api := routetest.NewAPI()
	api.On("POST /api/tokens", 201, `{"id":9,"token":"t","name":"x","org_id":"acme"}`)
	api.On("GET /api/tokens/9", 200, `{"id":9,"name":"x","org_id":"acme"}`)
	api.On("PUT /api/tokens/9", 200, `{"id":9,"name":"x"}`)
	api.OnText("PUT /api/tokens/8", 404, "Token not found\n")
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{
		DB: db, API: api,
		Roles:  routetest.Overrides{"operator": {"enrollment.manage": true}},
		Config: func(cfg *config.Config) { cfg.LangDir = filepath.Join("..", "..", "static", "files", "lang") },
	})
	if _, err := db.Exec(context.Background(), `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`); err != nil {
		t.Fatal(err)
	}
	// The operator is a member of Acme, whose tokens it manages
	if _, err := db.Exec(context.Background(), `INSERT INTO org_users (id, org_id, username, password_hash, server_user_id) VALUES ('m', 'acme', 'operator', 'x', ?)`, routetest.RoleIDs["operator"]); err != nil {
		t.Fatal(err)
	}
	admin := w.As("super_admin")
	for _, body := range []string{
		`{"key":"customer","label":"Customer","type":"text"}`,
		`{"key":"price","label":"Contract price","type":"number","restricted":true}`,
		`{"key":"acme_site","label":"Acme site","type":"text","org_id":"acme"}`,
		`{"key":"globex_room","label":"Room","type":"text","org_id":"globex"}`,
	} {
		if got := admin.Do("POST", "/api/device-fields", body); got.Status != 201 {
			t.Fatalf("create field %s: %d %s", body, got.Status, got.Body)
		}
	}
	return w, api
}

// presetRows reads the stored presets as "token key value" lines.
func presetRows(t *testing.T, w *routetest.World) []string {
	t.Helper()
	rows, err := w.DB.Query(context.Background(), `SELECT p.token_id, d.field_key, p.value FROM device_field_presets p JOIN device_field_defs d ON d.id = p.field_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var token, key, value string
		if err := rows.Scan(&token, &key, &value); err != nil {
			t.Fatal(err)
		}
		out = append(out, token+" "+key+" "+value)
	}
	sort.Strings(out)
	return out
}

// Presets are checked before the token is made or changed and stored
// after: a value that doesn't fit, a key the account doesn't see, another
// organization's field and an account without device.fields_edit are
// refused without a call to the API server.
func TestTokenPresetsAreCheckedAndStored(t *testing.T) {
	w, api := presetWorld(t)
	global := w.As("global_admin")

	for _, c := range []struct {
		role, body, code string
		status           int
	}{
		{"global_admin", `{"name":"x","org_id":"acme","field_presets":{"price":"abc"}}`, "device_field_value_misfit", 400},
		{"global_admin", `{"name":"x","org_id":"acme","field_presets":{"customer":{"a":1}}}`, "device_field_value_misfit", 400},
		{"global_admin", `{"name":"x","org_id":"acme","field_presets":{"nosuch":"a"}}`, "device_field_unknown_field", 400},
		{"global_admin", `{"name":"x","org_id":"acme","field_presets":{"globex_room":"2.14"}}`, "device_field_preset_other_org", 400},
		{"global_admin", `{"name":"x","field_presets":{"acme_site":"Berlin"}}`, "device_field_preset_other_org", 400},
		{"operator", `{"name":"x","org_id":"acme","field_presets":{"price":4711}}`, "device_field_unknown_field", 400},
		{"server_admin", `{"name":"x","field_presets":{"customer":"Acme"}}`, "device_field_forbidden", 403},
	} {
		got := w.As(c.role).Do("POST", "/api/panel/tokens", c.body)
		if got.Status != c.status || !strings.Contains(got.Body, `"code":"`+c.code+`"`) {
			t.Errorf("%s %s: %d %s, want %d %s", c.role, c.body, got.Status, got.Body, c.status, c.code)
		}
	}
	if calls := api.Calls(); len(calls) != 0 {
		t.Fatalf("refused presets reached the API server: %v", calls)
	}
	if rows := presetRows(t, w); len(rows) != 0 {
		t.Fatalf("refused presets were stored: %v", rows)
	}
	// A token without presets needs no device.fields_edit
	if got := w.As("server_admin").Do("POST", "/api/panel/tokens", `{"name":"x"}`); got.Status != 200 {
		t.Fatalf("server admin makes a token without presets: %d %s", got.Status, got.Body)
	}
	api.Calls()

	got := global.Do("POST", "/api/panel/tokens", `{"name":"x","org_id":"acme","field_presets":{"customer":"Acme","price":4711,"acme_site":"Berlin"}}`)
	if got.Status != 200 || !strings.Contains(got.Body, `"token":"t"`) {
		t.Fatalf("create with presets: %d %s", got.Status, got.Body)
	}
	if rows := strings.Join(presetRows(t, w), ","); rows != "9 acme_site Berlin,9 customer Acme,9 price 4711" {
		t.Fatalf("stored presets: %s", rows)
	}

	// The operator doesn't see the restricted preset; changing presets
	// keeps it. The token's organization comes from the API server.
	operator := w.As("operator")
	read := operator.Do("GET", "/api/panel/tokens/9/field-presets", "")
	if read.Status != 200 || strings.Contains(read.Body, "price") || !strings.Contains(read.Body, `"customer":"Acme"`) {
		t.Fatalf("operator reads presets: %d %s", read.Status, read.Body)
	}
	if got := operator.Do("PUT", "/api/panel/tokens/9", `{"name":"x","field_presets":{"customer":"Acme Corp"}}`); got.Status != 200 {
		t.Fatalf("operator changes a preset: %d %s", got.Status, got.Body)
	}
	if rows := strings.Join(presetRows(t, w), ","); rows != "9 acme_site Berlin,9 customer Acme Corp,9 price 4711" {
		t.Fatalf("presets after the operator's change: %s", rows)
	}
	if got := global.Do("PUT", "/api/panel/tokens/9", `{"field_presets":{"acme_site":"Hamburg"}}`); got.Status != 200 {
		t.Fatalf("Acme's field on Acme's token: %d %s", got.Status, got.Body)
	}
	// A token the API server doesn't know: no presets stored
	if got := global.Do("PUT", "/api/panel/tokens/8", `{"org_id":"","field_presets":{"customer":"Nobody"}}`); got.Status != 404 {
		t.Fatalf("unknown token: %d %s", got.Status, got.Body)
	}
	if rows := strings.Join(presetRows(t, w), ","); strings.Contains(rows, "Nobody") {
		t.Fatalf("presets of an unknown token were stored: %s", rows)
	}
	// Moving the token to Globex takes Acme's preset away; null takes a
	// preset away
	if got := global.Do("PUT", "/api/panel/tokens/9", `{"org_id":"globex","field_presets":{"customer":null}}`); got.Status != 200 {
		t.Fatalf("move to Globex: %d %s", got.Status, got.Body)
	}
	if rows := strings.Join(presetRows(t, w), ","); rows != "9 price 4711" {
		t.Fatalf("presets after the move: %s", rows)
	}

	var audited []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "device_field_presets_changed|") {
			audited = append(audited, row)
			if strings.Contains(row, "4711") {
				t.Errorf("the audit log holds a restricted preset: %s", row)
			}
		}
	}
	if len(audited) != 4 {
		t.Fatalf("%d audit entries of presets, want 4: %v", len(audited), audited)
	}
}
