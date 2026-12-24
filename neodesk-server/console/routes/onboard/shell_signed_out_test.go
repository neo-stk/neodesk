package onboard_test

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// loginWindow is a managed Mac whose app asks at the login window.
type loginWindow struct {
	*receiver
	key ed25519.PrivateKey
}

// newManagedMac enrolls a Mac whose background service has an approved key
// and names the account its shell runs as.
func (w *world) newManagedMac(t *testing.T, device, shellUser string) *loginWindow {
	t.Helper()
	public, _, _ := ed25519.GenerateKey(nil)
	service, key, _ := ed25519.GenerateKey(nil)
	if err := w.gdb.UpsertPeer(&db.Peer{ID: device, Hostname: "front-desk", Status: "ONLINE", PK: public}); err != nil {
		t.Fatal(err)
	}
	record, _ := json.Marshal(map[string]any{
		"approved": map[string]any{"key": base64.StdEncoding.EncodeToString(service), "device_key": base64.StdEncoding.EncodeToString(public)},
		"shell":    map[string]any{"user": shellUser, "root": false},
	})
	if err := w.gdb.SetConfig("device_service_key_"+device, string(record)); err != nil {
		t.Fatal(err)
	}
	token, err := w.deps.Authn.IssueDeviceToken(context.Background(), device, "test")
	if err != nil || token == "" {
		t.Fatalf("device token: %q %v", token, err)
	}
	return &loginWindow{receiver: &receiver{w: w, device: device, token: token}, key: key}
}

func (m *loginWindow) send(session, kind, challenge, proof string) answer {
	m.w.t.Helper()
	body, _ := json.Marshal(map[string]any{"session": session, "secret": callerSecret(session), "kind": kind,
		"signed_out": true, "challenge": challenge, "proof": proof})
	return m.w.app().do(http.MethodPost, "/api/nd/shell/caller", string(body),
		"Authorization", "Bearer "+m.token, "X-Device-Id", m.device, "X-Forwarded-Proto", "https")
}

// askSignedOut asks, signs the challenge as the Mac's root service does, and
// asks again.
func (m *loginWindow) askSignedOut(session, kind string) answer {
	m.w.t.Helper()
	first := m.send(session, kind, "", "")
	if first.status != http.StatusConflict || str(first.json(m.w.t), "error") != "proof_required" {
		return first
	}
	challenge := str(first.json(m.w.t), "challenge")
	secret := sha256.Sum256([]byte(callerSecret(session)))
	proof := ed25519.Sign(m.key, hybrid.Frame("neodesk shell caller", []byte(challenge), secret[:]))
	return m.send(session, kind, challenge, base64.StdEncoding.EncodeToString(proof))
}

// At the login window of a managed Mac (#1283) the server vouches under the
// shell's rules, once the Mac's organization switched it on and the approved
// service signed for the session. Each missing piece refuses with its reason.
func TestShellCallerAtAMacsLoginWindow(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		keys, err := crypto.GenerateKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		w.apiSrv.SetKeyPair(keys)
		suffix := strings.ReplaceAll(t.Name(), "/", "-")
		session := func(name, device string, account int64) string {
			id := name + "-" + suffix
			liveRelay(t, id, "panel-web-remote", device, account, "console-"+name)
			return id
		}
		on := map[string]string{"security": `{"allow_shell_signed_out":true}`}

		mac := w.newManagedMac(t, "923456781", "ops")
		w.inOrg(t, mac.device, on)
		for _, kind := range []string{"terminal", "files"} {
			id := session(kind, mac.device, 1)
			res := mac.askSignedOut(id, kind)
			got := res.json(t)
			if res.status != http.StatusOK || got["vouched"] != true || str(got, "run_as") != "ops" || str(got, "kind") != kind || str(got, "session") != id {
				t.Fatalf("%s: %d %s", kind, res.status, res.body)
			}
			refusedWith(t, kind+" a second time", mac.askSignedOut(id, kind), "already_used")
		}
		var details string
		if err := sdb.QueryRow(context.Background(), `SELECT details FROM audit_log WHERE action = 'shell_session_started'`).Scan(&details); err != nil || !strings.Contains(details, "run_as=ops") || !strings.Contains(details, "signed_in=nobody") {
			t.Errorf("start entry: %q %v", details, err)
		}

		refusedWith(t, "the app of a signed-in person, which has no signature", mac.askShell(session("person", mac.device, 1), "terminal"), "not_headless")
		refusedWith(t, "a direct connection", mac.askSignedOut("direct-"+suffix, "terminal"), "session_not_open")
		refusedWith(t, "an account that may open no shell", mac.askSignedOut(session("noright", mac.device, 6), "terminal"), "no_permission")

		off := w.newManagedMac(t, "923456782", "ops")
		w.inOrg(t, off.device, nil)
		refusedWith(t, "switched off", off.askSignedOut(session("off", off.device, 1), "files"), "signed_out_off")

		nobody := w.newManagedMac(t, "923456783", "")
		w.inOrg(t, nobody.device, on)
		refusedWith(t, "no account", nobody.askSignedOut(session("nobody", nobody.device, 1), "terminal"), "no_shell_user")

		waiting := w.newManagedMac(t, "923456784", "ops")
		w.inOrg(t, waiting.device, on)
		if err := w.gdb.DeleteConfig("device_service_key_" + waiting.device); err != nil {
			t.Fatal(err)
		}
		refusedWith(t, "no approved key", waiting.askSignedOut(session("waiting", waiting.device, 1), "terminal"), "no_approved_key")

		root := w.newManagedMac(t, "923456785", "root")
		w.inOrg(t, root.device, on)
		refusedWith(t, "root without the Mac's word", root.askSignedOut(session("root", root.device, 1), "terminal"), "root_not_allowed")

		noShell := w.newManagedMac(t, "923456786", "ops")
		w.inOrg(t, noShell.device, map[string]string{"security": `{"allow_shell_signed_out":true,"allow_shell":false}`})
		refusedWith(t, "no shells at all", noShell.askSignedOut(session("noshell", noShell.device, 1), "terminal"), "shell_off")
	})
}
