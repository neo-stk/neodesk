package addressbooks_test

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

var langDir = filepath.Join("..", "..", "static", "files", "lang")

type world struct {
	*routetest.World
	data *db.SQLiteDB
	ids  map[string]int64
}

// newWorld is a console on a fresh server database whose accounts are the
// test accounts with the same ids, plus "outsider" (id 9) in the
// organization South. e2e_operator and e2e_viewer belong to North.
func newWorld(t *testing.T) *world {
	t.Helper()
	data, err := db.OpenSQLite(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	if err := data.Migrate(); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	byID := map[int64]string{}
	for role, id := range routetest.RoleIDs {
		byID[id] = role
	}
	for id := int64(1); id <= int64(len(byID)); id++ {
		u := &db.User{Username: "e2e_" + byID[id], PasswordHash: "x", Role: byID[id]}
		if err := data.CreateUser(u); err != nil || u.ID != id {
			t.Fatalf("create %s: id %d %v", u.Username, u.ID, err)
		}
		ids[byID[id]] = id
	}
	outsider := &db.User{Username: "outsider", PasswordHash: "x", Role: "operator"}
	if err := data.CreateUser(outsider); err != nil {
		t.Fatal(err)
	}
	ids["outsider"] = outsider.ID
	for _, o := range []db.Organization{{ID: "org-north", Name: "North", Slug: "north"}, {ID: "org-south", Name: "South", Slug: "south"}} {
		o.CreatedAt = httpx.TimeOf(time.Now())
		if err := data.CreateOrganization(&o); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []struct {
		org  string
		user string
	}{{"org-north", "operator"}, {"org-north", "viewer"}, {"org-south", "outsider"}} {
		name := "e2e_" + m.user
		if m.user == "outsider" {
			name = "outsider"
		}
		if err := data.CreateOrgUser(&db.OrgUser{ID: "ou-" + strconv.Itoa(i), OrgID: m.org, ServerUserID: ids[m.user], Username: name, Role: db.OrgRoleUser, CreatedAt: httpx.TimeOf(time.Now())}); err != nil {
			t.Fatal(err)
		}
	}
	w := routetest.New(t, routetest.Options{
		Data:   data,
		Config: func(cfg *config.Config) { cfg.LangDir = langDir },
	})
	return &world{World: w, data: data, ids: ids}
}

type bookAnswer struct {
	GUID  string `json:"guid"`
	Name  string `json:"name"`
	Note  string `json:"note"`
	Owner *struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"owner"`
	Entries int `json:"entries"`
	Members []struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Rule     int    `json:"rule"`
	} `json:"members"`
	Rule   int  `json:"rule"`
	Manage bool `json:"manage"`
	Remove bool `json:"remove"`
}

type listAnswer struct {
	Data struct {
		Books     []bookAnswer `json:"books"`
		CanCreate bool         `json:"can_create"`
		ManageAll bool         `json:"manage_all"`
	} `json:"data"`
}

func list(t *testing.T, a *routetest.Agent) listAnswer {
	t.Helper()
	got := a.Do("GET", "/api/address-books", "")
	var out listAnswer
	if got.Status != 200 || json.Unmarshal([]byte(got.Body), &out) != nil {
		t.Fatalf("list: %d %s", got.Status, got.Body)
	}
	return out
}

func book(t *testing.T, got routetest.Answer) bookAnswer {
	t.Helper()
	var out struct {
		Data bookAnswer `json:"data"`
	}
	if got.Status != 200 || json.Unmarshal([]byte(got.Body), &out) != nil {
		t.Fatalf("book: %d %s", got.Status, got.Body)
	}
	return out.Data
}

func wantStatus(t *testing.T, what string, got routetest.Answer, status int) {
	t.Helper()
	if got.Status != status {
		t.Errorf("%s: %d %s, want %d", what, got.Status, got.Body, status)
	}
}

// An operator makes a book and owns it, shares it with an account of its
// organization, and the members see it with their rule: a read-only
// member can't change it, a full-control member renames it and changes
// its members but can't delete it, and accounts outside see nothing.
func TestSharedAddressBooksFollowOwnersAndMembers(t *testing.T) {
	w := newWorld(t)
	op, viewer, admin, guest := w.As("operator"), w.As("viewer"), w.As("admin"), w.As("guest_issuer")

	wantStatus(t, "signed out", w.SignedOut().Do("GET", "/api/address-books", ""), 401)
	wantStatus(t, "a viewer makes a book", viewer.Do("POST", "/api/address-books", `{"name":"x"}`), 403)
	wantStatus(t, "no name", op.Do("POST", "/api/address-books", `{}`), 400)
	wantStatus(t, "the apps' own book name", op.Do("POST", "/api/address-books", `{"name":"My address book"}`), 400)
	wantStatus(t, "long name", op.Do("POST", "/api/address-books", `{"name":"`+strings.Repeat("x", 101)+`"}`), 400)

	team := book(t, op.Do("POST", "/api/address-books", `{"name":"  Front desk ","note":"Reception PCs"}`))
	if team.Name != "Front desk" || team.Note != "Reception PCs" || team.Owner == nil || team.Owner.Username != "e2e_operator" || team.Rule != 3 || !team.Manage || !team.Remove {
		t.Fatalf("new book: %+v", team)
	}
	if got := op.Do("POST", "/api/address-books", `{"name":"FRONT DESK"}`); got.Status != 409 || got.Body != `{"success":false,"error":"Another address book has this name."}` {
		t.Errorf("a second book with the name: %d %s", got.Status, got.Body)
	}

	// The candidates of an operator in North are North's accounts
	got := op.Do("GET", "/api/address-books/accounts", "")
	if got.Status != 200 || !strings.Contains(got.Body, `"e2e_viewer"`) || strings.Contains(got.Body, "outsider") || strings.Contains(got.Body, "e2e_admin") {
		t.Errorf("accounts for the operator: %d %s, want North's accounts only", got.Status, got.Body)
	}
	if got := admin.Do("GET", "/api/address-books/accounts", ""); !strings.Contains(got.Body, "outsider") {
		t.Errorf("accounts for an admin: %s, want every account", got.Body)
	}

	path := "/api/address-books/" + team.GUID
	wantStatus(t, "a member from another organization", op.Do("PUT", path+"/members", `{"members":[{"id":`+strconv.FormatInt(w.ids["outsider"], 10)+`,"rule":1}]}`), 400)
	wantStatus(t, "an unknown rule", op.Do("PUT", path+"/members", `{"members":[{"id":`+strconv.FormatInt(w.ids["viewer"], 10)+`,"rule":7}]}`), 400)
	shared := book(t, op.Do("PUT", path+"/members", `{"members":[{"id":`+strconv.FormatInt(w.ids["viewer"], 10)+`,"rule":1}]}`))
	if len(shared.Members) != 1 || shared.Members[0].Username != "e2e_viewer" || shared.Members[0].Rule != 1 {
		t.Fatalf("members after sharing: %+v", shared.Members)
	}

	seen := list(t, viewer)
	if len(seen.Data.Books) != 1 || seen.Data.Books[0].Rule != 1 || seen.Data.Books[0].Manage || seen.Data.Books[0].Remove || seen.Data.CanCreate {
		t.Fatalf("the read-only member's list: %+v", seen.Data)
	}
	wantStatus(t, "a read-only member renames", viewer.Do("PATCH", path, `{"name":"Mine"}`), 403)
	wantStatus(t, "a read-only member changes members", viewer.Do("PUT", path+"/members", `{"members":[]}`), 403)
	wantStatus(t, "a read-only member deletes", viewer.Do("DELETE", path, ""), 403)

	if other := list(t, guest); len(other.Data.Books) != 0 {
		t.Errorf("an account that is no member sees %+v", other.Data.Books)
	}
	if got := w.As("pro").Do("PATCH", path, `{"name":"x"}`); got.Status != 403 && got.Status != 404 {
		t.Errorf("an account that is no member renames: %d %s", got.Status, got.Body)
	}

	// Full control renames and shares, but deleting stays with the owner
	book(t, op.Do("PUT", path+"/members", `{"members":[{"id":`+strconv.FormatInt(w.ids["viewer"], 10)+`,"rule":3}]}`))
	renamed := book(t, viewer.Do("PATCH", path, `{"name":"Desk"}`))
	if renamed.Name != "Desk" || renamed.Note != "Reception PCs" {
		t.Errorf("after the rename by a full-control member: %+v", renamed)
	}
	wantStatus(t, "a full-control member deletes", viewer.Do("DELETE", path, ""), 403)
	wantStatus(t, "a full-control member hands the book over", viewer.Do("PUT", path+"/members", `{"members":[],"owner":`+strconv.FormatInt(w.ids["viewer"], 10)+`}`), 403)

	// An admin sees and manages every book
	all := list(t, admin)
	if len(all.Data.Books) != 1 || !all.Data.ManageAll || !all.Data.Books[0].Manage || !all.Data.Books[0].Remove || all.Data.Books[0].Rule != 0 {
		t.Errorf("the admin's list: %+v", all.Data)
	}

	wantStatus(t, "the owner deletes", op.Do("DELETE", path, ""), 200)
	if left := list(t, viewer); len(left.Data.Books) != 0 {
		t.Errorf("a deleted book is still listed: %+v", left.Data.Books)
	}
	wantStatus(t, "a deleted book", op.Do("PATCH", path, `{"name":"x"}`), 404)

	var actions []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "address_book_") {
			actions = append(actions, strings.SplitN(row, "|", 2)[0])
		}
	}
	if strings.Join(actions, ",") != "address_book_created,address_book_members_changed,address_book_members_changed,address_book_updated,address_book_deleted" {
		t.Errorf("audit entries %v", actions)
	}
}

// A book whose owner was deleted is left without owner; an admin gives it
// a new one, who then is no member any more.
func TestAdminGivesAnOwnerlessBookANewOwner(t *testing.T) {
	w := newWorld(t)
	b := &db.SharedAddressBook{Name: "Orphan"}
	if err := w.data.CreateSharedAddressBook(b); err != nil {
		t.Fatal(err)
	}
	if err := w.data.SetSharedAddressBookMembers(b.GUID, []db.SharedAddressBookMember{{UserID: w.ids["operator"], Rule: 2}}); err != nil {
		t.Fatal(err)
	}
	op := strconv.FormatInt(w.ids["operator"], 10)
	got := book(t, w.As("admin").Do("PUT", "/api/address-books/"+b.GUID+"/members", `{"members":[{"id":`+op+`,"rule":2}],"owner":`+op+`}`))
	if got.Owner == nil || got.Owner.Username != "e2e_operator" || len(got.Members) != 0 {
		t.Errorf("after the hand-over: %+v", got)
	}
	if mine := list(t, w.As("operator")); len(mine.Data.Books) != 1 || mine.Data.Books[0].Rule != 3 || !mine.Data.Books[0].Remove {
		t.Errorf("the new owner's list: %+v", mine.Data)
	}
}

// "Devices may add themselves" is off for a new book; those who manage the
// book turn it on, a read-only member can't (#487).
func TestDevicesMayAddThemselvesIsTheManagersCall(t *testing.T) {
	w := newWorld(t)
	op, viewer := w.As("operator"), w.As("viewer")
	b := book(t, op.Do("POST", "/api/address-books", `{"name":"Tills"}`))
	if stored, _ := w.data.GetSharedAddressBook(b.GUID); stored == nil || stored.SelfJoin {
		t.Fatalf("a new book: %+v, want devices kept out", stored)
	}
	book(t, op.Do("PUT", "/api/address-books/"+b.GUID+"/members", `{"members":[{"id":`+strconv.FormatInt(w.ids["viewer"], 10)+`,"rule":1}]}`))
	wantStatus(t, "a read-only member turns it on", viewer.Do("PATCH", "/api/address-books/"+b.GUID, `{"self_join":true}`), 403)
	got := op.Do("PATCH", "/api/address-books/"+b.GUID, `{"self_join":true}`)
	if got.Status != 200 || !strings.Contains(got.Body, `"self_join":true`) {
		t.Fatalf("the owner turns it on: %d %s", got.Status, got.Body)
	}
	if stored, _ := w.data.GetSharedAddressBook(b.GUID); stored == nil || !stored.SelfJoin || stored.Name != "Tills" {
		t.Errorf("after turning it on: %+v", stored)
	}
}
