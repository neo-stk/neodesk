package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// storeClientBranding writes a hoster's client branding into server_config.
func storeClientBranding(t *testing.T, database db.Database) {
	t.Helper()
	for key, value := range map[string]string{
		"branding_company_name":    "Nordlicht IT",
		"branding_phone":           "+49 40 1234",
		"branding_email":           "support@nordlicht-it.example",
		"branding_website":         "https://nordlicht-it.example",
		"branding_accent_color":    "#c2410c",
		"branding_support_contact": "Service desk",
		"branding_colors":          `{"background":"#101010"}`,
		"branding_logo":            `{"mime":"image/png","data_base64":"iVBORw0KGgo="}`,
		"branding_revision":        "1764000000000",
	} {
		if err := database.SetConfig(key, value); err != nil {
			t.Fatal(err)
		}
	}
}

func publicBranding(t *testing.T, srv *Server) BrandingConfig {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handleGetBranding(rec, httptest.NewRequest(http.MethodGet, "/api/branding", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/branding: %d", rec.Code)
	}
	var cfg BrandingConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The client API obeys the mode: NeoDesk mode sends the defaults although
// a hoster's values are stored, and custom mode sends them again.
func TestClientBrandingObeysTheMode(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")
	storeClientBranding(t, database)

	isDefault := func(what string, cfg BrandingConfig) {
		t.Helper()
		if cfg.CompanyName != "NeoDesk" || cfg.AccentColor != "#4f6ef7" || cfg.Phone != "" || cfg.Email != "" || cfg.Website != "" ||
			cfg.SupportContact != "" || cfg.Logo != nil || len(cfg.Colors) != 0 || cfg.Revision != "0" || len(cfg.Profiles.RustDesk.ConfigOptions) != 0 {
			t.Errorf("%s: %+v, want the NeoDesk defaults", what, cfg)
		}
	}
	isCustom := func(what string, cfg BrandingConfig) {
		t.Helper()
		if cfg.CompanyName != "Nordlicht IT" || cfg.AccentColor != "#c2410c" || cfg.Phone != "+49 40 1234" || cfg.Email != "support@nordlicht-it.example" ||
			cfg.Website != "https://nordlicht-it.example" || cfg.SupportContact != "Service desk" || cfg.Logo == nil || cfg.Colors["background"] != "#101010" ||
			cfg.Revision != "1764000000000" || cfg.Profiles.RustDesk.ConfigOptions["display-name"] != "Nordlicht IT" {
			t.Errorf("%s: %+v, want the stored branding", what, cfg)
		}
	}

	// No mode stored (the console never ran): stored values of its own
	// put the server into custom mode
	isCustom("no mode stored", publicBranding(t, srv))

	if err := database.SetConfig(brandmode.Key, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	isDefault("NeoDesk mode, GET /api/branding", publicBranding(t, srv))
	isDefault("NeoDesk mode, enrollment", *srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding)
	if got := srv.clientBrandingModifiedAt(); got != 1 {
		t.Errorf("NeoDesk mode, heartbeat cursor: %d, want 1 (no branding)", got)
	}
	// The settings page still reads what is stored
	rec := httptest.NewRecorder()
	srv.handleGetStoredBranding(rec, httptest.NewRequest(http.MethodGet, "/api/branding/stored", nil))
	var stored BrandingConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.CompanyName != "Nordlicht IT" || stored.Logo == nil || stored.Revision != "1764000000000" {
		t.Errorf("stored branding in NeoDesk mode: %+v", stored)
	}

	if err := database.SetConfig(brandmode.Key, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	isCustom("back in custom mode", publicBranding(t, srv))
	isCustom("custom mode, enrollment", *srv.buildEnrollmentResponse("approved", "DEV1", "standard", "").Branding)
}

// The mode says whether a server is branded. The name "NeoDesk" does not:
// in custom mode a hoster's product of that name is sent like any other,
// and a field left empty is the NeoDesk default.
func TestClientBrandingDoesNotGuessFromTheName(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test")

	// an untouched server without a mode is in NeoDesk mode
	if got := srv.brandingMode(); got != brandmode.NeoDesk {
		t.Errorf("mode of an untouched server: %q", got)
	}
	for _, key := range []string{"branding_company_name", brandmode.Key} {
		value := map[string]string{"branding_company_name": "neodesk", brandmode.Key: brandmode.Custom}[key]
		if err := database.SetConfig(key, value); err != nil {
			t.Fatal(err)
		}
	}
	cfg := publicBranding(t, srv)
	if cfg.CompanyName != "neodesk" || cfg.Profiles.RustDesk.ConfigOptions["display-name"] != "neodesk" {
		t.Errorf("custom mode with the name neodesk: %+v", cfg)
	}
	if cfg.AccentColor != "#4f6ef7" {
		t.Errorf("an empty accent colour in custom mode: %q, want the default", cfg.AccentColor)
	}
	// no stored name: the default name, and no display-name for RustDesk
	if err := database.SetConfig("branding_company_name", ""); err != nil {
		t.Fatal(err)
	}
	cfg = publicBranding(t, srv)
	if cfg.CompanyName != "NeoDesk" || len(cfg.Profiles.RustDesk.ConfigOptions) != 0 {
		t.Errorf("custom mode without a stored name: %+v", cfg)
	}
}
