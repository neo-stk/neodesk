package users_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/admintoken"
	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/recordings"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/users"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// pdPassword is the password every account of a personal data test has.
const pdPassword = "correct horse battery"

// The secrets the test accounts get: none may be in an export.
const (
	pdTOTPSecret    = "JBSWY3DPEHPK3PXPTOTPSECRET"
	pdRecoveryCode  = "rc-hash-4f1a9e"
	pdClientToken   = "client-token-value-8a6f2e"
	pdClientHash    = "client-token-hash-77c1d0"
	pdPasskeyKey    = "cGstc2VjcmV0LTkxYmU"
	pdPasskeyRecord = `{"publicKey":"` + pdPasskeyKey + `="}`
	pdCredentialID  = "credential-id-3c55aa"
)

// pdWorld is a console whose accounts have pdPassword, with the operator
// (e2e_operator, id 5) as the person: a profile, secrets, an API token,
// a client sign-in, a passkey, audit entries, a session, a ticket, chat
// messages and a recording.
type pdWorld struct {
	*routetest.World
	// apiToken is the operator's API token, shown once at its making
	apiToken string
	hash     string
}

const pdOperator int64 = 5

func newPDWorld(t *testing.T, o routetest.Options) *pdWorld {
	t.Helper()
	w := &pdWorld{World: routetest.New(t, o)}
	ctx := context.Background()
	hash, err := w.Server.Deps().Authn.HashPassword(ctx, pdPassword)
	if err != nil {
		t.Fatal(err)
	}
	w.hash = hash
	exec(t, w.World, `UPDATE users SET password_hash = ?`, hash)
	exec(t, w.World, `UPDATE users SET email = 'olga@example.test', first_name = 'Olga', last_name = 'Operova', totp_secret = ?, totp_recovery_codes = ? WHERE id = ?`,
		pdTOTPSecret, `["`+pdRecoveryCode+`"]`, pdOperator)
	creator := admintoken.Creator{ID: pdOperator, Username: "e2e_operator", Holds: func(string) bool { return true }}
	secret, _, err := w.Server.Deps().AdminTokens.Create(ctx, creator, admintoken.Input{
		Name: "nightly script", Permissions: []string{auth.PermDeviceView}, ReadOnly: true, ExpiresAt: time.Now().Add(24 * time.Hour),
	}, auth.AllPermissions)
	if err != nil {
		t.Fatal(err)
	}
	w.apiToken = secret
	exec(t, w.World, `INSERT INTO access_tokens (token, token_hash, user_id, expires_at, ip_address) VALUES (?, ?, ?, '2099-01-01', '198.51.100.7')`,
		pdClientToken, pdClientHash, pdOperator)
	exec(t, w.World, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, name, record, created_ms) VALUES (?, ?, 'desk.example.test', 'Olga laptop', ?, 1700000000000)`,
		pdOperator, pdCredentialID, pdPasskeyRecord)
	// The operator acts, an admin acts on the operator, and an entry of
	// someone else names the operator in its details only
	exec(t, w.World, `INSERT INTO audit_log (user_id, action, details, ip_address) VALUES (?, 'device_edited', 'Olga Operova renamed device 900100001', '203.0.113.5')`, pdOperator)
	exec(t, w.World, `INSERT INTO audit_log (user_id, action, details, ip_address, target_user_id) VALUES (1, 'user_updated', 'Changed e2e_operator: email olga@example.test', '192.0.2.1', ?)`, pdOperator)
	exec(t, w.World, `INSERT INTO audit_log (user_id, action, details, ip_address) VALUES (6, 'note', 'Asked e2e_operator about the printer; e2e_operatorx is someone else', '192.0.2.9')`)
	exec(t, w.World, `INSERT INTO tickets (title, created_by, assigned_to, status) VALUES ('Printer jams', 'e2e_operator', 'e2e_viewer', 'open')`)
	exec(t, w.World, `INSERT INTO tickets (title, created_by, assigned_to, status) VALUES ('VPN slow', 'e2e_viewer', 'e2e_operator', 'closed')`)
	exec(t, w.World, `INSERT INTO ticket_comments (ticket_id, author, body) VALUES ((SELECT id FROM tickets WHERE title = 'VPN slow'), 'e2e_operator', 'Rebooted the router')`)
	exec(t, w.World, `INSERT INTO saved_reports (title, report_type, created_by) VALUES ('Weekly', 'devices', 'e2e_operator')`)
	// A direct conversation with the admin, a support conversation, and a
	// group the operator is a member of
	pdMessage(t, w.World, "dm:1:5", 5, "Olga Operova", "lunch at noon?")
	pdMessage(t, w.World, "dm:1:5", 1, "Admin", "sure")
	pdMessage(t, w.World, "900100001", 5, "Olga Operova", "Your printer is fixed")
	pdMessage(t, w.World, "group:ab12", 1, "Admin", "team meeting moved")
	exec(t, w.World, `INSERT INTO chat_conversations (id, kind, created_by) VALUES ('group:ab12', 'group', 1)`)
	exec(t, w.World, `INSERT INTO chat_members (conversation_id, account_id) VALUES ('group:ab12', 1), ('group:ab12', ?)`, pdOperator)
	exec(t, w.World, `INSERT INTO chat_reactions (message_id, who, who_name, emoji, at_ms) VALUES ((SELECT MIN(id) FROM chat_messages WHERE conversation_id = '900100001'), 'u:5', 'Olga Operova', '👍', 1)`)
	exec(t, w.World, `INSERT INTO chat_reads (conversation_id, reader, last_read_id, read_ms) VALUES ('group:ab12', 'u:5', 1, 1)`)
	exec(t, w.World, `INSERT INTO chat_canned (owner_id, title, body, created_by, updated_ms) VALUES (?, 'Mine', 'My canned reply', ?, 1)`, pdOperator, pdOperator)
	pdRecording(t, w.World, "aa11aa11aa11aa11", pdOperator, "e2e_operator")
	pdRecording(t, w.World, "bb22bb22bb22bb22", 6, "e2e_viewer")
	// A strategy is assigned by the account's guid, also after a rename
	exec(t, w.World, `UPDATE users SET guid = 'guid-olga' WHERE id = ?`, pdOperator)
	exec(t, w.World, `INSERT INTO strategies (guid, name) VALUES ('st-field', 'Field staff')`)
	exec(t, w.World, `INSERT INTO strategy_assignments (target_type, target_key, strategy_guid) VALUES ('user', 'guid-olga', 'st-field'), ('user', 'guid-other', 'st-other')`)
	return w
}

func pdMessage(t *testing.T, w *routetest.World, conv string, from int64, name, text string) {
	t.Helper()
	exec(t, w, `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text, from_kind, from_user_id, created_ms) VALUES (?, 'operator', ?, '', ?, 'user', ?, 1)`,
		conv, name, text, from)
}

func pdRecording(t *testing.T, w *routetest.World, id string, user int64, name string) {
	t.Helper()
	exec(t, w, `INSERT INTO recording_recordings (id, device_id, device_name, kind, source, format, user_id, username, state, started_ms, last_ms, storage)
		VALUES (?, '900100001', 'Front desk', 'session', 'viewer', 'webm', ?, ?, 'done', 1700000000000, 1700000060000, 'local')`, id, user, name)
}

// pdBody is the body of an export or an erasure.
func pdBody(password, recordings string) string {
	m := map[string]string{"password": password}
	if recordings != "" {
		m["recordings"] = recordings
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// unzip reads the files of a ZIP.
func unzip(t *testing.T, body string) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		out[f.Name] = string(b)
	}
	return out
}

// The export holds a file per part with the operator's data in it, and
// none of its secrets. It writes an audit entry about the account.
func TestPersonalDataExport(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) { personalDataExport(t, newPDWorld(t, routetest.Options{DB: db})) })
}

func personalDataExport(t *testing.T, w *pdWorld) {
	admin := w.As("admin")
	got := admin.Do("POST", "/api/users/5/personal-data/export", pdBody(pdPassword, ""))
	if got.Status != http.StatusOK || got.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("export: %d %s %.300s", got.Status, got.Header.Get("Content-Type"), got.Body)
	}
	if cd := got.Header.Get("Content-Disposition"); !strings.Contains(cd, "neodesk-personal-data-5.zip") {
		t.Errorf("file name: %s", cd)
	}
	files := unzip(t, got.Body)
	want := map[string][]string{
		"README.txt":         {"account 5 (e2e_operator)", "sign-in.json", "recordings.json"},
		"account.json":       {`"username": "e2e_operator"`, `"email": "olga@example.test"`, `"first_name": "Olga"`},
		"memberships.json":   {`"organizations"`, `"user_groups"`, `"strategy_guid": "st-field"`},
		"sign-in.json":       {`"password_set": true`, `"authenticator_app"`, `"Olga laptop"`, `"nightly script"`, `"198.51.100.7"`},
		"audit-log.json":     {"Olga Operova renamed device 900100001", "Changed e2e_operator: email"},
		"sessions.json":      {`"console_sessions"`},
		"recordings.json":    {`"aa11aa11aa11aa11"`, `"Front desk"`, `"started_at": "2023-11-14T22:13:20.000Z"`, `"size_bytes": 0`},
		"tickets.json":       {"Printer jams", "VPN slow", "Rebooted the router"},
		"chat.json":          {"lunch at noon?", "sure", "Your printer is fixed", "team meeting moved", "My canned reply", "👍"},
		"other-records.json": {`"saved_reports"`},
	}
	for name, parts := range want {
		body, ok := files[name]
		if !ok {
			t.Errorf("the export has no %s: %v", name, slices.Collect(maps.Keys(files)))
			continue
		}
		for _, part := range parts {
			if !strings.Contains(body, part) {
				t.Errorf("%s lacks %q:\n%s", name, part, body)
			}
		}
	}
	if strings.Contains(files["memberships.json"], "st-other") {
		t.Error("the export holds another account's strategy")
	}
	if strings.Contains(files["recordings.json"], "bb22bb22bb22bb22") {
		t.Error("the export holds another account's recording")
	}
	var tokenHash string
	if err := w.DB.QueryRow(context.Background(), `SELECT token_hash FROM admin_tokens WHERE user_id = ?`, pdOperator).Scan(&tokenHash); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(slices.Collect(maps.Values(files)), "\n")
	for what, secret := range map[string]string{
		"the password hash": w.hash, "the TOTP secret": pdTOTPSecret, "a recovery code": pdRecoveryCode,
		"the API token": w.apiToken, "the API token's hash": tokenHash, "the client token": pdClientToken,
		"the client token's hash": pdClientHash, "the passkey's public key": pdPasskeyKey, "the passkey credential": pdCredentialID,
	} {
		if secret != "" && strings.Contains(all, secret) {
			t.Errorf("the export holds %s", what)
		}
	}
	if actor, target, details, found := auditAbout(t, w.World, "personal_data_exported"); !found || actor != 1 || target != pdOperator || details != "Exported the personal data of account 5" {
		t.Errorf("audit: %v %d %d %q", found, actor, target, details)
	}
}

// Erasing keeps the records with their text and takes the person out of
// them, deletes what was the person's own, and writes one audit entry
// that names the account's ID and not its name.
func TestErasure(t *testing.T) {
	storetest.EachOrigin(t, func(t *testing.T, db *store.DB, _ storetest.Origin) {
		erasure(t, newPDWorld(t, routetest.Options{DB: db}), "keep")
	})
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		erasure(t, newPDWorld(t, routetest.Options{DB: db}), "delete")
	})
}

func erasure(t *testing.T, w *pdWorld, choice string) {
	// The operator put another account's recording under legal hold: the
	// hold stays without the name
	exec(t, w.World, `UPDATE recording_recordings SET hold_ms = 1700000100000, hold_reason = 'Case 7', hold_by = 'e2e_operator', hold_by_id = 5 WHERE id = 'bb22bb22bb22bb22'`)
	operator := w.As("operator")
	admin := w.As("admin")
	preview := admin.Do("GET", "/api/users/5/personal-data", "")
	expectHas(t, "check", preview, 200, `"erase":{"allowed":true}`)
	expectHas(t, "check counts", preview, 200, `"recordings":1`)

	got := admin.Do("POST", "/api/users/5/erase", pdBody(pdPassword, choice))
	if got.Status != http.StatusOK {
		t.Fatalf("erase: %d %s", got.Status, got.Body)
	}
	expectHas(t, "erase answer", got, 200, `"direct_conversations":1`)
	ctx := context.Background()
	count := func(query string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := w.DB.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	zero := map[string]string{
		"the account":                 `SELECT COUNT(*) FROM users WHERE id = 5 OR username = 'e2e_operator'`,
		"API tokens":                  `SELECT COUNT(*) FROM admin_tokens WHERE user_id = 5`,
		"client sign-ins":             `SELECT COUNT(*) FROM access_tokens WHERE user_id = 5`,
		"passkeys":                    `SELECT COUNT(*) FROM passkey_credentials WHERE user_id = 5`,
		"the direct conversation":     `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = 'dm:1:5'`,
		"the direct conversation row": `SELECT COUNT(*) FROM chat_conversations WHERE id = 'dm:1:5'`,
		"chat messages by user id":    `SELECT COUNT(*) FROM chat_messages WHERE from_user_id = 5`,
		"chat names":                  `SELECT COUNT(*) FROM chat_messages WHERE from_name = 'Olga Operova'`,
		"reactions":                   `SELECT COUNT(*) FROM chat_reactions WHERE who = 'u:5'`,
		"read marks":                  `SELECT COUNT(*) FROM chat_reads WHERE reader = 'u:5'`,
		"memberships":                 `SELECT COUNT(*) FROM chat_members WHERE account_id = 5`,
		"the strategy assignment":     `SELECT COUNT(*) FROM strategy_assignments WHERE target_key = 'guid-olga'`,
		"canned replies":              `SELECT COUNT(*) FROM chat_canned WHERE owner_id = 5`,
		"tickets by name":             `SELECT COUNT(*) FROM tickets WHERE created_by = 'e2e_operator' OR assigned_to = 'e2e_operator'`,
		"comments by name":            `SELECT COUNT(*) FROM ticket_comments WHERE author = 'e2e_operator'`,
		"saved reports by name":       `SELECT COUNT(*) FROM saved_reports WHERE created_by = 'e2e_operator'`,
		"sessions by user id":         `SELECT COUNT(*) FROM panel_sessions WHERE user_id = 5`,
		"sessions by name":            `SELECT COUNT(*) FROM panel_sessions WHERE username = 'e2e_operator'`,
		"audit entries by":            `SELECT COUNT(*) FROM audit_log WHERE user_id = 5`,
		"audit entries about":         `SELECT COUNT(*) FROM audit_log WHERE target_user_id = 5 AND action <> 'user_erased'`,
		"recordings by user id":       `SELECT COUNT(*) FROM recording_recordings WHERE user_id = 5 OR username = 'e2e_operator'`,
		"audit names":                 `SELECT COUNT(*) FROM audit_log WHERE details LIKE '%e2e_operator %' OR details LIKE '%e2e_operator:%' OR details LIKE '%olga@example.test%' OR details LIKE '%Olga Operova%'`,
		"the operator's address":      `SELECT COUNT(*) FROM audit_log WHERE ip_address = '203.0.113.5'`,
	}
	for what, query := range zero {
		if n := count(query); n != 0 {
			t.Errorf("%s: %d left", what, n)
		}
	}
	stays := map[string]string{
		"another account's strategy":   `SELECT COUNT(*) FROM strategy_assignments WHERE target_key = 'guid-other'`,
		"the support message's text":   `SELECT COUNT(*) FROM chat_messages WHERE text = 'Your printer is fixed' AND from_name = 'Erased account'`,
		"the group's message":          `SELECT COUNT(*) FROM chat_messages WHERE text = 'team meeting moved'`,
		"the ticket opened":            `SELECT COUNT(*) FROM tickets WHERE title = 'Printer jams' AND created_by = 'Erased account'`,
		"the ticket assigned":          `SELECT COUNT(*) FROM tickets WHERE title = 'VPN slow' AND assigned_to = 'Erased account'`,
		"the comment":                  `SELECT COUNT(*) FROM ticket_comments WHERE body = 'Rebooted the router' AND author = 'Erased account'`,
		"the saved report":             `SELECT COUNT(*) FROM saved_reports WHERE title = 'Weekly' AND created_by = 'Erased account'`,
		"the operator's entry":         `SELECT COUNT(*) FROM audit_log WHERE action = 'device_edited' AND details = 'Erased account renamed device 900100001' AND user_id IS NULL`,
		"the admin's entry":            `SELECT COUNT(*) FROM audit_log WHERE action = 'user_updated' AND details = 'Changed Erased account: email Erased account' AND user_id = 1 AND ip_address = '192.0.2.1'`,
		"the entry naming the person":  `SELECT COUNT(*) FROM audit_log WHERE action = 'note' AND details = 'Asked Erased account about the printer; e2e_operatorx is someone else' AND user_id = 6`,
		"the operator's ended session": `SELECT COUNT(*) FROM panel_sessions WHERE username = 'Erased account' AND user_id IS NULL AND ip_address IS NULL`,
		"another account's recording":  `SELECT COUNT(*) FROM recording_recordings WHERE id = 'bb22bb22bb22bb22' AND username = 'e2e_viewer'`,
		"the hold the person set":      `SELECT COUNT(*) FROM recording_recordings WHERE id = 'bb22bb22bb22bb22' AND hold_ms = 1700000100000 AND hold_reason = 'Case 7' AND hold_by = 'Erased account' AND hold_by_id IS NULL`,
	}
	for what, query := range stays {
		if n := count(query); n != 1 {
			t.Errorf("%s: %d rows, want 1", what, n)
		}
	}
	kept := count(`SELECT COUNT(*) FROM recording_recordings WHERE id = 'aa11aa11aa11aa11' AND user_id IS NULL AND username = ''`)
	if want := map[string]int64{"keep": 1, "delete": 0}[choice]; kept != want || count(`SELECT COUNT(*) FROM recording_recordings WHERE id = 'aa11aa11aa11aa11'`) != want {
		t.Errorf("recordings %s: %d kept without the name", choice, kept)
	}
	// The operator's session ended with the erasure
	if res := operator.Do("GET", "/api/users/5/personal-data", ""); res.Status != http.StatusUnauthorized {
		t.Errorf("the erased account's session: %d", res.Status)
	}
	actor, target, details, found := auditAbout(t, w.World, "user_erased")
	if !found || actor != 1 || target != pdOperator || !strings.HasPrefix(details, "Erased account 5 and its personal data") ||
		strings.Contains(details, "e2e_operator") || strings.Contains(details, "Olga") {
		t.Errorf("audit: %v %d %d %q", found, actor, target, details)
	}
}

// Who may export and erase: user.personal_data (super admins only, unless
// a role is given it), never with an API token, never without the step-up,
// never one's own account or the last Super admin. A refusal changes
// nothing.
func TestPersonalDataRefusals(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		personalDataRefusals(t, newPDWorld(t, routetest.Options{DB: db, Roles: routetest.Overrides{"global_admin": {"user.personal_data": true}}}))
	})
}

func personalDataRefusals(t *testing.T, w *pdWorld) {
	admin := w.As("admin")
	stillThere := func(what string) {
		t.Helper()
		if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM users WHERE id = 6`); n != "1" {
			t.Fatalf("%s erased the account", what)
		}
	}
	for _, role := range []string{"viewer", "operator"} {
		expect(t, role+" check", w.As(role).Do("GET", "/api/users/6/personal-data", ""), 403, "")
		expect(t, role+" export", w.As(role).Do("POST", "/api/users/6/personal-data/export", pdBody(pdPassword, "")), 403, "")
		expect(t, role+" erase", w.As(role).Do("POST", "/api/users/6/erase", pdBody(pdPassword, "keep")), 403, "")
	}
	stillThere("a role without the permission")
	// A role given the permission may erase an account it may change
	expectHas(t, "global admin check", w.As("global_admin").Do("GET", "/api/users/6/personal-data", ""), 200, `"erase":{"allowed":true}`)

	expectHas(t, "check", admin.Do("GET", "/api/users/6/personal-data", ""), 200, `"needs":{"password":true,"code":false`)
	expectHas(t, "no password", admin.Do("POST", "/api/users/6/erase", `{"recordings":"keep"}`), 400, `"code":"personal_data_password_required"`)
	expectHas(t, "wrong password", admin.Do("POST", "/api/users/6/erase", pdBody("not it", "keep")), 400, `"code":"personal_data_wrong_password"`)
	expectHas(t, "wrong password export", admin.Do("POST", "/api/users/6/personal-data/export", pdBody("not it", "")), 400, `"code":"personal_data_wrong_password"`)
	expectHas(t, "no recordings choice", admin.Do("POST", "/api/users/6/erase", pdBody(pdPassword, "")), 400, `"code":"personal_data_recordings_choice"`)
	expectHas(t, "another recordings choice", admin.Do("POST", "/api/users/6/erase", pdBody(pdPassword, "archive")), 400, `"code":"personal_data_recordings_choice"`)
	stillThere("a failed step-up")
	if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM login_attempts WHERE username = 'e2e_admin'`); n == "0" {
		t.Error("a wrong password is no failed sign-in")
	}

	// An API token, even one with the permission, gets no export
	creator := admintoken.Creator{ID: 1, Username: "e2e_admin", Holds: func(string) bool { return true }}
	secret, _, err := w.Server.Deps().AdminTokens.Create(context.Background(), creator, admintoken.Input{
		Name: "cli", Permissions: auth.AllPermissions, ExpiresAt: time.Now().Add(time.Hour),
	}, auth.AllPermissions)
	if err != nil {
		t.Fatal(err)
	}
	bearer := w.SignedOut()
	for _, call := range []struct{ method, path, body string }{
		{"POST", "/api/users/6/personal-data/export", pdBody(pdPassword, "")},
		{"POST", "/api/users/6/erase", pdBody(pdPassword, "keep")},
	} {
		got := bearer.Do(call.method, call.path, call.body, "Authorization", "Bearer "+secret)
		expectHas(t, "token "+call.path, got, 403, `"code":"personal_data_token"`)
	}
	stillThere("an API token")

	// Not one's own account; the export of it is fine
	expectHas(t, "self", admin.Do("POST", "/api/users/1/erase", pdBody(pdPassword, "keep")), 400, `"code":"personal_data_self"`)
	if got := admin.Do("POST", "/api/users/1/personal-data/export", pdBody(pdPassword, "")); got.Status != http.StatusOK {
		t.Errorf("own export: %d %.200s", got.Status, got.Body)
	}
	// Not an account with more rights than the caller's
	expectHas(t, "role above", w.As("global_admin").Do("POST", "/api/users/1/erase", pdBody(pdPassword, "keep")), 403, `"code":"personal_data_role_above_own"`)
	// Not the last Super admin that can sign in: e2e_admin is disabled,
	// so e2e_super_admin is the last
	exec(t, w.World, `UPDATE users SET disabled = `+w.DB.Pick("1", "TRUE")+` WHERE id = 1`)
	expectHas(t, "last super admin", admin.Do("POST", "/api/users/2/erase", pdBody(pdPassword, "keep")), 400, `"code":"personal_data_last_admin"`)
	if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM users WHERE id = 2`); n != "1" {
		t.Fatal("the last Super admin was erased")
	}
	if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM audit_log WHERE action = 'user_erased'`); n != "0" {
		t.Error("a refused erasure wrote an audit entry")
	}
}

// A recording of the person's sessions under legal hold stops the
// erasure, whichever the recordings choice: the check and the refusal
// list it with its device, time and reason, and nothing changes.
func TestErasureStopsAtHeldRecordings(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: db})
		exec(t, w.World, `UPDATE recording_recordings SET hold_ms = 1700000100000, hold_reason = 'Case 42', hold_by = 'e2e_admin', hold_by_id = 1 WHERE id = 'aa11aa11aa11aa11'`)
		admin := w.As("admin")
		held := `"held":[{"id":"aa11aa11aa11aa11","device_id":"900100001","device_name":"Front desk","started_at":"2023-11-14T22:13:20.000Z","reason":"Case 42","by":"e2e_admin"}]`
		check := admin.Do("GET", "/api/users/5/personal-data", "")
		expectHas(t, "check", check, 200, `"erase":{"allowed":false,"code":"personal_data_held"`)
		expectHas(t, "check list", check, 200, held)
		expectHas(t, "export of a held account", check, 200, `"export":{"allowed":true}`)
		for _, choice := range []string{"delete", "keep"} {
			got := admin.Do("POST", "/api/users/5/erase", pdBody(pdPassword, choice))
			expectHas(t, choice, got, 409, `"code":"personal_data_held"`)
			expectHas(t, choice+" list", got, 409, held)
		}
		if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM users WHERE id = 5`); n != "1" {
			t.Fatal("a held recording let the account be erased")
		}
		if by := text(t, w.World, `SELECT username FROM recording_recordings WHERE id = 'aa11aa11aa11aa11'`); by != "e2e_operator" {
			t.Errorf("the held recording changed: %q", by)
		}
		if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM audit_log WHERE action = 'user_erased' OR details LIKE 'Erased account%'`); n != "0" {
			t.Error("a refused erasure changed the audit log")
		}
		// Lifting the hold lets it go on
		exec(t, w.World, `UPDATE recording_recordings SET hold_ms = NULL WHERE id = 'aa11aa11aa11aa11'`)
		expectHas(t, "after the hold", admin.Do("POST", "/api/users/5/erase", pdBody(pdPassword, "keep")), 200, `"success":true`)
	})
}

// TestErasureRechecksHoldsAtTheErasure: a legal hold set on one of the
// person's recordings after the checks of an erasure passed, before the
// recordings are deleted or lose the account, stops the erasure with the
// 409 and the list: the held recording keeps its media and its owner,
// and the account and the audit log stay as they were.
func TestErasureRechecksHoldsAtTheErasure(t *testing.T) {
	for _, choice := range []string{"delete", "keep"} {
		t.Run(choice, func(t *testing.T) {
			storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
				w := newPDWorld(t, routetest.Options{DB: db})
				recs := w.Server.Deps().Recordings
				users.SetBeforeErase(func(r *http.Request) {
					rec, err := recs.Get(r.Context(), "aa11aa11aa11aa11")
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err := recs.Hold(r.Context(), rec, "Case 43", recordings.HoldBy{Name: "e2e_admin", ID: 1}); err != nil {
						t.Fatal(err)
					}
				})
				t.Cleanup(func() { users.SetBeforeErase(nil) })
				got := w.As("admin").Do("POST", "/api/users/5/erase", pdBody(pdPassword, choice))
				expectHas(t, "erasure", got, 409, `"code":"personal_data_held"`)
				expectHas(t, "list", got, 409, `"held":[{"id":"aa11aa11aa11aa11","device_id":"900100001","device_name":"Front desk","started_at":"2023-11-14T22:13:20.000Z","reason":"Case 43","by":"e2e_admin"}]`)
				if by := text(t, w.World, `SELECT COALESCE(CAST(user_id AS TEXT), '') || ' ' || username FROM recording_recordings WHERE id = 'aa11aa11aa11aa11'`); by != "5 e2e_operator" {
					t.Errorf("the held recording lost its owner: %q", by)
				}
				if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM users WHERE id = 5`); n != "1" {
					t.Error("the account was erased past a hold")
				}
				if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM access_tokens WHERE user_id = 5`); n != "1" {
					t.Error("the refused erasure took the client sign-ins")
				}
				if n := text(t, w.World, `SELECT CAST(COUNT(*) AS TEXT) FROM audit_log WHERE action = 'user_erased'`); n != "0" {
					t.Error("a refused erasure wrote user_erased")
				}
			})
		})
	}
}

// pdFields gives the person's world device fields with values: a personal
// text field, a personal choice field of several values and a restricted
// personal field set by the operator, a field that is no personal data
// set by the operator, and a value of the personal text field another
// account set.
func pdFields(t *testing.T, w *pdWorld) {
	t.Helper()
	ctx := context.Background()
	fields := w.Server.Deps().DeviceFields
	yes := true
	create := func(in devicefields.Input) *devicefields.Field {
		t.Helper()
		f, err := fields.Create(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	badge := create(devicefields.Input{Key: new("badge"), Label: new("Badge number"), Type: new("text"), Personal: &yes})
	shifts := create(devicefields.Input{Key: new("shifts"), Label: new("Shifts"), Type: new("choice"), Personal: &yes, Multiple: &yes,
		Choices: &[]devicefields.ChoiceInput{{Label: "Early"}, {Label: "Late"}}})
	secret := create(devicefields.Input{Key: new("home_phone"), Label: new("Home phone"), Type: new("text"), Personal: &yes, Restricted: &yes})
	asset := create(devicefields.Input{Key: new("asset"), Label: new("Asset tag"), Type: new("text")})
	set := func(f *devicefields.Field, device string, v any, by int64) {
		t.Helper()
		p, err := f.Parse(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fields.Write(ctx, []devicefields.Set{{Field: f, DeviceID: device, Value: p}}, by); err != nil {
			t.Fatal(err)
		}
	}
	set(badge, "900100001", "B-1701", pdOperator)
	set(shifts, "900100001", []any{"Early", "Late"}, pdOperator)
	set(secret, "900100001", "+49 30 5550123", pdOperator)
	set(asset, "900100001", "ASSET-4711", pdOperator)
	set(badge, "900100002", "B-9999", 6)
}

// The export lists the values the person set of the personal fields the
// caller sees, with field, device, value as text and time, and counts
// the others; values of other fields and values others set are not in
// it.
func TestPersonalDataExportHasPersonalFieldValues(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: db, Roles: routetest.Overrides{"global_admin": {"user.personal_data": true, "device.fields_restricted": false}}})
		pdFields(t, w)
		got := w.As("admin").Do("POST", "/api/users/5/personal-data/export", pdBody(pdPassword, ""))
		if got.Status != http.StatusOK {
			t.Fatalf("export: %d %.300s", got.Status, got.Body)
		}
		files := unzip(t, got.Body)
		var listed []map[string]any
		if err := json.Unmarshal([]byte(files["device-fields.json"]), &listed); err != nil {
			t.Fatalf("device-fields.json: %v\n%s", err, files["device-fields.json"])
		}
		byKey := map[string]map[string]any{}
		for _, v := range listed {
			byKey[v["field_key"].(string)] = v
		}
		if len(listed) != 3 || len(byKey) != 3 {
			t.Errorf("values %v, want badge, shifts and home_phone", listed)
		}
		if v := byKey["badge"]; v["label"] != "Badge number" || v["device_id"] != "900100001" || v["value"] != "B-1701" || v["updated_ms"].(float64) <= 0 {
			t.Errorf("badge %v", v)
		}
		if v := byKey["shifts"]; v["value"] != "Early; Late" {
			t.Errorf("shifts %v", v)
		}
		if v := byKey["home_phone"]; v["value"] != "+49 30 5550123" {
			t.Errorf("home_phone %v", v)
		}
		all := strings.Join(slices.Collect(maps.Values(files)), "\n")
		for what, value := range map[string]string{"the field that is no personal data": "ASSET-4711", "another account's value": "B-9999"} {
			if strings.Contains(all, value) {
				t.Errorf("the export holds %s", what)
			}
		}
		if !strings.Contains(files["README.txt"], "device-fields.json") {
			t.Error("README.txt doesn't list device-fields.json")
		}
		if !strings.Contains(files["other-records.json"], `"device_field_values"`) || !strings.Contains(files["other-records.json"], `"rows": 4`) {
			t.Errorf("other-records.json doesn't count the four values:\n%s", files["other-records.json"])
		}

		// A caller without the restricted fields gets the export without them
		got = w.As("global_admin").Do("POST", "/api/users/5/personal-data/export", pdBody(pdPassword, ""))
		if got.Status != http.StatusOK {
			t.Fatalf("export by the global admin: %d %.300s", got.Status, got.Body)
		}
		body := unzip(t, got.Body)["device-fields.json"]
		if strings.Contains(body, "home_phone") || strings.Contains(body, "5550123") || !strings.Contains(body, "B-1701") {
			t.Errorf("export by a caller without restricted fields:\n%s", body)
		}
	})
}

// Erasing the account keeps the device field values it set, of every
// field, set by no one.
func TestErasureKeepsFieldValuesWithoutTheAccount(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: db})
		pdFields(t, w)
		admin := w.As("admin")
		expectHas(t, "check counts", admin.Do("GET", "/api/users/5/personal-data", ""), 200, `"other_records":5`)
		got := admin.Do("POST", "/api/users/5/erase", pdBody(pdPassword, "keep"))
		if got.Status != http.StatusOK {
			t.Fatalf("erase: %d %s", got.Status, got.Body)
		}
		for query, want := range map[string]string{
			`SELECT CAST(COUNT(*) AS TEXT) FROM device_field_values WHERE updated_by_id = 5`:                                   "0",
			`SELECT CAST(COUNT(*) AS TEXT) FROM device_field_values WHERE updated_by_id IS NULL AND device_id = '900100001'`:   "4",
			`SELECT CAST(COUNT(*) AS TEXT) FROM device_field_values WHERE value IN ('B-1701', 'ASSET-4711', '+49 30 5550123')`: "3",
			`SELECT CAST(COUNT(*) AS TEXT) FROM device_field_values WHERE updated_by_id = 6 AND value = 'B-9999'`:              "1",
		} {
			if n := text(t, w.World, query); n != want {
				t.Errorf("%s: %s, want %s", query, n, want)
			}
		}
	})
}

// What a fleet workflow's schedule did for the account names it as
// "schedule:<name>": the export counts those rows, and the erasure leaves
// "schedule:Erased account" in their place, so no name stays and the
// tasks no longer run for anyone (#502).
func TestErasureTakesTheScheduleName(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: storetest.Prepare(t, db, storetest.GoServerFirst)})
		admin := w.As("admin")
		others := func() int64 {
			t.Helper()
			got := admin.Do("GET", "/api/users/5/personal-data", "")
			m := regexp.MustCompile(`"other_records":(\d+)`).FindStringSubmatch(got.Body)
			if got.Status != http.StatusOK || m == nil {
				t.Fatalf("personal data: %d %s", got.Status, got.Body)
			}
			n, _ := strconv.ParseInt(m[1], 10, 64)
			return n
		}
		base := others()
		exec(t, w.World, `INSERT INTO fleet_tasks (name, created_by) VALUES ('Delayed step', 'schedule:e2e_operator'), ('Other', 'schedule:e2e_operatorx')`)
		exec(t, w.World, `INSERT INTO fleet_workflow_runs (workflow_id, started_by) VALUES (1, 'schedule:e2e_operator')`)
		if n := others(); n != base+2 {
			t.Errorf("the personal data counts %d other records, want %d with the two schedule rows", n, base+2)
		}
		if got := admin.Do("POST", "/api/users/5/erase", pdBody(pdPassword, "keep")); got.Status != http.StatusOK {
			t.Fatalf("erase: %d %s", got.Status, got.Body)
		}
		ctx := context.Background()
		count := func(query string) int64 {
			t.Helper()
			var n int64
			if err := w.DB.QueryRow(ctx, query).Scan(&n); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return n
		}
		for query, want := range map[string]int64{
			`SELECT COUNT(*) FROM fleet_tasks WHERE created_by = 'schedule:e2e_operator'`:           0,
			`SELECT COUNT(*) FROM fleet_workflow_runs WHERE started_by = 'schedule:e2e_operator'`:   0,
			`SELECT COUNT(*) FROM fleet_tasks WHERE created_by = 'schedule:Erased account'`:         1,
			`SELECT COUNT(*) FROM fleet_workflow_runs WHERE started_by = 'schedule:Erased account'`: 1,
			`SELECT COUNT(*) FROM fleet_tasks WHERE created_by = 'schedule:e2e_operatorx'`:          1,
		} {
			if n := count(query); n != want {
				t.Errorf("%s: %d, want %d", query, n, want)
			}
		}
	})
}

// A name with a capital umlaut is found in the entries of others too, on
// both databases.
func TestErasureFindsANameWithAnUmlaut(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: db})
		exec(t, w.World, `UPDATE users SET username = 'Änne' WHERE id = ?`, pdOperator)
		exec(t, w.World, `INSERT INTO audit_log (user_id, action, details) VALUES (6, 'umlaut', 'Asked Änne about the printer')`)
		if got := w.As("admin").Do("POST", "/api/users/5/erase", pdBody(pdPassword, "keep")); got.Status != http.StatusOK {
			t.Fatalf("erase: %d %s", got.Status, got.Body)
		}
		if got := text(t, w.World, `SELECT details FROM audit_log WHERE action = 'umlaut'`); got != "Asked Erased account about the printer" {
			t.Errorf("the entry after the erasure: %q", got)
		}
	})
}

// Erasing takes the person out of audit entries the hash chain sealed
// already. The chain's check still passes, counts those entries as
// changed by the erasure, and still names an entry changed by hand.
func TestErasureKeepsTheAuditChainCheckable(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newPDWorld(t, routetest.Options{DB: db})
		ctx := context.Background()
		if _, err := auditlog.Seal(ctx, w.DB); err != nil {
			t.Fatal(err)
		}
		if rep, err := auditlog.Verify(ctx, w.DB); err != nil || !rep.OK {
			t.Fatalf("before the erasure: %+v %v", rep, err)
		}
		if got := w.As("admin").Do("POST", "/api/users/5/erase", pdBody(pdPassword, "delete")); got.Status != http.StatusOK {
			t.Fatalf("erase: %d %s", got.Status, got.Body)
		}
		rep, err := auditlog.Verify(ctx, w.DB)
		if err != nil || !rep.OK {
			t.Fatalf("after the erasure: %+v %v", rep, err)
		}
		// The operator's entry, the admin's entry about it and the note naming it
		if rep.Redacted < 3 {
			t.Errorf("redacted entries: %d, want at least 3", rep.Redacted)
		}
		exec(t, w.World, `UPDATE audit_log SET details = 'changed by hand' WHERE action = 'device_edited'`)
		exec(t, w.World, `UPDATE audit_log SET chain_redacted = NULL WHERE action = 'device_edited'`)
		if rep, err := auditlog.Verify(ctx, w.DB); err != nil || rep.OK || rep.Problem == nil || rep.Problem.Reason != "changed" {
			t.Errorf("an entry changed by hand: %+v %v", rep, err)
		}
	})
}
