package api

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
)

// TestListsAndDecisionsKeepToTheScope: the lists of devices, connections and
// recordings leave out what the caller doesn't see, and a decision about how a
// device gets in is for callers that see it. A computer that waits belongs to
// nobody. PEERAAA1 is outside the scope of the operators (scopedFixture).
func TestListsAndDecisionsKeepToTheScope(t *testing.T) {
	srv := scopedFixture(t)
	t.Chdir(t.TempDir())
	srv.cfg.DBPath = filepath.Join(t.TempDir(), "db.sqlite3")
	gw, err := meshcentral.NewGateway(srv.cfg, srv.db, srv.peers, srv.eventBus, "test-jwt-secret-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	srv.SetMeshGateway(gw)
	folder := filepath.Join(srv.meshDataDir(), "mesh-recordings")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	const closed, open, lost = "PEERAAA1_desktop_20261224-010101_aaaaaaaa.mcrec", "PEERBBB2_desktop_20261224-010101_bbbbbbbb.mcrec", "GONE_desktop_20261224-010101_cccccccc.mcrec"
	for _, name := range []string{closed, open, lost} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("content of "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mgmtHub.mu.Lock()
	for _, id := range []string{"PEERAAA1", "PEERBBB2"} {
		mgmtHub.sessions[id] = &ndMgmtSession{}
	}
	mgmtHub.mu.Unlock()
	t.Cleanup(func() {
		mgmtHub.mu.Lock()
		defer mgmtHub.mu.Unlock()
		delete(mgmtHub.sessions, "PEERAAA1")
		delete(mgmtHub.sessions, "PEERBBB2")
	})
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermEnrollmentApprove, true); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.CreateUser(&db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}

	type caller func(method, path, body string) (int, string)
	as := func(id Identity) caller {
		return func(method, path, body string) (int, string) { return callAs(t, srv, id, method, path, body) }
	}
	account := as(Identity{Username: "rv_op", Role: auth.RoleOperator})
	admin := as(Identity{Username: "rv_admin", Role: auth.RoleGlobalAdmin})
	key := func(method, path, body string) (int, string) {
		return listenerCall(t, srv, method, path, body, map[string]string{"X-API-Key": testOperatorKey})
	}

	for _, c := range []struct {
		path string
		// what everybody gets, and what only the administrator does
		all, more []string
	}{
		{"/api/devices", []string{"PEERBBB2"}, []string{"PEERAAA1"}},
		{"/api/devices?id=PEERAAA1", nil, []string{"PEERAAA1"}},
		{"/api/nd/mgmt/connected", []string{"PEERBBB2"}, []string{"PEERAAA1"}},
		{"/api/mesh/recordings", []string{open}, []string{closed, lost}},
		{"/api/session/recordings", []string{open}, []string{closed, lost}},
		{"/api/peers/status/summary", nil, []string{`"total":2`}},
	} {
		for name, call := range map[string]caller{"account": account, "key": key, "admin": admin} {
			status, body := call(http.MethodGet, c.path, "")
			if status != http.StatusOK {
				t.Errorf("GET %s as %s: %d %s", c.path, name, status, body)
			}
			for _, want := range c.all {
				if !strings.Contains(body, want) {
					t.Errorf("GET %s as %s lacks %s: %s", c.path, name, want, body)
				}
			}
			for _, want := range c.more {
				if strings.Contains(body, want) != (name == "admin") {
					t.Errorf("GET %s as %s, %s: %s", c.path, name, want, body)
				}
			}
		}
	}

	// A script reads a list, also when there is nothing for the caller
	if _, body := account(http.MethodGet, "/api/devices?id=PEERAAA1", ""); !strings.Contains(body, `"data":[]`) {
		t.Errorf("no device for the caller: %s", body)
	}

	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/nd/mgmt/PEERAAA1/status", http.StatusForbidden},
		{"/api/nd/mgmt/PEERBBB2/status", http.StatusOK},
		{"/api/mesh/recordings/" + closed, http.StatusForbidden},
		{"/api/mesh/recordings/" + lost, http.StatusForbidden},
		{"/api/mesh/recordings/" + open, http.StatusOK},
	} {
		for name, call := range map[string]caller{"account": account, "key": key, "admin": admin} {
			want := c.want
			if name == "admin" {
				want = http.StatusOK
			}
			if status, body := call(http.MethodGet, c.path, ""); status != want {
				t.Errorf("GET %s as %s: %d %s, want %d", c.path, name, status, body, want)
			}
		}
	}

	for name, call := range map[string]caller{"account": account, "key": key, "admin": admin} {
		for _, verb := range []string{"reject", "clear-rejection", "approve"} {
			for id, want := range map[string]int{"PEERAAA1": http.StatusForbidden, "PEERBBB2": http.StatusOK, "NEW" + name: http.StatusOK} {
				if name == "admin" {
					want = http.StatusOK
				}
				if verb == "approve" {
					seedPendingEnrollment(t, srv.db, id)
				} else {
					seedPendingEnrollment(t, srv.db, id)
					if err := srv.db.SetConfig(rejectedDevicePrefix+id, `{"rejected":true,"audit_peer":false}`); verb == "clear-rejection" && err != nil {
						t.Fatal(err)
					}
				}
				if status, body := call(http.MethodPost, "/api/enrollment/"+verb+"/"+id, `{}`); status != want {
					t.Errorf("%s %s as %s: %d %s, want %d", verb, id, name, status, body, want)
				}
			}
		}
	}
}

// unreadableACL fails one of the reads that say who sees what.
type unreadableACL struct {
	*mockPanelACLStore
	fails string
}

var errUnreadable = errors.New("unreadable")

func (m unreadableACL) ListPanelDeviceGroups() ([]db.PanelDeviceGroup, error) {
	if m.fails == "groups" {
		return nil, errUnreadable
	}
	return m.mockPanelACLStore.ListPanelDeviceGroups()
}

func (m unreadableACL) ListDeviceGroupMemberPeerIDs(id int64) ([]string, error) {
	if m.fails == "members" {
		return nil, errUnreadable
	}
	return m.mockPanelACLStore.ListDeviceGroupMemberPeerIDs(id)
}

func (m unreadableACL) ListFolders() ([]db.PanelFolder, error) {
	if m.fails == "folders" {
		return nil, errUnreadable
	}
	return []db.PanelFolder{{ID: 1, Name: "Lab"}}, nil
}

func (m unreadableACL) ListFolderAssignments() (map[string]int64, error) {
	if m.fails == "assignments" {
		return nil, errUnreadable
	}
	return m.mockPanelACLStore.ListFolderAssignments()
}

func (m unreadableACL) FolderGroupAccess(id int64) ([]string, []string, error) {
	if m.fails == "access" {
		return nil, nil, errUnreadable
	}
	return m.mockPanelACLStore.FolderGroupAccess(id)
}

// TestAScopeThatCannotBeReadShowsNothing: when the server can't read who sees
// which device, a limited caller gets none, and an administrator, whose scope
// isn't read, goes on.
func TestAScopeThatCannotBeReadShowsNothing(t *testing.T) {
	srv := scopedFixture(t)
	acl := srv.panelStore.(*mockPanelACLStore)
	for _, read := range []string{"groups", "members", "folders", "assignments", "access"} {
		srv.SetPanelStore(unreadableACL{acl, read})
		for _, path := range []string{"/api/peers", "/api/peers/PEERAAA1", "/api/devices"} {
			status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": testOperatorKey})
			if status != http.StatusInternalServerError || strings.Contains(body, "host-a") {
				t.Errorf("GET %s without the %s: %d %s", path, read, status, body)
			}
			for _, role := range []string{auth.RoleSuperAdmin, auth.RoleGlobalAdmin, auth.RoleServerAdmin} {
				if status, body := callAs(t, srv, Identity{Username: "rv_admin", Role: role}, http.MethodGet, path, ""); status != http.StatusOK {
					t.Errorf("GET %s as %s without the %s: %d %s", path, role, read, status, body)
				}
			}
		}
	}
}

// TestVisibleDevicesFollowTheScope: /control.ashx of the MeshCentral gateway
// gets the same limits as the device routes.
func TestVisibleDevicesFollowTheScope(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.CreateUser(&db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	ids := []string{"PEERAAA1", "PEERBBB2", "GONE"}
	visible, err := srv.VisibleDevices("rv_op", auth.RoleOperator, ids)
	if err != nil || len(visible) != 1 || !visible["PEERBBB2"] {
		t.Errorf("limited operator sees %v (%v), want PEERBBB2 only", visible, err)
	}
	if visible, err := srv.VisibleDevices("rv_admin", auth.RoleGlobalAdmin, ids); err != nil || visible != nil {
		t.Errorf("global admin sees %v (%v), want all (nil)", visible, err)
	}
}
