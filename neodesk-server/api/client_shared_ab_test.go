package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// sharedABFixture is a server with a shared book "Team" owned by ab_owner,
// with ab_rw (read/write) and ab_ro (read only) as members and ab_out as
// an account that is neither.
func sharedABFixture(t *testing.T) (*Server, db.Database, string) {
	t.Helper()
	srv, database := newInternalServer(t, nil)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, u := range []*db.User{
		{Username: "ab_owner", PasswordHash: "hash", Role: auth.RoleOperator},
		{Username: "ab_rw", PasswordHash: "hash", Role: auth.RoleOperator},
		{Username: "ab_ro", PasswordHash: "hash", Role: auth.RoleViewer},
		{Username: "ab_out", PasswordHash: "hash", Role: auth.RoleOperator},
	} {
		if err := database.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		ids[u.Username] = u.ID
	}
	book := &db.SharedAddressBook{Name: "Team", Note: "front desk", OwnerID: ids["ab_owner"]}
	if err := database.CreateSharedAddressBook(book); err != nil {
		t.Fatal(err)
	}
	if err := database.SetSharedAddressBookMembers(book.GUID, []db.SharedAddressBookMember{
		{UserID: ids["ab_rw"], Rule: db.SharedAddressBookRuleReadWrite},
		{UserID: ids["ab_ro"], Rule: db.SharedAddressBookRuleRead},
	}); err != nil {
		t.Fatal(err)
	}
	return srv, database, book.GUID
}

func abAs(t *testing.T, srv *Server, username, role, method, path, body string) (int, string) {
	t.Helper()
	return callAs(t, srv, Identity{Username: username, Role: role}, method, path, body)
}

type abList struct {
	Total int              `json:"total"`
	Data  []map[string]any `json:"data"`
}

// abListAs posts to a list route of the entry API as an account and
// decodes the answer.
func abListAs(t *testing.T, srv *Server, username, role, path string) abList {
	t.Helper()
	status, body := abAs(t, srv, username, role, http.MethodPost, path, "")
	var out abList
	if status != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("list: %d %s", status, body)
	}
	return out
}

// TestSharedAddressBooksFollowTheMembersRules: the apps list the shared
// books an account owns or is a member of with its rule, read/write
// members change entries and tags, read-only members and other accounts
// can't, and a stored password is sealed and reaches only callers that
// hold device.connect.
func TestSharedAddressBooksFollowTheMembersRules(t *testing.T) {
	srv, database, guid := sharedABFixture(t)
	op, viewer := auth.RoleOperator, auth.RoleViewer

	if status, body := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/settings", ""); status != http.StatusOK || !strings.Contains(body, `"max_peer_one_ab"`) {
		t.Fatalf("settings: %d %s", status, body)
	}
	profiles := abListAs(t, srv, "ab_rw", op, "/api/ab/shared/profiles?current=1&pageSize=100")
	if profiles.Total != 1 || profiles.Data[0]["guid"] != guid || profiles.Data[0]["name"] != "Team" ||
		profiles.Data[0]["owner"] != "ab_owner" || profiles.Data[0]["rule"] != float64(addressbooks.RuleReadWrite) {
		t.Fatalf("profiles of a read/write member: %+v", profiles)
	}
	owned := abListAs(t, srv, "ab_owner", op, "/api/ab/shared/profiles")
	if owned.Total != 1 || owned.Data[0]["rule"] != float64(addressbooks.RuleFullControl) {
		t.Errorf("profiles of the owner: %+v, want Team with full control", owned)
	}
	if none := abListAs(t, srv, "ab_out", op, "/api/ab/shared/profiles"); none.Total != 0 {
		t.Errorf("profiles of an account that is no member: %+v", none)
	}

	add := `{"id":"PEERBBB2","alias":"Reception","tags":[],"password":"shared-secret-pw","hash":"local-hash"}`
	if status, body := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/peer/add/"+guid, add); status != http.StatusOK || body != "" {
		t.Fatalf("add by a read/write member: %d %q, want 200 with an empty body", status, body)
	}
	if status, _ := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/peer/add/"+guid, add); status != http.StatusConflict {
		t.Errorf("adding the same ID again: %d, want 409", status)
	}
	stored, err := database.GetSharedAddressBook(guid)
	if err != nil || stored == nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Data, "shared-secret-pw") || strings.Contains(stored.Data, "local-hash") {
		t.Errorf("stored book holds the password or hash in the clear: %s", stored.Data)
	}

	read := func(user, role string) map[string]any {
		t.Helper()
		list := abListAs(t, srv, user, role, "/api/ab/peers?current=1&pageSize=100&ab="+guid)
		if list.Total != 1 {
			t.Fatalf("entries for %s: %+v, want one", user, list)
		}
		return list.Data[0]
	}
	if e := read("ab_owner", op); e["password"] != "shared-secret-pw" || e["alias"] != "Reception" || e[addressbooks.SealedKey] != nil {
		t.Errorf("entry for the owner, who holds device.connect: %+v, want the password opened", e)
	}
	if e := read("ab_ro", viewer); e["password"] != nil || e[addressbooks.SealedKey] != nil {
		t.Errorf("entry for a viewer without device.connect: %+v, want no password", e)
	}

	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/ab/peer/add/" + guid, `{"id":"PEERAAA1"}`},
		{http.MethodPut, "/api/ab/peer/update/" + guid, `{"id":"PEERBBB2","alias":"x"}`},
		{http.MethodDelete, "/api/ab/peer/" + guid, `["PEERBBB2"]`},
		{http.MethodPost, "/api/ab/tag/add/" + guid, `{"name":"x","color":1}`},
	} {
		if status, body := abAs(t, srv, "ab_ro", viewer, call.method, call.path, call.body); status != http.StatusForbidden || !strings.Contains(body, "error") {
			t.Errorf("%s %s by a read-only member: %d %s, want 403", call.method, call.path, status, body)
		}
		if status, _ := abAs(t, srv, "ab_out", op, call.method, call.path, call.body); status != http.StatusNotFound {
			t.Errorf("%s %s by an account that is no member: %d, want 404", call.method, call.path, status)
		}
	}
	if status, _ := abAs(t, srv, "ab_out", op, http.MethodPost, "/api/ab/peers?ab="+guid, ""); status != http.StatusNotFound {
		t.Errorf("entries for an account that is no member: %d, want 404", status)
	}

	// Tags: add, colour, rename (also on the entries), delete
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/ab/tag/add/" + guid, `{"name":"Front","color":4278190080}`},
		{http.MethodPut, "/api/ab/peer/update/" + guid, `{"id":"PEERBBB2","tags":["Front"]}`},
		{http.MethodPut, "/api/ab/tag/update/" + guid, `{"name":"Front","color":4294901760}`},
		{http.MethodPut, "/api/ab/tag/rename/" + guid, `{"old":"Front","new":"Desk"}`},
		{http.MethodPost, "/api/ab/tag/add/" + guid, `{"name":"Old","color":1}`},
		{http.MethodDelete, "/api/ab/tag/" + guid, `["Old"]`},
	} {
		if status, body := abAs(t, srv, "ab_rw", op, call.method, call.path, call.body); status != http.StatusOK || body != "" {
			t.Fatalf("%s %s %s: %d %q", call.method, call.path, call.body, status, body)
		}
	}
	status, body := abAs(t, srv, "ab_ro", viewer, http.MethodPost, "/api/ab/tags/"+guid, "")
	if status != http.StatusOK || body != `[{"name":"Desk","color":4294901760}]` {
		t.Errorf("tags: %d %s, want Desk with its new colour only", status, body)
	}
	if e := read("ab_owner", op); e["password"] != "shared-secret-pw" || len(e["tags"].([]any)) != 1 || e["tags"].([]any)[0] != "Desk" {
		t.Errorf("entry after the tag changes: %+v, want the tag renamed and the password kept", e)
	}

	// Clearing the password removes it
	if status, body := abAs(t, srv, "ab_rw", op, http.MethodPut, "/api/ab/peer/update/"+guid, `{"id":"PEERBBB2","password":""}`); status != http.StatusOK {
		t.Fatalf("clear the password: %d %s", status, body)
	}
	if e := read("ab_owner", op); e["password"] != nil {
		t.Errorf("entry after clearing the password: %+v", e)
	}
	if status, body := abAs(t, srv, "ab_rw", op, http.MethodDelete, "/api/ab/peer/"+guid, `["PEERBBB2"]`); status != http.StatusOK {
		t.Fatalf("delete: %d %s", status, body)
	}
	if list := abListAs(t, srv, "ab_owner", op, "/api/ab/peers?ab="+guid); list.Total != 0 {
		t.Errorf("entries after the delete: %+v", list)
	}
}

// TestOwnAddressBookThroughTheEntryAPI: the apps get the account's own
// book's GUID from an empty POST /api/ab/personal and change the same
// book GET /api/ab shows; another account's GUID is not found.
func TestOwnAddressBookThroughTheEntryAPI(t *testing.T) {
	srv, database, _ := sharedABFixture(t)
	op := auth.RoleOperator
	if err := database.SaveAddressBook("ab_rw", "legacy", `{"tags":["Home"],"peers":[{"id":"PEERAAA1","alias":"Old PC","hash":"h1","tags":["Home"]}],"tag_colors":"{\"Home\":5}"}`); err != nil {
		t.Fatal(err)
	}

	status, body := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/personal", "")
	var personal struct{ GUID string }
	if status != http.StatusOK || json.Unmarshal([]byte(body), &personal) != nil || personal.GUID == "" {
		t.Fatalf("own book probe: %d %s", status, body)
	}

	list := abListAs(t, srv, "ab_rw", op, "/api/ab/peers?ab="+personal.GUID)
	if list.Total != 1 || list.Data[0]["id"] != "PEERAAA1" || list.Data[0]["hash"] != "h1" {
		t.Fatalf("own entries: %+v", list)
	}
	if status, body := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/tags/"+personal.GUID, ""); status != http.StatusOK || !strings.Contains(body, `{"name":"Home","color":5}`) {
		t.Errorf("own tags: %d %s", status, body)
	}

	if status, body := abAs(t, srv, "ab_rw", op, http.MethodPost, "/api/ab/peer/add/"+personal.GUID, `{"id":"PEERBBB2","alias":"New PC","tags":["Home"],"hash":"h2"}`); status != http.StatusOK {
		t.Fatalf("add to the own book: %d %s", status, body)
	}
	_, body = abAs(t, srv, "ab_rw", op, http.MethodGet, "/api/ab", "")
	if !strings.Contains(body, "New PC") || !strings.Contains(body, "Old PC") {
		t.Errorf("GET /api/ab after an entry was added through the entry API: %s", body)
	}

	if status, _ := abAs(t, srv, "ab_out", op, http.MethodPost, "/api/ab/peers?ab="+personal.GUID, ""); status != http.StatusNotFound {
		t.Errorf("another account reading the own book: %d, want 404", status)
	}
	if status, _ := abAs(t, srv, "ab_out", op, http.MethodPost, "/api/ab/peer/add/"+personal.GUID, `{"id":"X1"}`); status != http.StatusNotFound {
		t.Errorf("another account writing the own book: %d, want 404", status)
	}
	if data, _ := database.GetAddressBook("ab_out", "legacy"); strings.Contains(data, "X1") {
		t.Errorf("another account's write landed: %s", data)
	}
}

// An app that stores its whole book while an entry changes waits for that
// change and is not overwritten by it.
func TestWholeOwnBookIsKeptBesideAnEntryChange(t *testing.T) {
	srv, database, _ := sharedABFixture(t)
	unlock := addressbooks.LockPersonal("ab_rw")
	saved := make(chan string, 1)
	go func() {
		status, body := abAs(t, srv, "ab_rw", auth.RoleOperator, http.MethodPost, "/api/ab", `{"data":"{\"peers\":[{\"id\":\"WHOLE01\"}]}"}`)
		saved <- fmt.Sprint(status, " ", body)
	}()
	select {
	case got := <-saved:
		t.Errorf("stored during the change of an entry: %s", got)
		saved <- got
	case <-time.After(200 * time.Millisecond):
	}
	if err := database.SaveAddressBook("ab_rw", "legacy", `{"peers":[{"id":"ENTRY01"}]}`); err != nil {
		t.Error(err)
	}
	unlock()
	if got := <-saved; !strings.HasPrefix(got, "200 ") {
		t.Errorf("save: %s", got)
	}
	if data, err := database.GetAddressBook("ab_rw", "legacy"); err != nil || !strings.Contains(data, "WHOLE01") {
		t.Errorf("stored book: %s (%v), want the one the app saved", data, err)
	}
}

// The apps pick an entry's icon by the platform's name and draw Windows for
// any other text. So the name goes out, never the reported system's text,
// also when an app saved that text from an earlier answer.
func TestAddressBookNamesThePlatformTheAppsKnow(t *testing.T) {
	srv, database, _ := sharedABFixture(t)
	want := map[string]string{}
	var entries []string
	for i, c := range []struct{ reported, saved, want string }{
		{"ubuntu / Linux 24.04 Ubuntu", "", "Linux"},
		{"ubuntu / Linux 24.04 Ubuntu", "ubuntu / Linux 24.04 Ubuntu", "Linux"},
		{"macos / macOS 15.1 Sequoia", "", "Mac OS"},
		{"android / Android 14", "", "Android"},
		{"windows / Windows 11 Pro", "", "Windows"},
		{"Windows Server 2022", "", "Windows"},
		{"ubuntu / Linux 24.04 Ubuntu", "Mac OS", "Mac OS"},
	} {
		id := fmt.Sprintf("PLATFORM%d", i)
		if err := database.UpsertPeer(&db.Peer{ID: id, UUID: id, OS: c.reported}); err != nil {
			t.Fatal(err)
		}
		want[id] = c.want
		entries = append(entries, fmt.Sprintf(`{"id":%q,"platform":%q}`, id, c.saved))
	}
	if err := database.SaveAddressBook("ab_rw", "legacy", `{"peers":[`+strings.Join(entries, ",")+`]}`); err != nil {
		t.Fatal(err)
	}
	_, body := abAs(t, srv, "ab_rw", auth.RoleOperator, http.MethodPost, "/api/ab/personal", "")
	var personal struct{ GUID string }
	if json.Unmarshal([]byte(body), &personal) != nil || personal.GUID == "" {
		t.Fatalf("own book probe: %s", body)
	}
	list := abListAs(t, srv, "ab_rw", auth.RoleOperator, "/api/ab/peers?ab="+personal.GUID)
	if list.Total != len(want) {
		t.Fatalf("%d entries, want %d", list.Total, len(want))
	}
	for _, e := range list.Data {
		if id, _ := e["id"].(string); e["platform"] != want[id] {
			t.Errorf("%s: platform %q, want %q", id, e["platform"], want[id])
		}
	}
}

// A device's system information with RustDesk's preset address book
// options puts it into the named shared book only while the book lets
// devices add themselves; otherwise the preset is ignored (#487).
func TestSysinfoPresetJoinsOnlyBooksThatTakeDevices(t *testing.T) {
	srv, database, guid := sharedABFixture(t)
	if err := database.UpsertPeer(&db.Peer{ID: "JOINER01", UUID: "machine-j", Hostname: "till"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	sysinfo := func() string {
		calls++
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sysinfo", strings.NewReader(`{"id":"JOINER01","uuid":"machine-j","hostname":"till",`+
			`"preset-address-book-name":"team","preset-address-book-tag":"Tills","preset-address-book-alias":"Till 1","preset-address-book-password":"till-pw"}`))
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", calls)
		srv.handleClientSysinfo(rec, req)
		return rec.Body.String()
	}
	entries := func() []map[string]any {
		b, err := database.GetSharedAddressBook(guid)
		if err != nil || b == nil {
			t.Fatal(err)
		}
		return addressbooks.Parse(b.Data).Peers()
	}

	if got := sysinfo(); got != "SYSINFO_UPDATED" {
		t.Fatalf("sysinfo: %q", got)
	}
	if e := entries(); len(e) != 0 {
		t.Fatalf("a book that doesn't take devices got %+v", e)
	}
	if err := database.SetSharedAddressBookSelfJoin(guid, true); err != nil {
		t.Fatal(err)
	}
	if got := sysinfo(); got != "SYSINFO_UPDATED" {
		t.Fatalf("sysinfo: %q", got)
	}
	e := entries()
	if len(e) != 1 || e[0]["id"] != "JOINER01" || e[0]["alias"] != "Till 1" || e[0][addressbooks.SealedKey] == nil {
		t.Fatalf("entries after the preset: %+v", e)
	}
	got := abListAs(t, srv, "ab_owner", auth.RoleOperator, "/api/ab/peers?ab="+guid)
	if got.Total != 1 || got.Data[0]["password"] != "till-pw" {
		t.Errorf("the owner reads %+v, want the preset password", got)
	}
}
