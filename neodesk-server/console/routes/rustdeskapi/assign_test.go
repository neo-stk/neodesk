package rustdeskapi_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Access tokens of the server admin and the global admin for the assign
// route (user ids of replay.Users).
const (
	serverAdminToken = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	globalAdminToken = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	assignDevice     = "123456789"
	assignDeviceGUID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
)

// notes is the server API of the test: it keeps the PATCH requests the
// console sends for a device's note.
type notes struct {
	mu   sync.Mutex
	seen []string
}

func (n *notes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	n.mu.Lock()
	n.seen = append(n.seen, r.Method+" "+r.URL.Path+" "+string(body))
	n.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"`+assignDevice+`","status":"updated"}`)
}

func (n *notes) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.seen
	n.seen = nil
	return out
}

// strategyOfDevice is the strategy assigned to the test's device, "" for
// none.
func strategyOfDevice(t *testing.T, db *store.DB) string {
	t.Helper()
	var guid string
	err := db.QueryRow(context.Background(), `SELECT strategy_guid FROM strategy_assignments WHERE target_type = 'peer' AND target_key = ?`, assignDeviceGUID).Scan(&guid)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the assignment: %v", err)
	}
	return guid
}

// POST /api/devices/{id}/assign answers on the console's own client API
// (RUSTDESK_API_PROXY=false) as on the server API: the device by its ID
// or GUID, a strategy by its name or GUID or none, a note, and only for
// super admins, the legacy admin and global admins.
func TestDeviceAssignLikeTheServerAPI(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := &notes{}
		w := replay.NewWorldWithAPI(t, db, nil, nil, api)
		tokenFor(w, db, 6, viewerToken)
		tokenFor(w, db, 1, adminToken)
		tokenFor(w, db, 3, serverAdminToken)
		tokenFor(w, db, 4, globalAdminToken)
		mustExec(t, db, `CREATE TABLE peers (id TEXT PRIMARY KEY, uuid TEXT, guid TEXT)`)
		mustExec(t, db, `INSERT INTO peers (id, uuid, guid) VALUES (?, '', ?)`, assignDevice, assignDeviceGUID)
		frontDesk := createStrategy(t, w, `{"name":"Front desk"}`)
		backOffice := createStrategy(t, w, `{"name":"Back office"}`)

		assign := func(token, ref, body string) replay.Answer {
			return w.Do(replay.Request{Method: "POST", Path: "/api/devices/" + ref + "/assign", Headers: bearer(token), Body: replay.Text(body)})
		}
		ok := func(name string, got replay.Answer) {
			t.Helper()
			if got.Status != http.StatusOK || got.Body != `{"status":"ok"}` {
				t.Fatalf("%s: %d %s", name, got.Status, got.Body)
			}
		}

		ok("a strategy by name", assign(adminToken, assignDevice, `{"type":"strategy_name","value":"Front desk"}`))
		if got := strategyOfDevice(t, db); got != frontDesk {
			t.Errorf("strategy after assigning by name = %q, want %q", got, frontDesk)
		}
		ok("a strategy by GUID, to the device's GUID", assign(globalAdminToken, assignDeviceGUID, `{"type":"strategy_name","value":"`+backOffice+`"}`))
		if got := strategyOfDevice(t, db); got != backOffice {
			t.Errorf("strategy after assigning by GUID = %q, want %q", got, backOffice)
		}
		if got := assign(adminToken, assignDevice, `{"type":"strategy_name","value":"Nobody's"}`); got.Status != http.StatusBadRequest || got.Body != `{"error":"strategy not found"}` {
			t.Errorf("an unknown strategy: %d %s", got.Status, got.Body)
		}
		if got := strategyOfDevice(t, db); got != backOffice {
			t.Errorf("an unknown strategy changed the assignment to %q", got)
		}
		ok("no strategy", assign(adminToken, assignDevice, `{"type":"strategy_name","value":" "}`))
		if got := strategyOfDevice(t, db); got != "" {
			t.Errorf("strategy after taking it away = %q", got)
		}

		api.take()
		ok("a note", assign(adminToken, assignDevice, `{"type":"note","value":"  front desk  "}`))
		if got := api.take(); len(got) != 1 || got[0] != `PATCH /api/peers/`+assignDevice+` {"note":"front desk"}` {
			t.Errorf("the server API got %q, want the note", got)
		}

		for _, c := range []struct {
			name, token, ref, body string
			status                 int
			answer                 string
		}{
			{"an unknown device", adminToken, "987654321", `{"type":"note","value":"x"}`, http.StatusNotFound, `{"error":"device not found"}`},
			{"an unknown type", adminToken, assignDevice, `{"type":"user_name","value":"x"}`, http.StatusBadRequest, `{"error":"unsupported assign type"}`},
			{"a server admin", serverAdminToken, assignDevice, `{"type":"note","value":"x"}`, http.StatusForbidden, `{"error":"Insufficient permissions"}`},
			{"a viewer", viewerToken, assignDevice, `{"type":"note","value":"x"}`, http.StatusForbidden, `{"error":"Insufficient permissions"}`},
			{"no valid token", "contract-no-such-token", assignDevice, `{"type":"note","value":"x"}`, http.StatusUnauthorized, ""},
		} {
			got := assign(c.token, c.ref, c.body)
			if got.Status != c.status || (c.answer != "" && got.Body != c.answer) {
				t.Errorf("%s: %d %s, want %d %s", c.name, got.Status, got.Body, c.status, c.answer)
			}
		}
		if got := api.take(); len(got) != 0 {
			t.Errorf("a refused request reached the server API: %q", got)
		}
	})
}
