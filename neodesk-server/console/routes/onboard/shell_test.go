package onboard_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	onboardroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// newHeadless enrolls device as NeoDesk's service-only package: a peer
// row, a device token and the verified identity its signed heartbeat
// leaves, with the account its shell runs as ("" for none).
func (w *world) newHeadless(t *testing.T, device, shellUser string) *receiver {
	t.Helper()
	if err := w.gdb.UpsertPeer(&db.Peer{ID: device, Hostname: "db-01", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	identity := `{"product_sku":"neodesk-headless","conn_mode":"","capabilities":null,"schema":0,"shell_user":"` + shellUser + `"}`
	if err := w.gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: device, Kind: db.VerifiedIdentityKind, Status: "ok",
		CollectedAt: httpx.TimeOf(time.Now()), Payload: identity}); err != nil {
		t.Fatalf("identity: %v", err)
	}
	return &receiver{w: w, device: device, token: w.tokenOf(t, device)}
}

// askShell is POST /api/nd/shell/caller over HTTPS for a kind.
func (rc *receiver) askShell(session, kind string) answer {
	rc.w.t.Helper()
	return rc.askShellOver("https", session, kind)
}

func (rc *receiver) askShellOver(scheme, session, kind string) answer {
	rc.w.t.Helper()
	body := `{"session":"` + session + `","secret":"` + callerSecret(session) + `","kind":"` + kind + `"}`
	return rc.w.app().do(http.MethodPost, "/api/nd/shell/caller", body,
		"Authorization", "Bearer "+rc.token, "X-Device-Id", rc.device, "X-Forwarded-Proto", scheme)
}

// TestShellCallerVouchesUnderTheShellRules (A282): a device without a
// desktop asks about a relayed terminal or file caller. The server vouches
// for both only with Open a shell on devices and a shell user (files run
// as the shell account, A283), names the account the shell runs as,
// writes the start before it answers and the end with its duration, and
// marks the connection session with the kind. Session approval and the
// schedule don't count; a device with a desktop is never vouched for here.
func TestShellCallerVouchesUnderTheShellRules(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		suffix := strings.ReplaceAll(t.Name(), "/", "-")
		rc := w.newHeadless(t, "723456781", "ops")
		// ask_always and no unattended access: they don't apply to a server
		w.inOrg(t, rc.device, map[string]string{"connection": `{"mode":"ask_always"}`})

		admin := "admin-" + suffix
		liveRelay(t, admin, "panel-web-remote", rc.device, 1, "console-1")
		res := rc.askShell(admin, "terminal")
		if res.status != http.StatusOK {
			t.Fatalf("the admin's terminal: %d %s", res.status, res.body)
		}
		got := res.json(t)
		if got["vouched"] != true || str(got, "kind") != "terminal" || str(got, "run_as") != "ops" ||
			str(got, "helper_username") != "e2e_admin" || str(got, "via") != "console" || str(got, "session") != admin {
			t.Fatalf("the admin's terminal: %s", res.body)
		}
		var details string
		if err := sdb.QueryRow(context.Background(), `SELECT details FROM audit_log WHERE action = 'shell_session_started' AND target_user_id = 1`).Scan(&details); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(details, "Shell session to device "+rc.device+" started") || !strings.Contains(details, "run_as=ops") || !strings.Contains(details, "relay_session="+admin) {
			t.Errorf("start entry: %q", details)
		}
		sessions, err := w.gdb.ListPeerConnectionSessions(rc.device, 10)
		if err != nil || len(sessions) != 1 || sessions[0].Kind != "terminal" || sessions[0].Username != "e2e_admin" {
			t.Errorf("connection session: %+v %v", sessions, err)
		}
		w.deps.Unattended.End(admin)
		if err := sdb.QueryRow(context.Background(), `SELECT details FROM audit_log WHERE action = 'shell_session_ended' AND target_user_id = 1`).Scan(&details); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(details, "duration_s=") || !strings.Contains(details, "run_as=ops") {
			t.Errorf("end entry: %q", details)
		}

		// The operator has Connect to devices but not Open a shell: no
		// terminal and no files
		opTerm := "op-term-" + suffix
		liveRelay(t, opTerm, "panel-web-remote", rc.device, 5, "console-2")
		refusedWith(t, "the operator's terminal", rc.askShell(opTerm, "terminal"), "no_permission")
		opFiles := "op-files-" + suffix
		liveRelay(t, opFiles, "panel-web-remote", rc.device, 5, "console-3")
		refusedWith(t, "the operator's files", rc.askShell(opFiles, "files"), "no_permission")
		if n := auditCount(t, sdb, "shell_caller_refused", 5); n != 2 {
			t.Errorf("refusal entries: %d, want 2", n)
		}
		adminFiles := "admin-files-" + suffix
		liveRelay(t, adminFiles, "panel-web-remote", rc.device, 1, "console-4")
		res = rc.askShell(adminFiles, "files")
		if res.status != http.StatusOK || str(res.json(t), "kind") != "files" || str(res.json(t), "run_as") != "ops" {
			t.Fatalf("the admin's files: %d %s", res.status, res.body)
		}
		if n := auditCount(t, sdb, "headless_files_started", 1); n != 1 {
			t.Errorf("file session entries: %d, want 1", n)
		}

		// A kind the route doesn't know
		if res := rc.askShell("x-"+suffix, "screen"); res.status != http.StatusBadRequest {
			t.Errorf("an unknown kind: %d %s", res.status, res.body)
		}
	})
}

// TestShellCallerRefusals (A282): plain HTTP, the organization's shell settings, a
// device without a shell user, a device with a desktop and the allowed
// operators each refuse with their reason.
func TestShellCallerRefusals(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		suffix := strings.ReplaceAll(t.Name(), "/", "-")
		session := func(name string, device string) string {
			id := name + "-" + suffix
			liveRelay(t, id, "panel-web-remote", device, 1, "console-"+name)
			return id
		}

		off := w.newHeadless(t, "823456781", "ops")
		w.inOrg(t, off.device, map[string]string{
			"security": `{"allow_shell":false}`,
			"features": `{"allow_file_transfer":false}`,
		})
		refusedWith(t, "shell off", off.askShell(session("off", off.device), "terminal"), "shell_off")
		refusedWith(t, "files off", off.askShell(session("filesoff", off.device), "files"), "files_off")

		pw := w.newHeadless(t, "823456782", "ops")
		w.inOrg(t, pw.device, map[string]string{"security": `{"shell_login":"device_password"}`})
		refusedWith(t, "device password", pw.askShell(session("pw", pw.device), "terminal"), "password_login")

		nouser := w.newHeadless(t, "823456783", "")
		refusedWith(t, "no shell user", nouser.askShell(session("nouser", nouser.device), "terminal"), "no_shell_user")

		ops := w.newHeadless(t, "823456784", "ops")
		w.inOrg(t, ops.device, map[string]string{"security": `{"allowed_operators":["someone_else"]}`})
		refusedWith(t, "not an allowed operator", ops.askShell(session("ops", ops.device), "terminal"), "operator_not_allowed")

		plain := w.newHeadless(t, "823456786", "ops")
		id := session("plain", plain.device)
		refusedWith(t, "over plain HTTP", plain.askShellOver("http", id, "terminal"), "not_https")
		if res := plain.askShell(id, "terminal"); res.status != http.StatusOK {
			t.Errorf("the same session over HTTPS: %d %s", res.status, res.body)
		}

		desk := w.newReceiver(t, "823456785")
		refusedWith(t, "a device with a desktop", desk.askShell(session("desk", desk.device), "terminal"), "not_headless")
	})
}

// TestShellFilesDecidesLikeTheVouch: the browser's bridge asks for an
// account with Open a shell on devices alone whether it opens a device's
// files. It gets the answer the device would get, before a session exists:
// yes without a desktop, no with one, for a device the server knows nothing
// of, without a shell user, with files off for the organization or for the
// account, and without the permission.
func TestShellFilesDecidesLikeTheVouch(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		ctx := context.Background()
		ask := func(what string, account int64, device, want string) {
			t.Helper()
			got, err := onboardroutes.ShellFiles(w.deps)(ctx, account, device)
			if err != nil || got != want {
				t.Errorf("%s: %q %v, want %q", what, got, err, want)
			}
		}
		server := w.newHeadless(t, "923456781", "ops")
		ask("without a desktop", 1, server.device, "")
		ask("an account without the permission", 5, server.device, "no_permission")
		ask("an account that is gone", 987654, server.device, "no_permission")
		ask("with a desktop", 1, w.newReceiver(t, "923456782").device, "not_headless")
		ask("a device the server doesn't know", 1, "923456789", "not_headless")
		ask("without a shell user", 1, w.newHeadless(t, "923456783", "").device, "no_shell_user")
		off := w.newHeadless(t, "923456784", "ops")
		w.inOrg(t, off.device, map[string]string{"features": `{"allow_file_transfer":false}`})
		ask("files off for the organization", 1, off.device, "files_off")
	})
}
