package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// The default group can't be removed: the server made it again with a new
// MeshID, so every .msh file already handed out named a group that was
// gone. A group ID that is empty or has spaces, which the hint rules out,
// is refused too (BUGS L384).
func TestMeshGroupsKeepTheDefaultAndRefuseBadIDs(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	// The gateway writes its agent certificate into the working directory
	t.Chdir(t.TempDir())
	gw, err := meshcentral.NewGateway(srv.cfg, database, peer.NewMap(), eventsModule.NewBus(), "test-jwt-secret-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	srv.SetMeshGateway(gw)
	status, body := asConsole(t, srv, http.MethodGet, "/api/mesh/groups", "")
	if status != http.StatusOK || !strings.Contains(body, `"id":"default"`) {
		t.Fatalf("groups: %d %s", status, body)
	}
	for _, c := range []struct{ body, want string }{
		{`{"groups":[{"id":"office","name":"Office"}]}`, "The default group can't be removed"},
		{`{"groups":[{"id":"default","name":"Default"},{"id":"","name":"Empty"}]}`, "Invalid group ID"},
		{`{"groups":[{"id":"default","name":"Default"},{"id":"lab group/ä?","name":"Lab"}]}`, "Invalid group ID"},
	} {
		status, body := asConsole(t, srv, http.MethodPost, "/api/mesh/groups", c.body)
		if status != http.StatusBadRequest || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s", c.body, status, body)
		}
	}
	before, err := srv.meshGw.DefaultMeshIDHex()
	if err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/mesh/groups", `{"groups":[{"id":"default","name":"Default"},{"id":"lab-2.x_y","name":"Lab"}]}`); status != http.StatusOK {
		t.Errorf("good groups: %d %s", status, body)
	}
	// saved again without its MeshID, the default keeps the one it has
	if after, err := srv.meshGw.DefaultMeshIDHex(); err != nil || after != before {
		t.Errorf("the default group's MeshID changed from %s to %s (%v)", before, after, err)
	}
}

// Saving the groups without the switches keeps them, and a change of what the
// person at a computer is asked for is in the audit log with before and after.
func TestMeshGroupsKeepAndLogWhatTheyAsk(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	t.Chdir(t.TempDir())
	gw, err := meshcentral.NewGateway(srv.cfg, database, peer.NewMap(), eventsModule.NewBus(), "test-jwt-secret-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	srv.SetMeshGateway(gw)
	log := audit.NewLogger("")
	srv.SetAuditLogger(log)
	post := func(path, body string) {
		t.Helper()
		if status, answer := asConsole(t, srv, http.MethodPost, path, body); status != http.StatusOK {
			t.Fatalf("%s %s: %d %s", path, body, status, answer)
		}
	}
	// last is the newest entry of an event, and how many there are
	last := func(event string) (string, int) {
		out, n := "", 0
		for _, e := range log.Recent(50) {
			if e.Details["event"] == event {
				if n == 0 {
					out = e.Target + ": " + e.Details["asked_before"] + " > " + e.Details["asked_after"]
				}
				n++
			}
		}
		return out, n
	}
	post("/api/mesh/groups", `{"groups":[{"id":"default","name":"Default","ask_desktop":true,"ask_files":true},{"id":"lab","name":"Lab"}]}`)
	if got, n := last("mesh_ask_changed"); got != "mesh_group:default: nothing > desktop, files" || n != 1 {
		t.Errorf("switches on: %d entries, %q", n, got)
	}
	post("/api/mesh/groups", `{"groups":[{"id":"default","name":"Renamed"},{"id":"lab","name":"Lab"}]}`)
	if asks, err := gw.ListGroups(); err != nil || !asks[0].Desktop || !asks[0].Files {
		t.Errorf("saved without the switches: %+v %v", asks, err)
	}
	if _, n := last("mesh_ask_changed"); n != 1 {
		t.Errorf("a new name made %d entries, want still 1", n)
	}
	post("/api/mesh/devices/Mpeer0001/group", `{"group_id":"default"}`)
	post("/api/mesh/devices/Mpeer0001/group", `{"group_id":"lab"}`)
	if got, n := last("mesh_group_moved"); got != "Mpeer0001: desktop, files > nothing" || n != 2 {
		t.Errorf("the move: %d entries, %q", n, got)
	}
}
