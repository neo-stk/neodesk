package maintenance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// fakeAPI stands in for the API server: devices D1 to D4, D1 and D2 in
// the group "lab", and the fleet tasks' resolution of targets.
var fakeAPI = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/peers":
		_, _ = w.Write([]byte(`[{"id":"D1"},{"id":"D2"},{"id":"D3"},{"id":"D4"}]`))
	case r.Method == http.MethodPost && r.URL.Path == "/api/fleet/targets/resolve":
		var body struct {
			Targets string `json:"targets"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var devices, unknown []string
		for _, token := range strings.Split(body.Targets, "\n") {
			switch token {
			case "D1", "D2", "D3", "D4":
				devices = append(devices, token)
			case "group:lab":
				devices = append(devices, "D1", "D2")
			default:
				unknown = append(unknown, token)
			}
		}
		if len(unknown) > 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "Unknown devices or groups", "code": "unknown_targets", "names": unknown})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "devices": devices})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
})

func newWorld(t *testing.T, db *store.DB) *replay.World {
	t.Helper()
	restricted := func(cfg *config.Config) { cfg.DeviceScopeDefault = "restricted" }
	w := replay.NewWorldWithAPI(t, db, restricted, replay.RoleOverrides{
		"operator": {"org.manage_devices": true, "device.view": true},
	}, fakeAPI)
	// The operator sees D1 alone
	if _, err := db.Exec(context.Background(), "INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')", replay.Users["operator"].ID); err != nil {
		t.Fatal(err)
	}
	return w
}

func send(w *replay.World, role, method, path, body string) replay.Answer {
	req := replay.Request{Role: role, Method: method, Path: path}
	if body != "" {
		req.Body = replay.Text(body)
	}
	return w.Do(req)
}

func windowIDs(t *testing.T, body string) []string {
	t.Helper()
	var out struct {
		Data struct {
			Windows []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"windows"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	var names []string
	for _, w := range out.Data.Windows {
		names = append(names, w.Name)
	}
	return names
}

func createdID(t *testing.T, body string) string {
	t.Helper()
	var out struct {
		Data struct {
			Window struct {
				ID string `json:"id"`
			} `json:"window"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Data.Window.ID == "" {
		t.Fatalf("no window in %s", body)
	}
	return out.Data.Window.ID
}

// An account that sees only some devices can't make a window that covers
// others, also not through a group or the whole server, and doesn't see
// the windows of devices it can't see.
func TestWindowsStayInsideTheDeviceScope(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		window := func(name, scope string) string {
			return `{"name":"` + name + `","scope":"` + scope + `","minutes":60}`
		}
		if got := send(w, "operator", "POST", "/api/maintenance/windows", window("Mine", "D1")); got.Status != 201 {
			t.Fatalf("the operator's window for D1: %d %s", got.Status, got.Body)
		}
		for _, c := range []struct{ scope, code string }{
			{"D2", "maintenance_scope"},
			{"D1, D3", "maintenance_scope"},
			{"group:lab", "maintenance_scope"},
			{"all", "maintenance_whole_server"},
		} {
			got := send(w, "operator", "POST", "/api/maintenance/windows", window("Too wide", c.scope))
			if got.Status != 403 || !strings.Contains(got.Body, `"code":"`+c.code+`"`) {
				t.Errorf("the operator's window for %s: %d %s, want 403 %s", c.scope, got.Status, got.Body, c.code)
			}
		}
		got := send(w, "admin", "POST", "/api/maintenance/windows", window("Other office", "D2, D3"))
		if got.Status != 201 {
			t.Fatalf("the admin's window: %d %s", got.Status, got.Body)
		}
		other := createdID(t, got.Body)
		if got := send(w, "admin", "POST", "/api/maintenance/windows", window("Everything", "all")); got.Status != 201 {
			t.Fatalf("the admin's window for the whole server: %d %s", got.Status, got.Body)
		}

		if got := send(w, "operator", "GET", "/api/maintenance/windows", ""); got.Status != 200 || strings.Join(windowIDs(t, got.Body), ",") != "Mine" {
			t.Errorf("the operator's list: %d %s, want Mine alone", got.Status, got.Body)
		}
		if got := send(w, "admin", "GET", "/api/maintenance/windows", ""); len(windowIDs(t, got.Body)) != 3 {
			t.Errorf("the admin's list: %s, want three windows", got.Body)
		}
		for _, c := range []struct{ method, path, body string }{
			{"GET", "/api/maintenance/windows/" + other, ""},
			{"PATCH", "/api/maintenance/windows/" + other, `{"scope":"D1"}`},
			{"POST", "/api/maintenance/windows/" + other + "/end", "{}"},
			{"POST", "/api/maintenance/windows/" + other + "/extend", `{"minutes":30}`},
			{"DELETE", "/api/maintenance/windows/" + other, ""},
		} {
			if got := send(w, "operator", c.method, c.path, c.body); got.Status != 404 {
				t.Errorf("%s %s as the operator: %d %s, want 404", c.method, c.path, got.Status, got.Body)
			}
		}
		// The device list's icon: the operator learns about D1 only
		got = send(w, "operator", "GET", "/api/maintenance/devices", "")
		if got.Status != 200 || !strings.Contains(got.Body, `"D1":{`) || strings.Contains(got.Body, `"D2"`) {
			t.Errorf("the operator's held devices: %d %s", got.Status, got.Body)
		}
		if got := send(w, "operator", "POST", "/api/maintenance/windows", window("Typo", "D9")); got.Status != 400 || !strings.Contains(got.Body, "maintenance_unknown_targets") {
			t.Errorf("an unknown device: %d %s", got.Status, got.Body)
		}
		if got := send(w, "viewer", "POST", "/api/maintenance/windows", window("Viewer", "D1")); got.Status != 403 {
			t.Errorf("a viewer makes a window: %d %s", got.Status, got.Body)
		}
	})
}

// The device list's icon and the device page's banner name the window
// that holds the device's alerts: of several, the one created first, as
// the alert engine picks it (maintenance.Service.HoldFor).
func TestHeldDevicesNameTheWindowThatHolds(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		create := func(name, scope string) string {
			got := send(w, "admin", "POST", "/api/maintenance/windows", `{"name":"`+name+`","scope":"`+scope+`","minutes":60}`)
			if got.Status != 201 {
				t.Fatalf("create %s: %d %s", name, got.Status, got.Body)
			}
			time.Sleep(5 * time.Millisecond) // each window its own creation time
			return createdID(t, got.Body)
		}
		lab := create("Lab", "group:lab")
		create("Reboot D1", "D1")
		everything := create("Everything", "all")
		create("Reboot D3", "D3")

		got := send(w, "admin", "GET", "/api/maintenance/devices", "")
		var out struct {
			Data struct {
				Devices map[string]struct {
					WindowID string `json:"window_id"`
				} `json:"devices"`
				All *struct {
					WindowID string `json:"window_id"`
				} `json:"all"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &out); err != nil {
			t.Fatalf("%s: %v", got.Body, err)
		}
		if d := out.Data.Devices["D1"]; d.WindowID != lab {
			t.Errorf("D1 is held by Lab, made first: %s", got.Body)
		}
		if d := out.Data.Devices["D2"]; d.WindowID != lab {
			t.Errorf("D2 is held by Lab: %s", got.Body)
		}
		// D3's own window came after the one for the whole server, which holds it
		if d, ok := out.Data.Devices["D3"]; ok && d.WindowID != everything {
			t.Errorf("D3 is held by Everything, made before Reboot D3: %s", got.Body)
		}
		if out.Data.All == nil || out.Data.All.WindowID != everything {
			t.Errorf("all: %s", got.Body)
		}
	})
}

// The held devices say whether the account may end or extend the window,
// so the device list and the device page offer End and Extend to accounts
// with Manage devices that can't open the Automation page: only for
// windows whose devices the account all sees, End only while the run is
// on, Extend not for a fleet task's open window.
func TestHeldDevicesSayWhoMayEndAndExtend(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		create := func(role, name, scope string) string {
			got := send(w, role, "POST", "/api/maintenance/windows", `{"name":"`+name+`","scope":"`+scope+`","minutes":60,"grace_minutes":15}`)
			if got.Status != 201 {
				t.Fatalf("create %s: %d %s", name, got.Status, got.Body)
			}
			time.Sleep(5 * time.Millisecond)
			return createdID(t, got.Body)
		}
		type held struct {
			WindowID  string `json:"window_id"`
			Grace     bool   `json:"grace"`
			GraceMin  int    `json:"grace_minutes"`
			CanEnd    bool   `json:"can_end"`
			CanExtend bool   `json:"can_extend"`
		}
		read := func(role string) map[string]held {
			t.Helper()
			got := send(w, role, "GET", "/api/maintenance/devices", "")
			var out struct {
				Data struct {
					Devices map[string]held `json:"devices"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(got.Body), &out); err != nil || got.Status != 200 {
				t.Fatalf("held devices as %s: %d %s", role, got.Status, got.Body)
			}
			return out.Data.Devices
		}

		mine := create("operator", "Mine", "D1")
		if d := read("operator")["D1"]; d.WindowID != mine || !d.CanEnd || !d.CanExtend || d.GraceMin != 15 {
			t.Errorf("the operator's own window on D1: %+v, want End and Extend with 15 min grace", d)
		}
		// A viewer who sees D1 learns that it is held, without End or Extend
		if _, err := db.Exec(context.Background(), "INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')", replay.Users["viewer"].ID); err != nil {
			t.Fatal(err)
		}
		if d := read("viewer")["D1"]; d.WindowID != mine || d.CanEnd || d.CanExtend {
			t.Errorf("a viewer: %+v, want the window without End or Extend", d)
		}
		if d := read("admin")["D1"]; !d.CanEnd || !d.CanExtend {
			t.Errorf("the admin: %+v, want End and Extend", d)
		}

		// Ended: the grace time runs, Extend stays
		if got := send(w, "operator", "POST", "/api/maintenance/windows/"+mine+"/end", "{}"); got.Status != 200 {
			t.Fatalf("end: %d %s", got.Status, got.Body)
		}
		if d := read("operator")["D1"]; !d.Grace || d.CanEnd || !d.CanExtend {
			t.Errorf("in its grace time: %+v, want Extend alone", d)
		}
		if got := send(w, "operator", "DELETE", "/api/maintenance/windows/"+mine, ""); got.Status != 200 {
			t.Fatalf("delete: %d %s", got.Status, got.Body)
		}

		// A window that also covers a device the operator can't see: the
		// operator sees D1 held, but the routes answer 404, so no End
		create("admin", "Office", "D1, D2")
		if d := read("operator")["D1"]; d.WindowID == "" || d.CanEnd || d.CanExtend {
			t.Errorf("a window with devices outside the operator's scope: %+v, want neither End nor Extend", d)
		}
		if d := read("admin")["D2"]; !d.CanEnd || !d.CanExtend {
			t.Errorf("the same window for the admin: %+v, want End and Extend", d)
		}
	})
}

// Ending a running window early and extending it change its run, with an
// audit entry each.
func TestEndAndExtend(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		got := send(w, "admin", "POST", "/api/maintenance/windows", `{"name":"Reboots","scope":"D1","minutes":30,"grace_minutes":5}`)
		if got.Status != 201 {
			t.Fatalf("create: %d %s", got.Status, got.Body)
		}
		id := createdID(t, got.Body)
		if got := send(w, "admin", "POST", "/api/maintenance/windows/"+id+"/extend", `{"minutes":30}`); got.Status != 200 || !strings.Contains(got.Body, `"state":"running"`) {
			t.Fatalf("extend: %d %s", got.Status, got.Body)
		}
		if got := send(w, "admin", "POST", "/api/maintenance/windows/"+id+"/end", "{}"); got.Status != 200 || !strings.Contains(got.Body, `"state":"grace"`) {
			t.Fatalf("end: %d %s", got.Status, got.Body)
		}
		if got := send(w, "admin", "POST", "/api/maintenance/windows/"+id+"/end", "{}"); got.Status != 409 {
			t.Errorf("end again: %d %s", got.Status, got.Body)
		}
		actions := w.Rows("SELECT action FROM audit_log WHERE action LIKE 'maintenance_%' ORDER BY id", nil)
		for _, want := range []string{"maintenance_window_created", "maintenance_window_started", "maintenance_window_extended", "maintenance_window_ended_early", "maintenance_window_ended"} {
			if !strings.Contains(actions, `"`+want+`"`) {
				t.Errorf("audit %s, want %s", actions, want)
			}
		}
	})
}

// A window that runs once and is over before it is saved is refused: it
// would hold nothing and only announce an end. A window that ended can
// still be renamed with its end as it was.
func TestAWindowThatIsAlreadyOverIsRefused(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		now := time.Now()
		at := func(d time.Duration) string { return `"` + httpx.ISOTime(now.Add(d)) + `"` }
		past := `{"name":"Yesterday","scope":"D1","schedule":"once","starts_at":` + at(-3*time.Hour) + `,"ends_at":` + at(-2*time.Hour) + `}`
		if got := send(w, "admin", "POST", "/api/maintenance/windows", past); got.Status != 400 || !strings.Contains(got.Body, `"code":"maintenance_schedule"`) {
			t.Errorf("a window that ended two hours ago: %d %s, want 400 maintenance_schedule", got.Status, got.Body)
		}
		if actions := w.Rows("SELECT action FROM audit_log WHERE action LIKE 'maintenance_%'", nil); strings.Contains(actions, "maintenance_window") {
			t.Errorf("audit after the refusal: %s", actions)
		}
		running := `{"name":"Now","scope":"D1","schedule":"once","starts_at":` + at(-time.Hour) + `,"ends_at":` + at(time.Hour) + `}`
		got := send(w, "admin", "POST", "/api/maintenance/windows", running)
		if got.Status != 201 {
			t.Fatalf("a window that started an hour ago: %d %s", got.Status, got.Body)
		}
		id := createdID(t, got.Body)
		if got := send(w, "admin", "POST", "/api/maintenance/windows/"+id+"/end", "{}"); got.Status != 200 {
			t.Fatalf("end: %d %s", got.Status, got.Body)
		}
		got = send(w, "admin", "GET", "/api/maintenance/windows/"+id, "")
		var out struct {
			Data struct {
				Window struct {
					StartsAt string `json:"starts_at"`
					EndsAt   string `json:"ends_at"`
				} `json:"window"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &out); err != nil {
			t.Fatal(err)
		}
		rename := `{"name":"Now, renamed","schedule":"once","starts_at":"` + out.Data.Window.StartsAt +
			`","ends_at":"` + out.Data.Window.EndsAt + `"}`
		if got := send(w, "admin", "PATCH", "/api/maintenance/windows/"+id, rename); got.Status != 200 {
			t.Errorf("rename the ended window with its end as it was: %d %s", got.Status, got.Body)
		}
		moved := `{"ends_at":` + at(-30*time.Minute) + `}`
		if got := send(w, "admin", "PATCH", "/api/maintenance/windows/"+id, moved); got.Status != 400 {
			t.Errorf("move the end into the past: %d %s, want 400", got.Status, got.Body)
		}
	})
}

// A window's times are RFC 3339 with a zone; text without one is refused
// with a 400 that names the form, and an offset is read as the instant.
func TestWindowTimesTakeRFC3339(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		start := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		naive := `{"name":"Naive","scope":"D1","schedule":"once","starts_at":"` + start.Format("2006-01-02 15:04:05") +
			`","ends_at":"` + start.Add(time.Hour).Format("2006-01-02 15:04:05") + `"}`
		if got := send(w, "admin", "POST", "/api/maintenance/windows", naive); got.Status != 400 || !strings.Contains(got.Body, "RFC 3339") {
			t.Errorf("times without a zone: %d %s, want 400 naming RFC 3339", got.Status, got.Body)
		}
		berlin := time.FixedZone("CET", 3600)
		offset := `{"name":"Offset","scope":"D1","schedule":"once","starts_at":"` + start.In(berlin).Format(time.RFC3339) +
			`","ends_at":"` + start.Add(time.Hour).In(berlin).Format(time.RFC3339) + `"}`
		got := send(w, "admin", "POST", "/api/maintenance/windows", offset)
		if got.Status != 201 {
			t.Fatalf("times with an offset: %d %s", got.Status, got.Body)
		}
		got = send(w, "admin", "GET", "/api/maintenance/windows/"+createdID(t, got.Body), "")
		if want := `"starts_at":"` + httpx.ISOTime(start) + `"`; !strings.Contains(got.Body, want) {
			t.Errorf("the window answers %s, want %s", got.Body, want)
		}
	})
}

// "all" mixed with devices or groups is refused with 400, on a new window
// and on a change, instead of failing when the devices are read.
func TestAllMixedWithDevicesIsRefused(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		for _, scope := range []string{"all, D1", `D1\nALL`, "group:lab all"} {
			got := send(w, "admin", "POST", "/api/maintenance/windows", `{"name":"Mixed","scope":"`+scope+`","minutes":30}`)
			if got.Status != 400 || !strings.Contains(got.Body, `"code":"maintenance_scope_all"`) {
				t.Errorf("scope %q: %d %s, want 400 maintenance_scope_all", scope, got.Status, got.Body)
			}
		}
		got := send(w, "admin", "POST", "/api/maintenance/windows", `{"name":"One","scope":"D1","minutes":30}`)
		if got.Status != 201 {
			t.Fatalf("create: %d %s", got.Status, got.Body)
		}
		id := createdID(t, got.Body)
		if got := send(w, "admin", "PATCH", "/api/maintenance/windows/"+id, `{"devices":["D1","all"]}`); got.Status != 400 || !strings.Contains(got.Body, `"code":"maintenance_scope_all"`) {
			t.Errorf("change to D1 and all: %d %s, want 400 maintenance_scope_all", got.Status, got.Body)
		}
	})
}

// A refused window says what is wrong: the day that is no weekday, the
// member of the wrong type; only a body that is no JSON object says so.
func TestRefusalsNameWhatIsWrong(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		for _, c := range []struct{ body, want string }{
			{`{"name":"x","scope":"D1","schedule":"weekly","days":["mon","xyz"],"start_time":"22:00","duration_minutes":60}`,
				`{"success":false,"error":"\"xyz\" is no day of the week","code":"maintenance_schedule"}`},
			{`{"name":"x","scope":"D1","minutes":1.5}`,
				`{"success":false,"error":"The member minutes has the wrong type","code":"maintenance_body"}`},
			{`{"name":"x","scope":["D1"],"minutes":5}`,
				`{"success":false,"error":"The member scope has the wrong type","code":"maintenance_body"}`},
			{`[1,2]`, `{"success":false,"error":"The request needs a JSON object","code":"maintenance_body"}`},
		} {
			if got := send(w, "admin", "POST", "/api/maintenance/windows", c.body); got.Status != 400 || got.Body != c.want {
				t.Errorf("%s: %d %s, want 400 %s", c.body, got.Status, got.Body, c.want)
			}
		}
	})
}

// TestWindowRefusesTheOldMinuteNames: a window that sends its length or
// grace time as duration_min or grace_min is refused with a message that
// names the new member, instead of getting the defaults.
func TestWindowRefusesTheOldMinuteNames(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		for old, now := range map[string]string{"duration_min": "duration_minutes", "grace_min": "grace_minutes"} {
			body := `{"name":"Old","scope":"D1","schedule":"weekly","days":["sat"],"start_time":"22:00","duration_minutes":60,"` + old + `":30}`
			if got := send(w, "admin", "POST", "/api/maintenance/windows", body); got.Status != 400 || !strings.Contains(got.Body, now) {
				t.Errorf("%s: %d %s, want 400 naming %s", old, got.Status, got.Body, now)
			}
		}
	})
}
