package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// pngOfSize is a PNG signature followed by filler, n bytes in all.
func pngOfSize(n int) []byte {
	out := make([]byte, n)
	copy(out, pngSignature)
	for i := len(pngSignature); i < n; i++ {
		out[i] = byte(i)
	}
	return out
}

func saveClientBrandingBody(t *testing.T, srv *Server, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/branding", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleSaveBranding(rec, req)
	return rec
}

func storedIcon(t *testing.T, database db.Database) string {
	t.Helper()
	v, _ := database.GetConfig("branding_icon")
	return v
}

// The square icon goes to desktop clients in custom mode, as
// {"mime":"image/png","data_base64":...}, and not in NeoDesk mode; the
// settings page reads the stored one in both.
func TestClientBrandingSendsTheIcon(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")
	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}

	// No icon stored: the field is left out
	if _, _, got := rawBranding(t, srv, ""); got["icon"] != nil {
		t.Errorf("no icon stored: icon %v, want none", got["icon"])
	}

	icon := base64.StdEncoding.EncodeToString(pngOfSize(64))
	if rec := saveClientBrandingBody(t, srv, map[string]any{"icon": map[string]string{"mime": "image/png", "data_base64": icon}}); rec.Code != http.StatusOK {
		t.Fatalf("save of a PNG icon: %d %s", rec.Code, rec.Body.String())
	}
	_, _, got := rawBranding(t, srv, "")
	want := map[string]any{"mime": "image/png", "data_base64": icon}
	if g, _ := json.Marshal(got["icon"]); string(g) != string(must(json.Marshal(want))) {
		t.Errorf("custom mode: icon %s, want %s", g, must(json.Marshal(want)))
	}
	apply, _ := json.Marshal(got["profiles"].(map[string]any)["neodesk"].(map[string]any)["apply"])
	var applied []string
	_ = json.Unmarshal(apply, &applied)
	if !slices.Contains(applied, "icon") {
		t.Errorf("the fields a NeoDesk client applies: %v, want icon among them", applied)
	}
	// Enrollment and pairing send the same object
	if enrolled := srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding; enrolled.Icon == nil || enrolled.Icon.DataBase64 != icon || enrolled.Icon.Mime != "image/png" {
		t.Errorf("enrollment in custom mode: icon %+v", enrolled.Icon)
	}

	// NeoDesk mode: no icon, though one is stored
	if err := database.SetConfig(brandmode.Key, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	if _, _, got := rawBranding(t, srv, ""); got["icon"] != nil {
		t.Errorf("NeoDesk mode: icon %v, want none", got["icon"])
	}
	if enrolled := srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding; enrolled.Icon != nil {
		t.Errorf("enrollment in NeoDesk mode: icon %+v, want none", enrolled.Icon)
	}
	if stored := srv.storedBrandingConfig(); stored.Icon == nil || stored.Icon.DataBase64 != icon {
		t.Errorf("stored branding in NeoDesk mode: icon %+v", stored.Icon)
	}

	// clear_icon removes it
	if rec := saveClientBrandingBody(t, srv, map[string]any{"clear_icon": true}); rec.Code != http.StatusOK {
		t.Fatalf("clear_icon: %d %s", rec.Code, rec.Body.String())
	}
	if v := storedIcon(t, database); v != "" {
		t.Errorf("after clear_icon: branding_icon %q", v)
	}
	if stored := srv.storedBrandingConfig(); stored.Icon != nil {
		t.Errorf("after clear_icon: icon %+v", stored.Icon)
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// A save takes a PNG icon only: by the mime it names and by its bytes,
// at most 512 KiB decoded. Anything else is refused with 400 and leaves
// the stored icon as it was.
func TestClientBrandingRefusesIconsThatAreNoPNG(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")

	kept := base64.StdEncoding.EncodeToString(pngOfSize(32))
	if rec := saveClientBrandingBody(t, srv, map[string]any{"icon": map[string]string{"mime": "image/png", "data_base64": kept}}); rec.Code != http.StatusOK {
		t.Fatalf("save of a PNG icon: %d %s", rec.Code, rec.Body.String())
	}
	before := storedIcon(t, database)

	jpeg := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'})
	svg := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))
	for _, tc := range []struct {
		name string
		icon map[string]string
	}{
		{"JPEG", map[string]string{"mime": "image/jpeg", "data_base64": jpeg}},
		{"SVG", map[string]string{"mime": "image/svg+xml", "data_base64": svg}},
		{"JPEG named a PNG", map[string]string{"mime": "image/png", "data_base64": jpeg}},
		{"SVG named a PNG", map[string]string{"mime": "image/png", "data_base64": svg}},
		{"PNG one byte over 512 KiB", map[string]string{"mime": "image/png", "data_base64": base64.StdEncoding.EncodeToString(pngOfSize(brandingMaxLogoBytes + 1))}},
		{"PNG without mime", map[string]string{"data_base64": kept}},
		{"not base64", map[string]string{"mime": "image/png", "data_base64": "%%%"}},
	} {
		rec := saveClientBrandingBody(t, srv, map[string]any{"company_name": "Refused Ltd", "icon": tc.icon})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", tc.name, rec.Code, rec.Body.String())
		}
		if got := storedIcon(t, database); got != before {
			t.Errorf("%s: the stored icon changed to %.60q", tc.name, got)
		}
		if name, _ := database.GetConfig("branding_company_name"); name == "Refused Ltd" {
			t.Errorf("%s: the refused save stored its other fields", tc.name)
		}
	}

	// A PNG of exactly 512 KiB is taken
	atLimit := base64.StdEncoding.EncodeToString(pngOfSize(brandingMaxLogoBytes))
	if rec := saveClientBrandingBody(t, srv, map[string]any{"icon": map[string]string{"mime": "image/png", "data_base64": atLimit}}); rec.Code != http.StatusOK {
		t.Errorf("a PNG of 512 KiB: %d %.200s", rec.Code, rec.Body.String())
	}
}

// A logo and an icon at their limits save together in one body, and both
// reach the clients.
func TestClientBrandingSavesLogoAndIconAtTheLimit(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")

	big := base64.StdEncoding.EncodeToString(pngOfSize(brandingMaxLogoBytes))
	body := map[string]any{
		"company_name":    strings.Repeat("N", brandingMaxFieldLen),
		"phone":           strings.Repeat("1", brandingMaxFieldLen),
		"email":           "support@nordlicht-it.example",
		"website":         "https://nordlicht-it.example/" + strings.Repeat("p", 400),
		"support_contact": strings.Repeat("S", brandingMaxFieldLen),
		"accent_color":    "#c2410c",
		"logo":            map[string]string{"mime": "image/png", "data_base64": big},
		"icon":            map[string]string{"mime": "image/png", "data_base64": big},
	}
	raw := string(must(json.Marshal(body)))
	if status, answer := asConsole(t, srv, http.MethodPost, "/api/branding", raw); status != http.StatusOK {
		t.Fatalf("logo and icon at their limits from the console: %d %.200s", status, answer)
	}
	if status, answer := listenerCall(t, srv, http.MethodPost, "/api/branding", raw, map[string]string{"X-API-Key": testAPIKey}); status != http.StatusOK {
		t.Fatalf("logo and icon at their limits from the API port: %d %.200s", status, answer)
	}
	stored := srv.storedBrandingConfig()
	if stored.Logo == nil || stored.Logo.DataBase64 != big || stored.Icon == nil || stored.Icon.DataBase64 != big {
		t.Errorf("after the save: logo %t, icon %t, want both", stored.Logo != nil, stored.Icon != nil)
	}
}
