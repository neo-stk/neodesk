package api

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
	"github.com/neo-stk/neodesk/neodesk-server/metrics"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	"github.com/neo-stk/neodesk/neodesk-server/security"
)

var (
	fieldAdmin    = Identity{Username: "fields-admin", Role: auth.RoleSuperAdmin}
	fieldOperator = Identity{Username: "fields-operator", Role: auth.RoleOperator}
)

// fieldServer is an API server whose database the console set up too,
// with its device fields: customer (text) and price (restricted number).
// PEERAAA1 is Acme's at 500, PEERBBB2 Acme's at 50, PEERCCC3 Globex's.
func fieldServer(t *testing.T) (*Server, db.Database) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	database.Migrate()
	for _, p := range []*db.Peer{
		{ID: "PEERAAA1", Hostname: "host-a", OS: "Windows", Status: "OFFLINE"},
		{ID: "PEERBBB2", Hostname: "host-b", OS: "Linux", Status: "OFFLINE"},
		{ID: "PEERCCC3", Hostname: "host-c", OS: "macOS", Status: "OFFLINE"},
	} {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	sdb, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	ctx := context.Background()
	if err := sdb.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	fields := devicefields.New(sdb)
	text, number, yes := "text", "number", true
	customerKey, customerLabel, priceKey, priceLabel := "customer", "Customer", "price", "Contract price"
	customer, err := fields.Create(ctx, devicefields.Input{Key: &customerKey, Label: &customerLabel, Type: &text})
	if err != nil {
		t.Fatal(err)
	}
	price, err := fields.Create(ctx, devicefields.Input{Key: &priceKey, Label: &priceLabel, Type: &number, Restricted: &yes})
	if err != nil {
		t.Fatal(err)
	}
	var sets []devicefields.Set
	for _, v := range []struct {
		f      *devicefields.Field
		device string
		value  any
	}{
		{customer, "PEERAAA1", "Acme"}, {customer, "PEERBBB2", "Acme"}, {customer, "PEERCCC3", "Globex"},
		{price, "PEERAAA1", 500}, {price, "PEERBBB2", 50},
	} {
		p, err := v.f.Parse(v.value)
		if err != nil {
			t.Fatal(err)
		}
		sets = append(sets, devicefields.Set{Field: v.f, DeviceID: v.device, Value: p})
	}
	if _, err := fields.Write(ctx, sets, 0); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.APIPort = freePort(t)
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetBlocklist(security.NewBlocklist())
	auditLog := audit.NewLogger("")
	t.Cleanup(func() { auditLog.Close() })
	srv.SetAuditLogger(auditLog)
	srv.SetEventBus(eventsModule.NewBus())
	srv.SetMetrics(metrics.NewCollector())
	srv.SetDeviceFields(fields)
	return srv, database
}

func groupWithName(t *testing.T, srv *Server, id Identity, name string) (map[string]any, string) {
	t.Helper()
	status, body := callAs(t, srv, id, http.MethodGet, "/api/panel/device-groups", "")
	if status != http.StatusOK {
		t.Fatalf("list groups: %d %s", status, body)
	}
	for _, g := range decode(t, body)["groups"].([]any) {
		if group := g.(map[string]any); group["name"] == name {
			return group, body
		}
	}
	t.Fatalf("no group %q in %s", name, body)
	return nil, ""
}

// The API server stores field groups as field groups, checks their filter
// against the fields the caller sees, and lists each caller only the
// conditions it sees.
func TestFieldGroupsOnTheAPIServer(t *testing.T) {
	srv, database := fieldServer(t)
	big := `{"name":"Big","source_type":"field","field_filter":["price:min:100"]}`

	status, body := callAs(t, srv, fieldOperator, http.MethodPost, "/api/panel/device-groups", big)
	if status != http.StatusBadRequest || decode(t, body)["code"] != "device_field_unknown_field" {
		t.Fatalf("an operator makes a group by the restricted field: %d %s", status, body)
	}
	status, body = callAs(t, srv, fieldAdmin, http.MethodPost, "/api/panel/device-groups", big)
	if status != http.StatusCreated {
		t.Fatalf("the admin makes it: %d %s", status, body)
	}
	guid := decode(t, body)["guid"].(string)
	stored, err := database.GetDeviceGroup(guid)
	if err != nil || stored == nil || stored.SourceType != "field" || stored.TagFilter != "price:min:100" {
		t.Fatalf("stored %+v %v", stored, err)
	}

	group, list := groupWithName(t, srv, fieldOperator, "Big")
	if group["tag_filter"] != "" || group["field_filter_hidden_count"] != 1.0 || group["filter_locked"] != true || strings.Contains(list, "price") {
		t.Fatalf("the operator lists %v", group)
	}
	if group, _ := groupWithName(t, srv, fieldAdmin, "Big"); group["tag_filter"] != "price:min:100" || group["field_filter_hidden_count"] != nil {
		t.Fatalf("the admin lists %v", group)
	}

	// The operator renames it with the filter as shown; anything else is refused
	status, body = callAs(t, srv, fieldOperator, http.MethodPost, "/api/panel/device-groups", `{"guid":"`+guid+`","name":"Large","source_type":"field","field_filter":[]}`)
	if status != http.StatusOK || strings.Contains(body, "price") {
		t.Fatalf("the operator renames it: %d %s", status, body)
	}
	for _, change := range []string{
		`{"guid":"` + guid + `","name":"Large","source_type":"field","field_filter":["customer:eq:Acme"]}`,
		`{"guid":"` + guid + `","name":"Large","source_type":"manual"}`,
	} {
		if status, body := callAs(t, srv, fieldOperator, http.MethodPost, "/api/panel/device-groups", change); status != http.StatusForbidden || decode(t, body)["code"] != "device_field_group_filter_locked" {
			t.Fatalf("%s: %d %s", change, status, body)
		}
	}
	if stored, _ := database.GetDeviceGroup(guid); stored.Name != "Large" || stored.SourceType != "field" || stored.TagFilter != "price:min:100" {
		t.Fatalf("after the operator: %+v", stored)
	}
}
