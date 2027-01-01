package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestAddressBookKeepsToPermissionsAndScope: saving an address book writes
// tags only onto devices in the caller's scope and only while its role
// holds device.edit as overrides decide it; reading one fills in the
// organization's stored passwords only for a caller with device.connect;
// the RustDesk device list follows an override that takes device.view away
// (RV185).
func TestAddressBookKeepsToPermissionsAndScope(t *testing.T) {
	srv := scopedFixture(t)
	database := srv.db
	key := map[string]string{"X-API-Key": testOperatorKey}
	tags := func(id string) string {
		t.Helper()
		p, err := database.GetPeer(id)
		if err != nil || p == nil {
			t.Fatalf("GetPeer %s: %v", id, err)
		}
		return p.Tags
	}

	ab := `{"data":"{\"tags\":[\"synced\"],\"peers\":[{\"id\":\"PEERAAA1\",\"tags\":[\"synced\"]},{\"id\":\"PEERBBB2\",\"tags\":[\"synced\"]}]}"}`
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/ab", ab, key); status != http.StatusOK {
		t.Fatalf("POST /api/ab: %d %s", status, body)
	}
	if got := tags("PEERAAA1"); got != "rv" {
		t.Errorf("tags of the device outside the scope: %q, want rv", got)
	}
	if got := tags("PEERBBB2"); got != "synced" {
		t.Errorf("tags of the device in the scope: %q, want synced", got)
	}

	if status, body := listenerCall(t, srv, http.MethodPost, "/api/peers/list", "", key); status != http.StatusOK || !strings.Contains(body, "PEERBBB2") {
		t.Fatalf("POST /api/peers/list: %d %s, want PEERBBB2 listed", status, body)
	}
	for _, perm := range []string{auth.PermDeviceEdit, auth.PermDeviceView} {
		if err := database.SetRolePermission(auth.RoleOperator, perm, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.UpdatePeerTags("PEERBBB2", "rv"); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/ab", ab, key); status != http.StatusOK {
		t.Fatalf("POST /api/ab without device.edit: %d %s", status, body)
	}
	if got := tags("PEERBBB2"); got != "rv" {
		t.Errorf("tags after a save by a role whose device.edit was taken away: %q, want rv", got)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/peers/list", "", key); status != http.StatusOK || strings.Contains(body, "PEERBBB2") {
		t.Errorf("POST /api/peers/list without device.view: %d %s, want no devices", status, body)
	}
}

// TestAddressBookTagsLeaveRemovedDevicesAlone: a removed device keeps the
// tags it had, so it comes back with them when it is restored.
func TestAddressBookTagsLeaveRemovedDevicesAlone(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.DeletePeer("PEERAAA1"); err != nil {
		t.Fatal(err)
	}
	ab := `{"data":"{\"tags\":[\"synced\"],\"peers\":[{\"id\":\"PEERAAA1\",\"tags\":[\"synced\"]},{\"id\":\"PEERBBB2\",\"tags\":[\"synced\"]}]}"}`
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/ab", ab, map[string]string{"X-API-Key": testOperatorKey}); status != http.StatusOK {
		t.Fatalf("POST /api/ab: %d %s", status, body)
	}
	peers, err := srv.db.ListPeers(true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range peers {
		got[p.ID] = p.Tags
	}
	if got["PEERAAA1"] != "rv" || got["PEERBBB2"] != "synced" {
		t.Errorf("tags: %v, want rv on the removed PEERAAA1 and synced on PEERBBB2", got)
	}
}

// TestAddressBookPasswordsNeedConnect: the organization's stored connect
// password lands in GET /api/ab only for a member that holds device.connect
// (RV185).
func TestAddressBookPasswordsNeedConnect(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := srv.InitPeerCredentialVault("address-book-vault-test-secret-0123456789"); err != nil {
		t.Fatal(err)
	}
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []*db.User{
		{Username: "rv_view", PasswordHash: "hash", Role: auth.RoleViewer},
		{Username: "rv_op", PasswordHash: "hash", Role: auth.RoleOperator},
	} {
		if err := database.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		if _, err := database.LinkUserToOrg("org-a", u.ID, db.OrgRoleUser); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SaveOrgAddressBook("org-a", "legacy", `{"tags":[],"peers":[{"id":"PEERBBB2","alias":"B"}]}`, "admin"); err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/org/org-a/peer-credentials/PEERBBB2", `{"password":" stored-connect-pw "}`); status != http.StatusOK {
		t.Fatalf("store the connect password: %d %s", status, body)
	}

	_, body := callAs(t, srv, Identity{Username: "rv_op", Role: auth.RoleOperator}, http.MethodGet, "/api/ab", "")
	if !strings.Contains(body, " stored-connect-pw ") {
		t.Errorf("GET /api/ab of an operator: %s, want the stored password with its spaces", body)
	}
	_, body = callAs(t, srv, Identity{Username: "rv_view", Role: auth.RoleViewer}, http.MethodGet, "/api/ab", "")
	if strings.Contains(body, "stored-connect-pw") || !strings.Contains(body, "PEERBBB2") {
		t.Errorf("GET /api/ab of a viewer: %s, want the entry without the password", body)
	}
}

// unreadableDevices fails the reads of the device table.
type unreadableDevices struct{ db.Database }

func (unreadableDevices) ListPeers(bool) ([]*db.Peer, error) { return nil, errUnreadable }

func (unreadableDevices) GetPeersByIDs([]string) (map[string]*db.Peer, error) {
	return nil, errUnreadable
}

// TestAddressBookLeavesOutEveryDeviceOutsideTheScope: the entry of a device
// outside the scope stays away also while the device is banned or removed,
// an id a person typed stays, and a device table that can't be read is an
// error, for the own book, the personal one and a shared one.
func TestAddressBookLeavesOutEveryDeviceOutsideTheScope(t *testing.T) {
	srv := scopedFixture(t)
	database := srv.db
	owner := &db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}
	if err := database.CreateUser(owner); err != nil {
		t.Fatal(err)
	}
	book := `{"tags":[],"peers":[{"id":"PEERAAA1","alias":"a"},{"id":"PEERBBB2","alias":"b"},{"id":"TYPED003","alias":"c"}]}`
	for _, kind := range []string{"legacy", "personal"} {
		if err := database.SaveAddressBook("rv_op", kind, book); err != nil {
			t.Fatal(err)
		}
	}
	shared := &db.SharedAddressBook{GUID: "ab-shared", Name: "Shared", OwnerID: owner.ID, Data: book}
	if err := database.CreateSharedAddressBook(shared); err != nil {
		t.Fatal(err)
	}
	read := func(method, path string) (int, string) {
		t.Helper()
		return callAs(t, srv, Identity{Username: "rv_op", Role: auth.RoleOperator}, method, path, "")
	}
	routes := map[string]string{
		"/api/ab":                    http.MethodGet,
		"/api/ab/personal":           http.MethodGet,
		"/api/ab/peers?ab=ab-shared": http.MethodPost,
	}
	for _, state := range []struct {
		name string
		set  func() error
	}{
		{"active", func() error { return nil }},
		{"banned", func() error { return database.BanPeer("PEERAAA1", "test") }},
		{"removed", func() error { return database.DeletePeer("PEERAAA1") }},
	} {
		if err := state.set(); err != nil {
			t.Fatal(err)
		}
		for path, method := range routes {
			status, body := read(method, path)
			if status != http.StatusOK || strings.Contains(body, "PEERAAA1") || !strings.Contains(body, "PEERBBB2") || !strings.Contains(body, "TYPED003") {
				t.Errorf("%s, device %s: %d %s, want the entries without PEERAAA1", path, state.name, status, body)
			}
		}
	}
	srv.db = unreadableDevices{database}
	for path, method := range routes {
		if status, body := read(method, path); status != http.StatusInternalServerError {
			t.Errorf("%s without the device table: %d %s, want 500", path, status, body)
		}
	}
}

// The tags a person's app offers name none that only devices outside the
// person's scope have.
func TestAddressBookTagsNameNoDeviceOutsideTheScope(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.UpdatePeerTags("PEERAAA1", "board-room"); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.CreateUser(&db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/ab/tags", "/api/ab"} {
		status, body := callAs(t, srv, Identity{Username: "rv_op", Role: auth.RoleOperator}, http.MethodGet, path, "")
		if status != http.StatusOK || strings.Contains(body, "board-room") || !strings.Contains(body, "rv") {
			t.Errorf("%s: %d %s, want the tag rv and not board-room", path, status, body)
		}
	}
}

// An organization's shared address book is in its members' own one until the
// organization switches it off.
func TestAnOrganizationsAddressBookCanBeSwitchedOff(t *testing.T) {
	srv := scopedFixture(t)
	member := &db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}
	if err := srv.db.CreateUser(member); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-b", Name: "Books", Slug: "books", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.db.LinkUserToOrg("org-b", member.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.SaveOrgAddressBook("org-b", "legacy", `{"tags":[],"peers":[{"id":"SHARED01","alias":"from the organization"}]}`, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []string{"true", "false"} {
		if err := srv.db.SetOrgSetting("org-b", orgSharedAddressBookEnabledKey, enabled); err != nil {
			t.Fatal(err)
		}
		status, body := callAs(t, srv, Identity{Username: "rv_op", Role: auth.RoleOperator}, http.MethodGet, "/api/ab", "")
		if status != http.StatusOK || strings.Contains(body, "SHARED01") != (enabled == "true") {
			t.Errorf("with the setting %s: %d %s", enabled, status, body)
		}
	}
}
