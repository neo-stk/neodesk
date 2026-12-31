package registration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/registration"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// peersAPI is an API server that has the device NEW once it appeared and
// the device OLD always, and refuses the writes while broken is set.
func peersAPI(appeared, broken *atomic.Bool, newDevice string) *routetest.API {
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		path, _, _ := strings.Cut(c.Target, "?")
		switch {
		case c.Method != http.MethodGet && broken.Load():
			return routetest.Reply{Status: http.StatusInternalServerError, Body: `{"error":"database is locked"}`}
		case c.Method != http.MethodGet:
			return routetest.Reply{Status: http.StatusOK, Body: `{"status":"updated"}`}
		case path == "/api/peers", path == "/api/remote-targets":
			return routetest.Reply{Status: http.StatusOK, Body: `[]`}
		case path == "/api/peers/OLD":
			return routetest.Reply{Status: http.StatusOK, Body: `{"id":"OLD","display_name":"Before","tags":["old"]}`}
		case path == "/api/peers/NEW" && appeared.Load():
			return routetest.Reply{Status: http.StatusOK, Body: newDevice}
		}
		return routetest.Reply{Status: http.StatusNotFound, Body: `{"error":"not found"}`}
	}
	return api
}

// writes are the changes of devices among the calls.
func writes(api *routetest.API) string {
	var out []string
	for _, c := range api.Calls() {
		if strings.HasPrefix(c, "PATCH ") || strings.HasPrefix(c, "PUT ") {
			out = append(out, c)
		}
	}
	return strings.Join(out, "; ")
}

func pend(t *testing.T, db *store.DB, device string) {
	t.Helper()
	storetest.GoServerMigrate(t, db)
	for _, stmt := range []string{
		"INSERT INTO pending_registrations (id, device_id, status) VALUES (1, '" + device + "', 'pending')",
		"INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('dg-a', 'A', '', '', 'manual', '')",
	} {
		if _, err := db.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// connect gives the server the device NEW.
func connect(t *testing.T, db *store.DB, appeared *atomic.Bool) {
	t.Helper()
	if _, err := db.Exec(context.Background(), "INSERT INTO peers (id) VALUES ('NEW')"); err != nil {
		t.Fatal(err)
	}
	appeared.Store(true)
}

const approval = `{"display_name":"Kiosk","tags":"a, b","group_guids":["dg-a"]}`

// The name, tags and device groups of an approval reach a computer the
// server does not know yet: the groups at once, the name and the tags when
// it appears, also after a write that failed, and once.
func TestApprovalOfANewDeviceKeepsItsFields(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		var appeared, broken atomic.Bool
		api := peersAPI(&appeared, &broken, `{"id":"NEW","hostname":"pc"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		pend(t, db, "NEW")
		if got := w.As("admin").Do(http.MethodPut, "/api/registrations/1/approve", approval); got.Status != http.StatusOK {
			t.Fatalf("approve: %d %s", got.Status, got.Body)
		}
		ctx, d := context.Background(), w.Server.Deps()
		var members int
		if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM device_group_members WHERE peer_id = 'NEW'").Scan(&members); err != nil || members != 1 {
			t.Errorf("a member of %d groups, %v, want 1", members, err)
		}
		api.Calls()
		if err := registration.ApplyKept(ctx, d); err != nil {
			t.Errorf("before the device appeared: %v", err)
		}
		if calls := api.Calls(); len(calls) != 0 {
			t.Errorf("asked the API server before the device appeared: %q", calls)
		}
		connect(t, db, &appeared)
		broken.Store(true)
		if err := registration.ApplyKept(ctx, d); err == nil {
			t.Error("a failed write is no error")
		}
		broken.Store(false)
		api.Calls()
		if err := registration.ApplyKept(ctx, d); err != nil {
			t.Fatal(err)
		}
		got := writes(api)
		for _, want := range []string{`"display_name":"Kiosk"`, `"note":"Kiosk"`, `"tags":["a","b"]`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s not sent: %s", want, got)
			}
		}
		if err := registration.ApplyKept(ctx, d); err != nil {
			t.Fatal(err)
		}
		if again := writes(api); again != "" {
			t.Errorf("sent twice: %s", again)
		}
	})
}

// What somebody gave the device after it appeared stays.
func TestKeptFieldsLeaveWhatTheDeviceGotSince(t *testing.T) {
	var appeared, broken atomic.Bool
	api := peersAPI(&appeared, &broken, `{"id":"NEW","display_name":"Reception","note":"by hand","tags":["mine"]}`)
	db := storetest.Migrated(t)
	w := routetest.New(t, routetest.Options{DB: db, API: api})
	pend(t, db, "NEW")
	if got := w.As("admin").Do(http.MethodPut, "/api/registrations/1/approve", approval); got.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", got.Status, got.Body)
	}
	connect(t, db, &appeared)
	api.Calls()
	if err := registration.ApplyKept(context.Background(), w.Server.Deps()); err != nil {
		t.Fatal(err)
	}
	if got := writes(api); got != "" {
		t.Errorf("written over: %s", got)
	}
}

// An approval says when the name and the tags of a device the server knows
// could not be saved.
func TestApprovalSaysWhenTheNameFailed(t *testing.T) {
	var appeared, broken atomic.Bool
	broken.Store(true)
	db := storetest.Migrated(t)
	w := routetest.New(t, routetest.Options{DB: db, API: peersAPI(&appeared, &broken, "")})
	pend(t, db, "OLD")
	got := w.As("admin").Do(http.MethodPut, "/api/registrations/1/approve", `{"display_name":"Kiosk","tags":"a","confirm_existing_device":true}`)
	if got.Status != http.StatusInternalServerError || !strings.Contains(got.Body, "Approved, but the name and tags could not be assigned") {
		t.Errorf("approve: %d %s", got.Status, got.Body)
	}
}

// More than 100 device groups are refused before anything is approved.
func TestApprovalRefusesTooManyGroups(t *testing.T) {
	db := storetest.Migrated(t)
	w := routetest.New(t, routetest.Options{DB: db})
	pend(t, db, "NEW")
	guids := make([]string, 101)
	for i := range guids {
		guids[i] = fmt.Sprintf(`"g%d"`, i)
	}
	body := `{"group_guids":[` + strings.Join(guids, ",") + `]}`
	admin := w.As("admin")
	for target, method := range map[string]string{"/api/registrations/1/approve": http.MethodPut, "/api/enrollment/approve/NEW": http.MethodPost} {
		if got := admin.Do(method, target, body); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "Invalid group_guids") {
			t.Errorf("%s: %d %s", target, got.Status, got.Body)
		}
	}
	if rows := w.AuditRows(); len(rows) != 0 {
		t.Errorf("audit %q", rows)
	}
}

// A device is in one manual group at most: an approval that names two is
// refused with the reason before anything is approved. One manual group beside
// a tag group and a guid nobody has is one choice.
func TestApprovalTakesOneManualGroup(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		ctx := context.Background()
		pend(t, db, "NEW")
		if _, err := db.Exec(ctx, "INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('dg-b', 'B', '', '', 'manual', ''), ('dg-c', 'C', '', '', 'manual', ''), ('dg-tag', 'Tag', '', '', 'tag', 'x')"); err != nil {
			t.Fatal(err)
		}
		members := func() (n int) {
			if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM device_group_members WHERE peer_id = 'NEW'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		admin := w.As("admin")
		for target, method := range map[string]string{"/api/registrations/1/approve": http.MethodPut, "/api/enrollment/approve/NEW": http.MethodPost} {
			got := admin.Do(method, target, `{"group_guids":["dg-b","dg-c"]}`)
			if got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "only one group") {
				t.Errorf("%s with two groups: %d %s", target, got.Status, got.Body)
			}
		}
		var status string
		if err := db.QueryRow(ctx, "SELECT status FROM pending_registrations WHERE id = 1").Scan(&status); err != nil || status != "pending" || members() != 0 || len(w.AuditRows()) != 0 {
			t.Errorf("after the refusals: %q (%v), in %d groups, audit %q", status, err, members(), w.AuditRows())
		}
		if got := admin.Do(http.MethodPut, "/api/registrations/1/approve", `{"group_guids":["dg-b","dg-tag","nobody","dg-b"]}`); got.Status != http.StatusOK || members() != 1 {
			t.Errorf("one manual group: %d %s, in %d groups", got.Status, got.Body, members())
		}
	})
}
