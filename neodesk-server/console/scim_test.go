package console

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scimFixture is a recorded request body of Entra ID or Okta, with the
// ids put in.
func scimFixture(t *testing.T, name string, ids ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("scim", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if len(ids) > 0 {
		s = strings.ReplaceAll(s, "USER_ID", ids[0])
	}
	if len(ids) > 1 {
		s = strings.ReplaceAll(s, "GROUP_ID", ids[1])
	}
	return s
}

func (w *world) number(query string, args ...any) int64 {
	w.t.Helper()
	var n int64
	if err := w.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func scimSend(a *agent, method, target, body string) answer {
	a.w.t.Helper()
	return a.do(method, target, body, "Content-Type", "application/scim+json")
}

func wantStatus(t *testing.T, what string, res answer, status int, contains ...string) answer {
	t.Helper()
	if res.status != status {
		t.Fatalf("%s: %d %s", what, res.status, res.body)
	}
	for _, c := range contains {
		if !strings.Contains(res.body, c) {
			t.Fatalf("%s: no %s in %s", what, c, res.body)
		}
	}
	return res
}

// Only a SCIM token reaches /scim/v2, and it reaches nothing else.
func TestSCIMTokenScope(t *testing.T) {
	w := tokenWorld(t)
	scimTok, _ := w.makeToken("super_admin", `{"name":"Entra ID","scope":"scim","expires_in_days":30}`)
	apiTok, _ := w.makeToken("super_admin", `{"name":"api","permissions":`+allAdmin+`,"read_only":false,"expires_in_days":30}`)
	sc := w.bearer(scimTok)
	if res := wantStatus(t, "service provider config", sc.get("/scim/v2/ServiceProviderConfig"), 200, `"patch":{"supported":true}`); !strings.HasPrefix(res.header.Get("Content-Type"), "application/scim+json") {
		t.Errorf("Content-Type %s", res.header.Get("Content-Type"))
	}
	wantStatus(t, "SCIM token elsewhere", sc.get("/api/zz/seen"), 403, "token_scope")
	wantStatus(t, "SCIM token writes elsewhere", sc.postJSON("/api/users/zz-probe", "{}"), 403, "token_scope")
	wantStatus(t, "API token at SCIM", w.bearer(apiTok).get("/scim/v2/Users"), 403, "token_scope")
	if res := w.agent().get("/scim/v2/Users"); res.status != 401 {
		t.Errorf("no token: %d %s", res.status, res.body)
	}
	if res := w.agent().signIn("super_admin").get("/scim/v2/Users"); res.status != 401 {
		t.Errorf("a browser session: %d %s", res.status, res.body)
	}
	if n := w.number(`SELECT COUNT(*) FROM admin_tokens WHERE scope = 'scim' AND read_only = ?`, false); n != 1 {
		t.Errorf("SCIM tokens that may write: %d", n)
	}
	// A token of the scope may not be asked of another kind
	res := w.agent().signIn("super_admin").post("/api/panel/api-tokens", `{"name":"x","scope":"everything","expires_in_days":1}`)
	wantStatus(t, "unknown scope", res, 400, `"field":"scope"`)
}

// Users as Entra ID and Okta provision them: made with the provider
// "scim", found by userName in any case, changed, never one of another
// kind; deactivating one ends its sessions and tokens at once.
func TestSCIMUsers(t *testing.T) {
	w := tokenWorld(t)
	scimTok, _ := w.makeToken("super_admin", `{"name":"Entra ID","scope":"scim","expires_in_days":30}`)
	sc := w.bearer(scimTok)

	res := wantStatus(t, "create", scimSend(sc, "POST", "/scim/v2/Users", scimFixture(t, "entra/create-user.json")), 201,
		`"userName":"test_user_ab6490ee-1e48-479e-a20b-2d77186b5dd1@contoso.com"`, `"externalId":"0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef"`,
		`"value":"Test_User_fd0ea19b-0eaf-4b21-a1f6-8a85d7a4b2e3@contoso.com"`, `"active":true`)
	id := fmt.Sprint(res.json(t)["id"])
	if !strings.HasSuffix(res.header.Get("Location"), "/scim/v2/Users/"+id) {
		t.Errorf("Location: %s", res.header.Get("Location"))
	}
	if got := w.number(`SELECT COUNT(*) FROM users WHERE id = ? AND auth_provider = 'scim' AND role = 'viewer'`, id); got != 1 {
		t.Error("the account is not a SCIM viewer")
	}
	wantStatus(t, "the same again", scimSend(sc, "POST", "/scim/v2/Users", scimFixture(t, "entra/create-user.json")), 409, `"scimType":"uniqueness"`)
	wantStatus(t, "a password account's name", scimSend(sc, "POST", "/scim/v2/Users", `{"userName":"E2E_Operator"}`), 409, "uniqueness")

	wantStatus(t, "filter", sc.get(`/scim/v2/Users?filter=`+urlEscape(`userName eq "Test_User_AB6490EE-1e48-479e-a20b-2d77186b5dd1@contoso.com"`)), 200, `"totalResults":1`)
	wantStatus(t, "only SSO accounts", sc.get("/scim/v2/Users"), 200, `"totalResults":1`)
	wantStatus(t, "a password account by id", sc.get("/scim/v2/Users/5"), 404)
	wantStatus(t, "an unsupported filter", sc.get(`/scim/v2/Users?filter=`+urlEscape(`userName sw "t"`)), 400, "invalidFilter")

	wantStatus(t, "entra patch", scimSend(sc, "PATCH", "/scim/v2/Users/"+id, scimFixture(t, "entra/patch-replace.json")), 200,
		`"value":"updatedEmail@microsoft.com"`, `"displayName":"Updated Name"`, `"externalId":"ext-2"`)
	wantStatus(t, "rename", scimSend(sc, "PATCH", "/scim/v2/Users/"+id, `{"Operations":[{"op":"replace","path":"userName","value":"other"}]}`), 400, "mutability")

	// An SSO account with a session and an API token
	if _, err := w.db.Exec(context.Background(), `UPDATE users SET auth_provider = 'saml' WHERE id = 4`); err != nil {
		t.Fatal(err)
	}
	signedIn := w.agent().signIn("global_admin")
	gaTok, gaID := w.makeToken("global_admin", `{"name":"script","permissions":["audit.view"],"expires_in_days":30}`)
	wantStatus(t, "before", signedIn.get("/api/auth/verify"), 200)
	wantStatus(t, "token before", w.bearer(gaTok).get("/api/zz/seen"), 200)

	wantStatus(t, "deactivate", scimSend(sc, "PATCH", "/scim/v2/Users/4", scimFixture(t, "entra/patch-deactivate.json")), 200, `"active":false`)
	if res := signedIn.get("/api/auth/verify"); res.status != 401 {
		t.Errorf("the session outlived the deactivation: %d %s", res.status, res.body)
	}
	if res := w.bearer(gaTok).get("/api/zz/seen"); res.status != 401 {
		t.Errorf("the token outlived the deactivation: %d %s", res.status, res.body)
	}
	if n := w.number(`SELECT COUNT(*) FROM admin_tokens WHERE public_id = ? AND revoked_at IS NOT NULL`, gaID); n != 1 {
		t.Error("the token was not revoked")
	}
	wantStatus(t, "reactivate", scimSend(sc, "PATCH", "/scim/v2/Users/4", scimFixture(t, "entra/patch-reactivate.json")), 200, `"active":true`)
	if res := w.bearer(gaTok).get("/api/zz/seen"); res.status != 401 {
		t.Errorf("the token came back with the account: %d", res.status)
	}
	// Okta deactivates with a PATCH without a path, and puts whole users
	wantStatus(t, "okta deactivate", scimSend(sc, "PATCH", "/scim/v2/Users/4", scimFixture(t, "okta/patch-deactivate.json")), 200, `"active":false`)
	okta := wantStatus(t, "okta create", scimSend(sc, "POST", "/scim/v2/Users", scimFixture(t, "okta/create-user.json")), 201, `"displayName":"Test User"`)
	oktaID := fmt.Sprint(okta.json(t)["id"])
	wantStatus(t, "okta put", scimSend(sc, "PUT", "/scim/v2/Users/"+oktaID, scimFixture(t, "okta/put-user.json", oktaID)), 200, `"displayName":"Another User"`)

	rows := strings.Join(w.auditRows(), "\n")
	for _, a := range []string{"scim_user_created|", "scim_user_updated|", "user_disabled|", "user_enabled|"} {
		if !strings.Contains(rows, a) {
			t.Errorf("no %s in the audit log", a)
		}
	}

	wantStatus(t, "delete", sc.do("DELETE", "/scim/v2/Users/"+oktaID, ""), 204)
	wantStatus(t, "deleted", sc.get("/scim/v2/Users/"+oktaID), 404)
	if n := w.number(`SELECT COUNT(*) FROM users WHERE id = ?`, oktaID); n != 0 {
		t.Error("the account is still there")
	}
	// A global admin's SCIM token can't touch a server admin
	if _, err := w.db.Exec(context.Background(), `UPDATE users SET auth_provider = 'oidc' WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(context.Background(), `UPDATE users SET auth_provider = 'local', disabled = ? WHERE id = 4`, false); err != nil {
		t.Fatal(err)
	}
	gaSCIM, _ := w.makeToken("global_admin", `{"name":"ga","scope":"scim","expires_in_days":30}`)
	wantStatus(t, "a higher role", scimSend(w.bearer(gaSCIM), "PATCH", "/scim/v2/Users/3", scimFixture(t, "entra/patch-deactivate.json")), 403)
	wantStatus(t, "a higher role, delete", w.bearer(gaSCIM).do("DELETE", "/scim/v2/Users/3", ""), 403)
	if n := w.number(`SELECT COUNT(*) FROM users WHERE id = 3 AND disabled = ?`, false); n != 1 {
		t.Error("the server admin was changed")
	}
	// Nor its name or address, by PUT or by PATCH
	var name3 string
	if err := w.db.QueryRow(context.Background(), `SELECT username FROM users WHERE id = 3`).Scan(&name3); err != nil {
		t.Fatal(err)
	}
	before := w.number(`SELECT COUNT(*) FROM users WHERE id = 3 AND COALESCE(first_name, '') = '' AND COALESCE(email, '') = ''`)
	wantStatus(t, "a higher role, put", scimSend(w.bearer(gaSCIM), "PUT", "/scim/v2/Users/3",
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"`+name3+`","active":true,"displayName":"Changed by GA","emails":[{"value":"ga@example.invalid","primary":true}]}`), 403)
	wantStatus(t, "a higher role, patch the name", scimSend(w.bearer(gaSCIM), "PATCH", "/scim/v2/Users/3",
		`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"displayName","value":"Changed by GA"}]}`), 403)
	if n := w.number(`SELECT COUNT(*) FROM users WHERE id = 3 AND COALESCE(first_name, '') = '' AND COALESCE(email, '') = ''`); n != before {
		t.Error("the server admin's name or address was changed")
	}
	if n := w.number(`SELECT COUNT(*) FROM users WHERE id = 3 AND first_name = 'Changed by GA'`); n != 0 {
		t.Error("the server admin's name was changed")
	}
	wantStatus(t, "delete a password account", sc.do("DELETE", "/scim/v2/Users/5", ""), 404)
	if n := w.number(`SELECT COUNT(*) FROM users WHERE id = 5`); n != 1 {
		t.Error("SCIM deleted a password account")
	}
}

// Groups: made as user groups, members added and removed the way Entra
// ID and Okta send it, only SCIM-visible accounts as members, renamed,
// deleted with their memberships.
func TestSCIMGroups(t *testing.T) {
	w := tokenWorld(t)
	scimTok, _ := w.makeToken("super_admin", `{"name":"Okta","scope":"scim","expires_in_days":30}`)
	sc := w.bearer(scimTok)
	user := fmt.Sprint(wantStatus(t, "user", scimSend(sc, "POST", "/scim/v2/Users", scimFixture(t, "okta/create-user.json")), 201).json(t)["id"])

	entra := wantStatus(t, "entra group", scimSend(sc, "POST", "/scim/v2/Groups", scimFixture(t, "entra/create-group.json")), 201, `"displayName":"displayName"`)
	gid := fmt.Sprint(entra.json(t)["id"])
	if n := w.number(`SELECT COUNT(*) FROM user_groups WHERE id = ? AND name = 'displayName'`, gid); n != 1 {
		t.Error("no user group")
	}
	wantStatus(t, "okta group", scimSend(sc, "POST", "/scim/v2/Groups", scimFixture(t, "okta/create-group.json")), 201)
	wantStatus(t, "a name taken", scimSend(sc, "POST", "/scim/v2/Groups", `{"displayName":"DISPLAYNAME"}`), 409, "uniqueness")

	wantStatus(t, "entra add", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, scimFixture(t, "entra/patch-group-add.json", user)), 200, `"value":"`+user+`"`)
	wantStatus(t, "the user's groups", sc.get("/scim/v2/Users/"+user), 200, `"display":"displayName"`)
	wantStatus(t, "a password account as member", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, `{"Operations":[{"op":"add","path":"members","value":[{"value":"5"}]}]}`), 400, "invalidValue")
	wantStatus(t, "without members", sc.get("/scim/v2/Groups/"+gid+"?excludedAttributes=members"), 200)
	if res := sc.get("/scim/v2/Groups/" + gid + "?excludedAttributes=members"); strings.Contains(res.body, `"members"`) {
		t.Errorf("members were sent: %s", res.body)
	}
	wantStatus(t, "okta remove", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, scimFixture(t, "okta/patch-group-remove.json", user)), 200, `"members":[]`)
	wantStatus(t, "okta rename", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, scimFixture(t, "okta/patch-group-rename.json", user, gid)), 200, `"displayName":"Test SCIMv2 renamed"`)
	wantStatus(t, "filter", sc.get(`/scim/v2/Groups?filter=`+urlEscape(`displayName eq "test scimv2 renamed"`)), 200, `"totalResults":1`)

	// A password account an administrator added stays in the group
	if _, err := w.db.Exec(context.Background(), `INSERT INTO user_group_members (user_group_id, user_id) VALUES (?, 5)`, gid); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "remove an account SCIM doesn't see", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, `{"Operations":[{"op":"remove","path":"members[value eq \"5\"]"}]}`), 200, `"members":[]`)
	if n := w.number(`SELECT COUNT(*) FROM user_group_members WHERE user_group_id = ? AND user_id = 5`, gid); n != 1 {
		t.Error("the administrator's member left the group")
	}

	// A group an administrator made is not SCIM's
	if _, err := w.db.Exec(context.Background(), `INSERT INTO user_groups (guid, name) VALUES ('g-admin', 'Admins')`); err != nil {
		t.Fatal(err)
	}
	adminGroup := w.number(`SELECT id FROM user_groups WHERE guid = 'g-admin'`)
	wantStatus(t, "an administrator's group", sc.get(fmt.Sprintf("/scim/v2/Groups/%d", adminGroup)), 404)
	wantStatus(t, "delete it", sc.do("DELETE", fmt.Sprintf("/scim/v2/Groups/%d", adminGroup), ""), 404)

	wantStatus(t, "entra add again", scimSend(sc, "PATCH", "/scim/v2/Groups/"+gid, scimFixture(t, "entra/patch-group-add.json", user)), 200)
	wantStatus(t, "delete", sc.do("DELETE", "/scim/v2/Groups/"+gid, ""), 204)
	wantStatus(t, "deleted", sc.get("/scim/v2/Groups/"+gid), 404)
	if n := w.number(`SELECT COUNT(*) FROM user_group_members WHERE user_group_id = ?`, gid); n != 0 {
		t.Error("memberships stayed")
	}
	rows := strings.Join(w.auditRows(), "\n")
	for _, a := range []string{"scim_group_created|", "scim_group_updated|", "scim_group_deleted|"} {
		if !strings.Contains(rows, a) {
			t.Errorf("no %s in the audit log", a)
		}
	}
	_ = http.StatusOK
}

func urlEscape(s string) string {
	return strings.NewReplacer(" ", "%20", `"`, "%22").Replace(s)
}

// Who joins or leaves a user group through SCIM is held to the rule of the
// user groups page: the token's account may change only accounts whose role
// it could give. Accounts of a whole list that stay as they are aren't
// asked about, and the audit log names who joined and left.
func TestSCIMGroupMembersNeedTheRightsOfTheUserGroupsPage(t *testing.T) {
	w := tokenWorld(t)
	add := func(name, role string) string {
		if _, err := w.db.Exec(context.Background(), `INSERT INTO users (username, password_hash, role, auth_provider) VALUES (?, 'x', ?, 'saml')`, name, role); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(w.number(`SELECT id FROM users WHERE username = ?`, name))
	}
	anna, boss := add("anna", "operator"), add("boss", "global_admin")
	global, _ := w.makeToken("global_admin", `{"name":"Global","scope":"scim","expires_in_days":30}`)
	super, _ := w.makeToken("super_admin", `{"name":"Super","scope":"scim","expires_in_days":30}`)
	members := func(ids ...string) string {
		var list []string
		for _, id := range ids {
			list = append(list, `{"value":"`+id+`"}`)
		}
		return `{"displayName":"Support","members":[` + strings.Join(list, ",") + `]}`
	}
	inGroup := func(gid string) int64 {
		return w.number(`SELECT COUNT(*) FROM user_group_members WHERE user_group_id = ?`, gid)
	}
	g, s := w.bearer(global), w.bearer(super)

	wantStatus(t, "a group with an admin", scimSend(g, "POST", "/scim/v2/Groups", members(anna, boss)), 403)
	gid := fmt.Sprint(wantStatus(t, "a group with a technician", scimSend(g, "POST", "/scim/v2/Groups", members(anna)), 201).json(t)["id"])
	wantStatus(t, "add an admin", scimSend(g, "PATCH", "/scim/v2/Groups/"+gid, `{"Operations":[{"op":"add","path":"members","value":[{"value":"`+boss+`"}]}]}`), 403)
	if n := inGroup(gid); n != 1 {
		t.Errorf("%d members after the refused change, want 1", n)
	}
	wantStatus(t, "a super admin's token adds an admin", scimSend(s, "PUT", "/scim/v2/Groups/"+gid, members(anna, boss)), 200)
	wantStatus(t, "the same list again", scimSend(g, "PUT", "/scim/v2/Groups/"+gid, members(anna, boss)), 200)
	wantStatus(t, "take the technician out", scimSend(g, "PUT", "/scim/v2/Groups/"+gid, members(boss)), 200)
	wantStatus(t, "take the admin out", scimSend(g, "PUT", "/scim/v2/Groups/"+gid, members()), 403)
	wantStatus(t, "delete the group", g.do("DELETE", "/scim/v2/Groups/"+gid, ""), 403)
	if n := inGroup(gid); n != 1 {
		t.Errorf("%d members after the refused changes, want 1", n)
	}
	if n := w.number(`SELECT COUNT(*) FROM audit_log WHERE action = 'scim_group_updated' AND details LIKE '%; joined: boss'`); n != 1 {
		t.Errorf("%d audit entries name the account that joined, want 1", n)
	}
	if n := w.number(`SELECT COUNT(*) FROM audit_log WHERE action = 'scim_group_updated' AND details LIKE '%; left: anna'`); n != 1 {
		t.Errorf("%d audit entries name the account that left, want 1", n)
	}
	wantStatus(t, "a super admin's token deletes the group", s.do("DELETE", "/scim/v2/Groups/"+gid, ""), 204)
}
