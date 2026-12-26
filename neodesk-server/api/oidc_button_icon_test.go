package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16" fill="#0b1f33"/></svg>`

func svgDataURL(svg string) string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

// The icon of the sign-in button is saved with the OIDC settings, kept
// by a save that does not name it, refused when it is no image, and
// removed by an empty value.
func TestOIDCButtonIconSave(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	icon := svgDataURL(iconSVG)
	// Declared as PNG: the bytes decide the type
	sent := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(iconSVG))
	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", `{"display_name":"IdP","button_icon":"`+sent+`"}`); status != http.StatusOK {
		t.Fatalf("save with icon: %d %s", status, body)
	}
	if got := storedOIDC(t, srv).ButtonIcon; got != icon {
		t.Fatalf("stored icon %.60q, want %.60q", got, icon)
	}
	status, body := asConsole(t, srv, http.MethodGet, "/api/auth/oidc/config", "")
	var cfg auth.OIDCConfig
	if status != http.StatusOK || json.Unmarshal([]byte(body), &cfg) != nil || cfg.ButtonIcon != icon {
		t.Errorf("settings answer: %d %.200s", status, body)
	}

	for _, keep := range []string{`{"display_name":"Other"}`, `{"button_icon":null}`} {
		if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", keep); status != http.StatusOK {
			t.Fatalf("save %s: %d %s", keep, status, body)
		}
		if got := storedOIDC(t, srv).ButtonIcon; got != icon {
			t.Errorf("save %s lost the icon: %.60q", keep, got)
		}
	}

	html := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(`<html><script>alert(1)</script></html>`))
	status, body = asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", `{"button_icon":"`+html+`"}`)
	if status != http.StatusBadRequest || !strings.Contains(body, `"field":"button_icon"`) {
		t.Errorf("HTML as icon: %d %s", status, body)
	}
	if got := storedOIDC(t, srv).ButtonIcon; got != icon {
		t.Errorf("a refused save changed the icon: %.60q", got)
	}

	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", `{"button_icon":""}`); status != http.StatusOK {
		t.Fatalf("remove: %d %s", status, body)
	}
	if got := storedOIDC(t, srv).ButtonIcon; got != "" {
		t.Errorf("icon after removal: %.60q", got)
	}
}

// The sign-in page's status names the icon when one is set and nothing
// of it otherwise; it carries no other setting.
func TestOIDCStatusButtonIcon(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	p := auth.NewOIDCProvider(&auth.OIDCConfig{Enabled: true, ClientID: "c", AuthorizationURL: "https://idp.example.com/a", RedirectURL: "http://localhost/cb", DisplayName: "IdP"})
	t.Cleanup(p.Close)
	srv.oidcProvider = p

	status := func() map[string]any {
		t.Helper()
		code, body := asConsole(t, srv, http.MethodGet, "/api/auth/oidc/status", "")
		var out map[string]any
		if code != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("status: %d %s", code, body)
		}
		return out
	}

	got := status()
	if _, ok := got["button_icon"]; ok {
		t.Errorf("status without an icon names one: %v", got)
	}

	icon := svgDataURL(iconSVG)
	if err := srv.db.SetConfig("oidc.button_icon", icon); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.SetConfig("oidc.client_secret", "oidc-secret-1"); err != nil {
		t.Fatal(err)
	}
	got = status()
	if got["button_icon"] != icon {
		t.Errorf("status icon %.60v, want %.60q", got["button_icon"], icon)
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	if len(got) != 4 || got["display_name"] != "IdP" || got["enabled"] != true {
		t.Errorf("status members %v", keys)
	}

	// A stored value that is no image (written around the settings) stays out
	if err := srv.db.SetConfig("oidc.button_icon", "data:image/svg+xml;base64,"+base64.StdEncoding.EncodeToString([]byte("<html/>"))); err != nil {
		t.Fatal(err)
	}
	if got := status(); got["button_icon"] != nil {
		t.Errorf("status passes on a stored non-image: %.60v", got["button_icon"])
	}
}
