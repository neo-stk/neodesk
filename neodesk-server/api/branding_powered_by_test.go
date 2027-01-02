package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/poweredby"
	"github.com/neo-stk/neodesk/neodesk-server/gate"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// rawBranding is GET /api/branding as a client reads it: the JSON, so a
// field that is missing shows as missing.
func rawBranding(t *testing.T, srv *Server, ifNoneMatch string) (int, string, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/branding", nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	srv.handleGetBranding(rec, req)
	fields := map[string]any{}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, rec.Header().Get("ETag"), fields
}

// The branding a desktop client is sent names the mode and says whether
// the client must show the "Powered by NeoDesk" badge. Custom mode sends
// the badge as required; NeoDesk mode sends the defaults and no badge.
func TestClientBrandingCarriesModeAndBadge(t *testing.T) {
	t.Cleanup(func() { poweredby.Decide(nil) })
	poweredby.Decide(nil)
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")

	// An untouched server
	_, untouchedETag, got := rawBranding(t, srv, "")
	if got["mode"] != "neodesk" || got["powered_by"] != false || got["revision"] != "0" || got["company_name"] != "NeoDesk" {
		t.Errorf("an untouched server: mode %v, powered_by %v, revision %v, company %v", got["mode"], got["powered_by"], got["revision"], got["company_name"])
	}
	apply, _ := json.Marshal(got["profiles"].(map[string]any)["neodesk"].(map[string]any)["apply"])
	var applied []string
	_ = json.Unmarshal(apply, &applied)
	if !slices.Contains(applied, "powered_by") || !slices.Contains(applied, "company_name") {
		t.Errorf("the fields a NeoDesk client applies: %v, want powered_by among them", applied)
	}

	// Custom mode on a server whose client branding was never saved (its
	// console's settings made it custom at the upgrade): the badge is
	// required, and the answer is not the one the client has cached
	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	code, customETag, got := rawBranding(t, srv, untouchedETag)
	if code != http.StatusOK {
		t.Fatalf("a client with the validator of NeoDesk mode got %d in custom mode, want the new answer", code)
	}
	if got["mode"] != "custom" || got["powered_by"] != true {
		t.Errorf("custom mode: mode %v, powered_by %v", got["mode"], got["powered_by"])
	}
	if got["revision"] == "0" || got["revision"] == "" || customETag == untouchedETag {
		t.Errorf("custom mode without a saved client branding: revision %v, ETag %s (NeoDesk mode had %s): a client would take it for no branding", got["revision"], customETag, untouchedETag)
	}
	if code, _, _ := rawBranding(t, srv, customETag); code != http.StatusNotModified {
		t.Errorf("the same answer again: %d, want 304", code)
	}

	// With the hoster's values
	storeClientBranding(t, database)
	_, storedETag, got := rawBranding(t, srv, customETag)
	if got["mode"] != "custom" || got["powered_by"] != true || got["company_name"] != "Nordlicht IT" || got["revision"] != "1764000000000" {
		t.Errorf("custom mode with stored values: %v", got)
	}
	// Enrollment and pairing send the same object
	enrolled := srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding
	if enrolled.Mode != "custom" || !enrolled.PoweredBy {
		t.Errorf("enrollment: mode %q, powered_by %v", enrolled.Mode, enrolled.PoweredBy)
	}

	// NeoDesk mode: the defaults, no badge, and again a new answer
	if err := database.SetConfig(brandmode.Key, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	code, _, got = rawBranding(t, srv, storedETag)
	if code != http.StatusOK || got["mode"] != "neodesk" || got["powered_by"] != false || got["company_name"] != "NeoDesk" || got["revision"] != "0" {
		t.Errorf("NeoDesk mode with stored values: %d %v", code, got)
	}
	if enrolled := srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding; enrolled.Mode != "neodesk" || enrolled.PoweredBy {
		t.Errorf("enrollment in NeoDesk mode: mode %q, powered_by %v", enrolled.Mode, enrolled.PoweredBy)
	}
	// What the settings page reads names the mode too
	if stored := srv.storedBrandingConfig(); stored.Mode != "neodesk" || stored.PoweredBy || stored.CompanyName != "Nordlicht IT" {
		t.Errorf("stored branding in NeoDesk mode: mode %q, powered_by %v, company %q", stored.Mode, stored.PoweredBy, stored.CompanyName)
	}
}

// The field is the server's decision. A server that may hide the badge and
// does sends false in custom mode, and the answer's validator changes with
// it, so clients drop the badge.
func TestClientBrandingBadgeFollowsTheServersAnswer(t *testing.T) {
	t.Cleanup(func() { poweredby.Decide(nil) })
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")
	storeClientBranding(t, database)
	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}

	// The console in this process answers
	shown := true
	poweredby.Decide(func() bool { return shown })
	_, yes, got := rawBranding(t, srv, "")
	if got["powered_by"] != true {
		t.Fatalf("the console says yes: powered_by %v", got["powered_by"])
	}
	shown = false
	code, no, got := rawBranding(t, srv, yes)
	if code != http.StatusOK || got["powered_by"] != false || got["mode"] != "custom" || no == yes {
		t.Errorf("the console says no: %d, powered_by %v, mode %v, ETag %s (was %s)", code, got["powered_by"], got["mode"], no, yes)
	}
	if got["company_name"] != "Nordlicht IT" {
		t.Errorf("without the badge the hoster's branding is still sent: %v", got["company_name"])
	}

	// No console: the gate decides
	poweredby.Decide(nil)
	if _, _, got := rawBranding(t, srv, ""); got["powered_by"] != true {
		t.Errorf("no console, gate closed: powered_by %v", got["powered_by"])
	}
	t.Run("gate open", func(t *testing.T) {
		gate.OpenHidePoweredBy(t)
		if _, _, got := rawBranding(t, srv, ""); got["powered_by"] != false {
			t.Errorf("no console, gate open: powered_by %v", got["powered_by"])
		}
	})
}
