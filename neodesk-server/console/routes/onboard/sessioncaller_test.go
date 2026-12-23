package onboard_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// askName is POST /api/nd/session/caller with the receiver's device token.
func (rc *receiver) askName(session string, https bool) answer {
	rc.w.t.Helper()
	h := []string{"Authorization", "Bearer " + rc.token, "X-Device-Id", rc.device}
	if https {
		h = append(h, "X-Forwarded-Proto", "https")
	}
	return rc.w.app().do(http.MethodPost, "/api/nd/session/caller", callerBody(session), h...)
}

// TestSessionCallerNamesTheAccount: NeoDesk Desktop let a browser viewer
// in with the device password the console stored and asks who it is. The
// server names the account that opened the relay session, without the
// rules of unattended access and without an audit entry, once per relay
// session, only over HTTPS and with the device's token (#673).
func TestSessionCallerNamesTheAccount(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		suffix := strings.ReplaceAll(t.Name(), "/", "-")
		rc := w.newReceiver(t, "623456782")

		viewer := "named-" + suffix
		liveRelay(t, viewer, "panel-web-remote", rc.device, 5, "console-1")
		refusedName := func(why string, res answer, reason string) {
			t.Helper()
			if res.status != http.StatusConflict || str(res.json(t), "error") != "not_confirmed" || str(res.json(t), "reason") != reason {
				t.Errorf("%s: %d %s, want 409 not_confirmed %s", why, res.status, res.body, reason)
			}
		}
		refusedName("plain HTTP", rc.askName(viewer, false), "not_https")
		res := rc.askName(viewer, true)
		if res.status != http.StatusOK {
			t.Fatalf("the browser viewer: %d %s", res.status, res.body)
		}
		got := res.json(t)
		if got["confirmed"] != true || str(got, "helper") != "Olga Operator" || str(got, "helper_username") != "e2e_operator" ||
			str(got, "via") != "console" || str(got, "session") != viewer {
			t.Fatalf("the browser viewer: %s", res.body)
		}
		if n := auditCount(t, sdb, "unattended_session_started", 5); n != 0 {
			t.Errorf("naming the caller wrote %d unattended entries", n)
		}
		refusedName("the same relay session again", rc.askName(viewer, true), "already_used")
		refusedName("no relay session", rc.askName("nothing-"+suffix, true), "session_not_open")

		other := w.newReceiver(t, "623456783")
		stolen := "stolen-" + suffix
		liveRelay(t, stolen, "panel-web-remote", rc.device, 5, "console-1")
		refusedName("another device's relay session", other.askName(stolen, true), "session_not_open")

		noToken := w.app().do(http.MethodPost, "/api/nd/session/caller", callerBody(stolen), "X-Forwarded-Proto", "https")
		if noToken.status != http.StatusUnauthorized {
			t.Errorf("without a device token: %d %s", noToken.status, noToken.body)
		}
	})
}

// TestSessionCallerForTheAllowPrompt: before the person at the computer
// allows a caller, the server names only an account that may connect to
// the device (#1184).
func TestSessionCallerForTheAllowPrompt(t *testing.T) {
	sdb := storetest.Migrated(t)
	w := newWorld(t, sdb)
	rc := w.newReceiver(t, "623456784")
	ask := func(session string) answer {
		body := strings.TrimSuffix(callerBody(session), "}") + `,"prompt":true}`
		return w.app().do(http.MethodPost, "/api/nd/session/caller", body,
			"Authorization", "Bearer "+rc.token, "X-Device-Id", rc.device, "X-Forwarded-Proto", "https")
	}
	may, mayNot := "prompt-may-"+t.Name(), "prompt-may-not-"+t.Name()
	liveRelay(t, may, "panel-web-remote", rc.device, 5, "console-1")
	liveRelay(t, mayNot, "panel-web-remote", rc.device, 6, "console-6")
	if res := ask(may); res.status != http.StatusOK || str(res.json(t), "helper") != "Olga Operator" {
		t.Errorf("an account that may connect: %d %s", res.status, res.body)
	}
	if res := ask(mayNot); res.status != http.StatusConflict || str(res.json(t), "reason") != "no_permission" {
		t.Errorf("an account without Connect to devices: %d %s, want 409 no_permission", res.status, res.body)
	}
}
