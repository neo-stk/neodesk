package api

import (
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/poweredby"
	"github.com/neo-stk/neodesk/neodesk-server/gate"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// The page a browser shows at the end of a desktop client's sign-in
// carries the badge, in its dark file, when the server's pages do: the
// console's answer when one runs, and without a console custom branding
// mode on a server that may not hide the badge.
func TestClientOIDCResultPagePoweredBy(t *testing.T) {
	t.Cleanup(func() { poweredby.Decide(nil) })
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")
	page := func() string {
		w := httptest.NewRecorder()
		srv.writeClientOIDCResultPage(w, true, "You can close this window.")
		return w.Body.String()
	}
	dark := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(poweredby.DarkSVG)
	light := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(poweredby.LightSVG)
	has := func(what string, want bool) {
		t.Helper()
		body := page()
		if !strings.Contains(body, "You can close this window.") {
			t.Fatalf("%s: the page lost its message: %s", what, body)
		}
		got := strings.Contains(body, `<a href="https://neode.sk"`) && strings.Contains(body, dark)
		if got != want || strings.Contains(body, light) || !want && strings.Contains(body, "neode.sk") {
			t.Errorf("%s: badge %v, want %v (the light file on the dark page: %v)", what, got, want, strings.Contains(body, light))
		}
	}

	// No console in this process: the mode decides
	poweredby.Decide(nil)
	has("no console, an untouched server", false)
	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	has("no console, custom mode", true)
	if err := database.SetConfig(brandmode.Key, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	has("no console, NeoDesk mode", false)

	// A console in this process: its answer, whatever this side reads
	shown := true
	poweredby.Decide(func() bool { return shown })
	has("the console says yes", true)
	shown = false
	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	has("the console says no", false)

	// A server that may hide the badge and has no console to say whether
	// it does shows none
	poweredby.Decide(nil)
	t.Run("gate open", func(t *testing.T) {
		gate.OpenHidePoweredBy(t)
		has("no console, custom mode, gate open", false)
	})
	has("no console, custom mode, gate closed again", true)
}
