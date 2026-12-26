package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// roleWorld is a console with its API server and its role store on one
// database, and a sign-in for any account by id and role.
func roleWorld(t *testing.T) (*world, db.Database) {
	t.Helper()
	auth.SetCustomRoles(nil)
	t.Cleanup(func() { auth.SetCustomRoles(nil) })
	sdb := storetest.Migrated(t)
	gdb := storetest.GoServer(t, sdb)
	apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
	w := newWorld(t, setup{db: sdb, api: apiSrv.InternalHandler(), options: func(o *Options) { o.Roles = gdb }})
	d := w.s.Deps()
	w.s.Router().Get("/__test/signin-account/{id}/{role}", func(rw http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		sess := kit.Session(r)
		if err := sess.Regenerate(); err != nil {
			t.Errorf("regenerate: %v", err)
		}
		user := session.User{ID: id, Username: "account" + r.PathValue("id"), Role: r.PathValue("role")}
		if _, err := sess.Establish(user, d.Sessions.ClientMeta(r, "")); err != nil {
			t.Errorf("establish: %v", err)
		}
		kit.OK(rw, r, nil)
	})
	return w, gdb
}

// account adds an account with the role and signs an agent in as it.
func (w *world) account(id int64, role string) *agent {
	w.t.Helper()
	if _, err := w.db.Exec(context.Background(), "INSERT INTO users (id, username, password_hash, role) VALUES (?, ?, 'x', ?)", id, "account"+strconv.FormatInt(id, 10), role); err != nil {
		w.t.Fatalf("insert account: %v", err)
	}
	a := w.agent()
	if res := a.get("/__test/signin-account/" + strconv.FormatInt(id, 10) + "/" + role); res.status != 200 {
		w.t.Fatalf("sign in as %d: %d %s", id, res.status, res.body)
	}
	return a
}

func (a *agent) patch(target, body string) answer {
	a.w.t.Helper()
	return a.do("PATCH", target, body, "Content-Type", "application/json", "X-CSRF-Token", a.csrf())
}

func (a *agent) remove(target string) answer {
	a.w.t.Helper()
	return a.do("DELETE", target, "", "X-CSRF-Token", a.csrf())
}

// createRole makes a custom role as a super admin and returns its name.
func createRole(t *testing.T, admin *agent, body string) string {
	t.Helper()
	res := admin.post("/api/panel/roles", body)
	if res.status != 200 {
		t.Fatalf("create role %s: %d %s", body, res.status, res.body)
	}
	var out struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.body), &out); err != nil || out.Data.Name == "" {
		t.Fatalf("create role: no name in %s", res.body)
	}
	return out.Data.Name
}

// TestCustomRolePermissionsAreEnforced: an account with a custom role
// gets through the routes of the permissions the role has and no other,
// on the console's API and on the API server's. A change of the role's
// permissions signs the account out and the next session has them.
func TestCustomRolePermissionsAreEnforced(t *testing.T) {
	w, _ := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	name := createRole(t, admin, `{"label":"Helpdesk","description":"First line","permissions":["device.view","audit.view"]}`)
	if name != "custom_helpdesk" {
		t.Fatalf("name %q, want custom_helpdesk", name)
	}
	if !auth.ValidRole(name) || auth.RoleLevel(name) != auth.CustomRoleLevel {
		t.Fatalf("the role checks don't know %s", name)
	}

	helper := w.account(40, name)
	if res := helper.get("/api/dashboard/activity"); res.status != 200 {
		t.Errorf("audit.view route: %d %s", res.status, res.body)
	}
	// The section guard in front of the route refuses first: the role
	// reaches the Users section only with user.view
	if res := helper.get("/api/users"); res.status != 403 || !strings.Contains(res.body, "Panel access denied: users") {
		t.Errorf("user.view route without user.view: %d %s", res.status, res.body)
	}
	// The API server decides with the same permissions
	for perm, want := range map[string]bool{"audit.view": true, "device.view": true, "user.view": false, "server.config": false} {
		got, err := w.s.Deps().Access.RoleHasEffectivePermission(context.Background(), name, perm)
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", perm, got, err, want)
		}
	}

	res := admin.patch("/api/panel/roles/"+name, `{"label":"Helpdesk team","permissions":["device.view","audit.view","user.view"]}`)
	if res.status != 200 || !strings.Contains(res.body, `"signed_out":1`) || !strings.Contains(res.body, `"name":"custom_helpdesk"`) {
		t.Fatalf("change role: %d %s", res.status, res.body)
	}
	if res := helper.get("/api/users"); res.status != 401 {
		t.Errorf("the account was not signed out: %d %s", res.status, res.body)
	}
	again := w.agent()
	again.get("/__test/signin-account/40/" + name)
	if res := again.get("/api/users"); res.status != 200 {
		t.Errorf("user.view route after the change: %d %s", res.status, res.body)
	}

	rows := strings.Join(w.auditRows(), "\n")
	for _, want := range []string{
		"role_created|Role Helpdesk (custom_helpdesk) with 2 permissions: device.view, audit.view|",
		"role_changed|Role Helpdesk team (custom_helpdesk): renamed from Helpdesk to Helpdesk team; user.view granted; 1 accounts signed out|",
	} {
		if !strings.Contains(rows, want) {
			t.Errorf("no audit entry %q in\n%s", want, rows)
		}
	}
}

// TestCustomRoleRefusesAFixedPermission: a custom role gives no role, so
// it creates and deletes no account. A change or a new role whose list
// names user.create is refused with 400 and changes nothing, where it
// was answered 200 and dropped, with "nothing changed" in the audit log.
// A copied role still leaves its fixed permissions out.
func TestCustomRoleRefusesAFixedPermission(t *testing.T) {
	w, _ := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	name := createRole(t, admin, `{"label":"Helpdesk","permissions":["user.view"]}`)

	res := admin.patch("/api/panel/roles/"+name, `{"permissions":["user.view","user.create"]}`)
	if res.status != 400 || !strings.Contains(res.body, "user.create is fixed for the role "+name) {
		t.Errorf("change with user.create: %d %s, want 400 naming user.create", res.status, res.body)
	}
	res = admin.post("/api/panel/roles", `{"label":"Onboarding","permissions":["user.view","user.delete"]}`)
	if res.status != 400 || !strings.Contains(res.body, "user.delete is fixed") {
		t.Errorf("new role with user.delete: %d %s, want 400 naming user.delete", res.status, res.body)
	}
	if res := admin.get("/api/panel/roles"); strings.Contains(res.body, "Onboarding") {
		t.Error("the refused role Onboarding was made")
	}
	rows := strings.Join(w.auditRows(), "\n")
	if strings.Contains(rows, "nothing changed") {
		t.Errorf("a refused change was audited:\n%s", rows)
	}

	copied := createRole(t, admin, `{"label":"Admins copy","copy_from":"global_admin"}`)
	if res := admin.get("/api/panel/roles"); !strings.Contains(res.body, copied) {
		t.Errorf("copy of global_admin missing: %s", res.body)
	}
}

// TestGiveRuleHoldsForCustomRoles: a Global admin may give a custom role
// only while it holds every permission of the role. A role with
// server.config, which Global admin lacks, is refused, one within its
// permissions is given.
func TestGiveRuleHoldsForCustomRoles(t *testing.T) {
	w, _ := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	wide := createRole(t, admin, `{"label":"Server helper","permissions":["device.view","server.config"]}`)
	narrow := createRole(t, admin, `{"label":"Device viewer","permissions":["device.view"]}`)

	global := w.agent().signIn("global_admin")
	res := global.post("/api/users", `{"username":"wide1","password":"long-enough-1","role":"`+wide+`"}`)
	if res.status != 403 || !strings.Contains(res.body, "Cannot assign a role higher than your own") {
		t.Errorf("global admin gave a role with server.config: %d %s", res.status, res.body)
	}
	res = global.post("/api/users", `{"username":"narrow1","password":"long-enough-1","role":"`+narrow+`"}`)
	if res.status != 200 && res.status != 201 {
		t.Errorf("global admin could not give a role within its permissions: %d %s", res.status, res.body)
	}
	var role string
	if err := w.db.QueryRow(context.Background(), `SELECT role FROM users WHERE username = 'narrow1'`).Scan(&role); err != nil || role != narrow {
		t.Errorf("stored role %q %v, want %s", role, err, narrow)
	}
	// The same rule on the role of a copy: nobody makes a role with more
	// than they have. A Server admin can't manage roles at all.
	server := w.agent().signIn("server_admin")
	if res := server.post("/api/panel/roles", `{"label":"Mine","copy_from":"server_admin"}`); res.status != 403 {
		t.Errorf("server admin made a role: %d %s", res.status, res.body)
	}
}

// TestCustomRoleInUseCannotBeDeleted: a role that an account, an API key
// or a sign-in setting names is refused with what uses it; once nothing
// does, it goes, with its permissions and an audit entry. Built-in roles
// can't be deleted or renamed.
func TestCustomRoleInUseCannotBeDeleted(t *testing.T) {
	w, gdb := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	name := createRole(t, admin, `{"label":"Night shift","copy_from":"viewer"}`)
	w.account(41, name)
	if err := gdb.SetConfig("ldap.group_role_map", "CN=Night,DC=example,DC=com="+name); err != nil {
		t.Fatal(err)
	}

	res := admin.remove("/api/panel/roles/" + name)
	if res.status != 409 || !strings.Contains(res.body, `"code":"role_in_use"`) ||
		!strings.Contains(res.body, `"uses":{"accounts":1,"api_keys":0,"settings":["ldap"],"in_use":true}`) ||
		!strings.Contains(res.body, "This role is still in use: 1 account, the LDAP settings") {
		t.Fatalf("delete a role in use: %d %s", res.status, res.body)
	}
	if !auth.ValidRole(name) {
		t.Fatal("the refused delete removed the role")
	}

	if _, err := w.db.Exec(context.Background(), `UPDATE users SET role = 'viewer' WHERE id = 41`); err != nil {
		t.Fatal(err)
	}
	if err := gdb.SetConfig("ldap.group_role_map", ""); err != nil {
		t.Fatal(err)
	}
	if res := admin.remove("/api/panel/roles/" + name); res.status != 200 {
		t.Fatalf("delete an unused role: %d %s", res.status, res.body)
	}
	if auth.ValidRole(name) {
		t.Error("the deleted role is still known")
	}
	if left, err := gdb.ListRolePermissions(name); err != nil || len(left) != 0 {
		t.Errorf("the deleted role's permissions stayed: %v %v", left, err)
	}
	if !strings.Contains(strings.Join(w.auditRows(), "\n"), "role_deleted|Role Night shift ("+name+"), which had ") {
		t.Errorf("no audit entry of the delete in %v", w.auditRows())
	}

	for _, builtIn := range []string{"operator", "super_admin"} {
		if res := admin.remove("/api/panel/roles/" + builtIn); res.status != 400 || !strings.Contains(res.body, "role_built_in") {
			t.Errorf("delete %s: %d %s", builtIn, res.status, res.body)
		}
		if res := admin.patch("/api/panel/roles/"+builtIn, `{"label":"Mine"}`); res.status != 400 {
			t.Errorf("rename %s: %d %s", builtIn, res.status, res.body)
		}
	}
}

// TestCustomRoleTakesLegalHold: recording.hold, which only the super
// admins hold by default, can be given to a custom role like any other
// permission. The role then sets holds and a role without it is refused.
// A Global admin lacks it.
func TestCustomRoleTakesLegalHold(t *testing.T) {
	w, _ := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	if res := admin.get("/api/panel/roles"); res.status != 200 || !strings.Contains(res.body, `"recording.hold"`) {
		t.Fatalf("the role list doesn't offer recording.hold: %d %s", res.status, res.body)
	}
	keeper := createRole(t, admin, `{"label":"Records keeper","permissions":["recording.view","recording.hold"]}`)
	reader := createRole(t, admin, `{"label":"Records reader","permissions":["recording.view"]}`)
	for role, want := range map[string]bool{keeper: true, reader: false, "global_admin": false} {
		got, err := w.s.Deps().Access.RoleHasEffectivePermission(context.Background(), role, "recording.hold")
		if err != nil || got != want {
			t.Errorf("%s has recording.hold: %v %v, want %v", role, got, err, want)
		}
	}

	// The hold route asks for recording.hold before it looks for the
	// recording: the keeper gets to the lookup, the reader is refused
	body := `{"reason":"Case 1"}`
	keeperAgent := w.account(42, keeper)
	if res := keeperAgent.do("PUT", "/api/recordings/rec-none/hold", body, "Content-Type", "application/json", "X-CSRF-Token", keeperAgent.csrf()); res.status != 404 || !strings.Contains(res.body, "recording_not_found") {
		t.Errorf("keeper: %d %s, want 404 recording_not_found", res.status, res.body)
	}
	readerAgent := w.account(43, reader)
	if res := readerAgent.do("PUT", "/api/recordings/rec-none/hold", body, "Content-Type", "application/json", "X-CSRF-Token", readerAgent.csrf()); res.status != 403 {
		t.Errorf("reader: %d %s, want 403", res.status, res.body)
	}
}

// TestCustomRoleTakesPersonalData: user.personal_data, which only the
// super admins hold by default, can be given to a custom role. The role
// then gets past the permission check of the personal data routes, a role
// without it is refused, and a Global admin lacks it.
func TestCustomRoleTakesPersonalData(t *testing.T) {
	w, _ := roleWorld(t)
	admin := w.agent().signIn("super_admin")
	if res := admin.get("/api/panel/roles"); res.status != 200 || !strings.Contains(res.body, `"user.personal_data"`) {
		t.Fatalf("the role list doesn't offer user.personal_data: %d %s", res.status, res.body)
	}
	officer := createRole(t, admin, `{"label":"Privacy officer","permissions":["user.view","user.personal_data"]}`)
	viewer := createRole(t, admin, `{"label":"People viewer","permissions":["user.view"]}`)
	for role, want := range map[string]bool{officer: true, viewer: false, "global_admin": false} {
		got, err := w.s.Deps().Access.RoleHasEffectivePermission(context.Background(), role, "user.personal_data")
		if err != nil || got != want {
			t.Errorf("%s has user.personal_data: %v %v, want %v", role, got, err, want)
		}
	}

	// The check asks for user.personal_data before it looks for the
	// account: the officer gets to the lookup, the viewer is refused
	if res := w.account(44, officer).get("/api/users/999999/personal-data"); res.status != 404 {
		t.Errorf("officer: %d %s, want 404", res.status, res.body)
	}
	if res := w.account(45, viewer).get("/api/users/999999/personal-data"); res.status != 403 {
		t.Errorf("viewer: %d %s, want 403", res.status, res.body)
	}
}
