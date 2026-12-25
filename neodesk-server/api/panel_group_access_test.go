package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestPanelGroupWritesKeepOutClosedGroups: a caller that a device group's
// or a folder's access list keeps out cannot change, empty or delete it,
// put itself on its list, or move devices into or out of it; open groups
// and the console's in-process identity are unchanged (RV172).
func TestPanelGroupWritesKeepOutClosedGroups(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.CreateUser(&db.User{Username: "rv_boss", PasswordHash: "hash", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	create := func(path, body string) map[string]any {
		t.Helper()
		status, answer := asConsole(t, srv, http.MethodPost, path, body)
		var out map[string]any
		if err := json.Unmarshal([]byte(answer), &out); err != nil || status != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, status, answer)
		}
		return out
	}
	closed := create("/api/panel/device-groups", `{"name":"Boss","allowed_users":["rv_boss"]}`)["guid"].(string)
	open := create("/api/panel/device-groups", `{"name":"Everyone"}`)["guid"].(string)
	folder := int64(create("/api/panel/folders", `{"name":"Boss folder"}`)["id"].(float64))
	srv.SetPanelStore(&mockPanelACLStore{
		userIDs: map[string]int64{"rv_boss": 7},
		groups: []db.PanelDeviceGroup{
			{ID: 1, GUID: closed, Name: "Boss", AllowedUsers: []string{"rv_boss"}},
			{ID: 2, GUID: open, Name: "Everyone"},
		},
		members:     map[int64][]string{1: {"PEERAAA1"}},
		folderUsers: map[int64][]string{folder: {"rv_boss"}},
	})
	key := map[string]string{"X-API-Key": testOperatorKey}
	mine := int64(create("/api/panel/folders", `{"name":"Everyone's folder"}`)["id"].(float64))
	if status, body := asConsole(t, srv, http.MethodPut, "/api/panel/devices/PEERBBB2/folder", fmt.Sprintf(`{"folder_id":%d}`, folder)); status != http.StatusOK {
		t.Fatalf("put a device into the folder: %d %s", status, body)
	}

	refused := []struct{ method, path, body string }{
		{http.MethodPut, "/api/panel/device-groups/" + closed + "/acl", `{"allowed_users":["rv_boss","apikey:operator-key"]}`},
		{http.MethodPut, "/api/panel/device-groups/" + closed + "/peers", `{"peers":[]}`},
		{http.MethodPost, "/api/panel/device-groups", `{"guid":"` + closed + `","name":"Mine","allowed_users":[]}`},
		{http.MethodDelete, "/api/panel/device-groups/" + closed, ""},
		{http.MethodPut, "/api/panel/devices/PEERBBB2/device-group", `{"guid":"` + closed + `","groups":["` + closed + `"]}`},
		{http.MethodPut, "/api/panel/devices/PEERBBB2/device-group", `{"guid":"","groups":["` + closed + `"]}`},
		{http.MethodPut, "/api/panel/devices/PEERAAA1/device-group", `{"guid":"","groups":[]}`},
		{http.MethodPut, fmt.Sprintf("/api/panel/folders/%d", folder), `{"name":"Mine"}`},
		{http.MethodDelete, fmt.Sprintf("/api/panel/folders/%d", folder), ""},
		{http.MethodPut, "/api/panel/devices/PEERBBB2/folder", fmt.Sprintf(`{"folder_id":%d}`, folder)},
		{http.MethodPut, "/api/panel/devices/PEERBBB2/folder", `{"folder_id":0}`},
		{http.MethodPut, "/api/panel/devices/PEERBBB2/folder", fmt.Sprintf(`{"folder_id":%d}`, mine)},
	}
	for _, rt := range refused {
		if status, body := listenerCall(t, srv, rt.method, rt.path, rt.body, key); status != http.StatusForbidden {
			t.Errorf("%s %s %s by a caller kept out: %d %s, want 403", rt.method, rt.path, rt.body, status, body)
		}
	}
	if status, body := asConsole(t, srv, http.MethodGet, "/api/panel/device-groups/"+closed+"/acl", ""); status != http.StatusOK || body != `{"allowed_users":["rv_boss"],"allowed_user_groups":[]}` {
		t.Errorf("the closed group's access list after the refused writes: %d %s", status, body)
	}

	if status, body := listenerCall(t, srv, http.MethodPut, "/api/panel/device-groups/"+open+"/peers", `{"peers":["PEERBBB2"]}`, key); status != http.StatusOK {
		t.Errorf("PUT peers of an open group: %d %s, want 200", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/panel/device-groups/"+closed+"/acl", `{"allowed_users":["rv_boss"]}`); status != http.StatusOK {
		t.Errorf("PUT acl in process: %d %s, want 200", status, body)
	}
}

// unreadableGroups fails the reads of the groups, a group's access list and
// members, a tag's devices and an account's devices.
type unreadableGroups struct {
	*db.SQLiteDB
	fails string
}

func (d unreadableGroups) GetDeviceGroupACL(guid string) (*db.DeviceGroupACL, error) {
	if d.fails == "access list" {
		return nil, errUnreadable
	}
	return d.SQLiteDB.GetDeviceGroupACL(guid)
}

func (d unreadableGroups) ListDeviceGroups() ([]*db.DeviceGroup, error) {
	if d.fails == "groups" {
		return nil, errUnreadable
	}
	return d.SQLiteDB.ListDeviceGroups()
}

func (d unreadableGroups) ListPeersByTag(tag string) ([]*db.Peer, error) {
	if d.fails == "tags" {
		return nil, errUnreadable
	}
	return d.SQLiteDB.ListPeersByTag(tag)
}

func (d unreadableGroups) ListDeviceGroupPeerIDs(guid string) ([]string, error) {
	if d.fails == "members" {
		return nil, errUnreadable
	}
	return d.SQLiteDB.ListDeviceGroupPeerIDs(guid)
}

func (d unreadableGroups) ListPanelUserPeerGrants(id int64) ([]string, error) {
	if d.fails == "devices" {
		return nil, errUnreadable
	}
	return d.SQLiteDB.ListPanelUserPeerGrants(id)
}

// TestPanelGroupsNeverShowAFailedReadAsEmpty: a form saves the lists it
// shows, so a list that can't be read is an error and not an empty one.
func TestPanelGroupsNeverShowAFailedReadAsEmpty(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	user := &db.User{Username: "rv_boss", PasswordHash: "hash", Role: auth.RoleOperator}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	status, answer := asConsole(t, srv, http.MethodPost, "/api/panel/device-groups", `{"name":"Boss","allowed_users":["rv_boss"]}`)
	var group struct {
		GUID string `json:"guid"`
	}
	if err := json.Unmarshal([]byte(answer), &group); err != nil || status != http.StatusCreated {
		t.Fatalf("make a group: %d %s", status, answer)
	}
	grants := fmt.Sprintf("/api/panel/users/%d/grants", user.ID)
	for _, call := range []struct{ fails, method, path, body string }{
		{"access list", http.MethodGet, "/api/panel/device-groups", ""},
		{"members", http.MethodGet, "/api/panel/device-groups", ""},
		{"members", http.MethodPut, "/api/panel/device-groups/" + group.GUID + "/peers", `{"peers":["PEERAAA1"]}`},
		{"devices", http.MethodGet, grants, ""},
		{"devices", http.MethodPut, grants, `{"peers":["PEERAAA1"]}`},
	} {
		srv.db = unreadableGroups{database.(*db.SQLiteDB), call.fails}
		if status, body := asConsole(t, srv, call.method, call.path, call.body); status != http.StatusInternalServerError {
			t.Errorf("%s %s without the %s: %d %s, want 500", call.method, call.path, call.fails, status, body)
		}
	}
}

// A device stays in a tag group closed to the caller: tags that take it out
// are refused, other changes to them are not.
func TestTagWritesKeepClosedTagGroups(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetPanelStore(&mockPanelACLStore{
		userIDs: map[string]int64{"rv_boss": 7, "apikey:operator-key": 8},
		groups: []db.PanelDeviceGroup{
			{ID: 1, GUID: "boss", Name: "Boss", SourceType: "tag", TagFilter: "Boss", AllowedUsers: []string{"rv_boss"}},
			{ID: 2, GUID: "all", Name: "All", SourceType: "tag", TagFilter: "open"},
		},
		members:    map[int64][]string{1: {"PEERBBB2"}},
		peerGrants: map[int64][]string{8: {"PEERAAA1", "PEERBBB2"}},
	})
	for _, id := range []string{"PEERAAA1", "PEERBBB2"} {
		if err := database.UpdatePeerTags(id, "boss,open"); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SetConfig(pendingDevicePrefix+"PEERAAA1", `{"device_id":"PEERAAA1","hostname":"host-a"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermEnrollmentApprove, true); err != nil {
		t.Fatal(err)
	}
	key := map[string]string{"X-API-Key": testOperatorKey}
	const book = `{"data":"{\"peers\":[{\"id\":\"PEERAAA1\",\"tags\":[%s]}]}"}`
	for _, c := range []struct {
		method, path, body string
		status             int
		tags               string
	}{
		{http.MethodPatch, "/api/peers/PEERAAA1", `{"tags":"","note":"x"}`, http.StatusForbidden, "boss,open"},
		{http.MethodPatch, "/api/peers/PEERAAA1", `{"tags":["open"]}`, http.StatusForbidden, "boss,open"},
		{http.MethodPut, "/api/peers/PEERAAA1/tags", `{"tags":null}`, http.StatusForbidden, "boss,open"},
		{http.MethodPut, "/api/peers/PEERAAA1/tags", `{"tags":["[\"boss\"]"]}`, http.StatusForbidden, "boss,open"},
		{http.MethodPost, "/api/enrollment/approve/PEERAAA1", `{"tags":"other"}`, http.StatusForbidden, "boss,open"},
		{http.MethodPost, "/api/ab", fmt.Sprintf(book, `\"open\"`), http.StatusOK, "boss,open"},
		{http.MethodPost, "/api/ab", fmt.Sprintf(book, `\"boss\"`), http.StatusOK, "boss"},
		{http.MethodPut, "/api/peers/PEERAAA1/tags", `{"tags":["BOSS","new"]}`, http.StatusOK, "BOSS,new"},
		{http.MethodPatch, "/api/peers/PEERAAA1", `{"note":"x"}`, http.StatusOK, "BOSS,new"},
		{http.MethodPost, "/api/enrollment/approve/PEERAAA1", `{"tags":"boss,other"}`, http.StatusOK, "boss,other"},
	} {
		status, body := listenerCall(t, srv, c.method, c.path, c.body, key)
		p, err := database.GetPeer("PEERAAA1")
		if err != nil {
			t.Fatal(err)
		}
		if status != c.status || p.Tags != c.tags {
			t.Errorf("%s %s %s: %d %s, tags %q; want %d and %q", c.method, c.path, c.body, status, body, p.Tags, c.status, c.tags)
		}
	}
	// A stored member of the group stays in it without the tag, and an account
	// that sees every device changes any
	if status, body := listenerCall(t, srv, http.MethodPut, "/api/peers/PEERBBB2/tags", `{"tags":[]}`, key); status != http.StatusOK {
		t.Errorf("tags of a stored member: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/peers/PEERAAA1/tags", `{"tags":[]}`); status != http.StatusOK {
		t.Errorf("tags in process: %d %s", status, body)
	}
}
