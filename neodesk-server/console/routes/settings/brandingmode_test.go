package settings_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// The branding mode is a control of Settings, Branding: branding_mode in
// the save, next to the settings. A save without it leaves the mode as it
// is, the stored settings survive both switches, and a value that is no
// mode is refused with nothing stored.
func TestSaveSetsTheBrandingMode(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		b := w.Server.Deps().Branding
		// the load at the start, which gives a new server its mode
		b.LoadBranding(t.Context())
		modeOf := func(path string) (string, any) {
			got := decode(t, admin.Do("GET", path, "").Body)
			mode, _ := got["mode"].(string)
			return mode, got["can_hide_powered_by"]
		}
		for _, path := range []string{"/api/settings/branding", "/api/settings/appearance"} {
			if mode, can := modeOf(path); mode != brandmode.NeoDesk || can != false {
				t.Errorf("%s on a new server: mode %q, can_hide_powered_by %v", path, mode, can)
			}
		}

		// a save without the mode stores the settings and leaves the mode
		res := admin.Do("POST", "/api/settings/branding", `{"app_name":"Nordlicht IT","colors":{"accent_blue":"#c2410c"}}`)
		if res.Status != http.StatusOK || b.Mode() != brandmode.NeoDesk || b.GetBranding().Text("app_name") != "NeoDesk" || b.StoredBranding().Text("app_name") != "Nordlicht IT" {
			t.Fatalf("a save without the mode: %d, mode %q, in effect %q, stored %q", res.Status, b.Mode(), b.GetBranding().Text("app_name"), b.StoredBranding().Text("app_name"))
		}
		if got := decode(t, res.Body); got["mode"] != brandmode.NeoDesk {
			t.Errorf("the save's answer: mode %v", got["mode"])
		}

		// custom: the stored settings apply
		res = admin.Do("POST", "/api/settings/branding", `{"branding_mode":"custom"}`)
		if res.Status != http.StatusOK || b.Mode() != brandmode.Custom || b.GetBranding().Text("app_name") != "Nordlicht IT" {
			t.Fatalf("switch to custom: %d %s, mode %q, app_name %q", res.Status, res.Body, b.Mode(), b.GetBranding().Text("app_name"))
		}
		if got := decode(t, res.Body); got["mode"] != brandmode.Custom || got["can_hide_powered_by"] != false {
			t.Errorf("the save's answer: mode %v, can_hide_powered_by %v", got["mode"], got["can_hide_powered_by"])
		}
		if got := lastAudit(t, w); got != "branding_update|Branding mode set to custom|127.0.0.1|1" {
			t.Errorf("audit of the switch: %s", got)
		}
		for _, path := range []string{"/api/settings/branding", "/api/settings/appearance"} {
			if mode, _ := modeOf(path); mode != brandmode.Custom {
				t.Errorf("%s after the switch: mode %q", path, mode)
			}
		}
		// a save of settings alone stays in custom mode
		admin.Do("POST", "/api/settings/branding", `{"footer_text":"(c) Nordlicht IT"}`)
		if b.Mode() != brandmode.Custom || b.GetBranding().Text("footer_text") != "(c) Nordlicht IT" {
			t.Errorf("a save in custom mode: mode %q, footer %q", b.Mode(), b.GetBranding().Text("footer_text"))
		}

		// back to NeoDesk with a change in the same save: the defaults are
		// in effect, everything stays stored
		res = admin.Do("POST", "/api/settings/branding", `{"branding_mode":"neodesk","login_title":"Hello"}`)
		stored := b.StoredBranding()
		if res.Status != http.StatusOK || b.Mode() != brandmode.NeoDesk || b.GetBranding().Text("app_name") != "NeoDesk" ||
			stored.Text("app_name") != "Nordlicht IT" || stored.Text("footer_text") != "(c) Nordlicht IT" || stored.Text("login_title") != "Hello" {
			t.Errorf("switch back: %d, mode %q, in effect %q, stored %s", res.Status, b.Mode(), b.GetBranding().Text("app_name"), branding.Stringify(stored))
		}
		rows := w.AuditRows()
		if len(rows) < 2 || rows[len(rows)-2] != "branding_update|Updated branding configuration|127.0.0.1|1" || rows[len(rows)-1] != "branding_update|Branding mode set to neodesk|127.0.0.1|1" {
			t.Errorf("audit of a save with a switch: %v", rows)
		}
		// the same mode again is no switch
		before := len(w.AuditRows())
		admin.Do("POST", "/api/settings/branding", `{"branding_mode":"neodesk"}`)
		if rows := w.AuditRows(); len(rows) != before {
			t.Errorf("saving the mode it has was audited: %v", rows[before:])
		}

		// what is no mode: 400, nothing stored, nothing audited
		before = len(w.AuditRows())
		for _, value := range []string{`"Custom"`, `""`, `"branded"`, `1`, `null`, `true`, `["custom"]`} {
			res := admin.Do("POST", "/api/settings/branding", `{"branding_mode":`+value+`,"footer_text":"refused"}`)
			if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid branding mode"}` {
				t.Errorf("branding_mode %s: %d %s", value, res.Status, res.Body)
			}
		}
		if b.Mode() != brandmode.NeoDesk || b.StoredBranding().Text("footer_text") != "(c) Nordlicht IT" || len(w.AuditRows()) != before {
			t.Errorf("refused saves changed something: mode %q, footer %q, audit %v", b.Mode(), b.StoredBranding().Text("footer_text"), w.AuditRows()[before:])
		}

		// the answers carry the gate's answer
		gate.OpenHidePoweredBy(t)
		if _, can := modeOf("/api/settings/branding"); can != true {
			t.Errorf("with the gate open can_hide_powered_by is %v", can)
		}
	})
}

// A body with the mode alone stores no settings: on an untouched server
// the switch there and back leaves no row and the revision as it was.
func TestModeAloneStoresNoSettings(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		b := w.Server.Deps().Branding
		b.LoadBranding(t.Context())
		revision := b.Revision()
		for _, mode := range []string{"custom", "neodesk"} {
			if res := admin.Do("POST", "/api/settings/branding", `{"branding_mode":"`+mode+`"}`); res.Status != http.StatusOK || b.Mode() != mode {
				t.Fatalf("switch to %s: %d %s", mode, res.Status, res.Body)
			}
		}
		var rows int
		if err := db.QueryRow(t.Context(), "SELECT COUNT(*) FROM branding_config").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 || b.Revision() != revision {
			t.Errorf("after switching there and back: %d rows, revision %s, before %s", rows, b.Revision(), revision)
		}
	})
}

// The three pictures of a custom branding next to the logo (logo_dark_url,
// icon_url, mail_logo_url) upload through the logo's route with ?for=, under
// the logo's limit and each with its own picture types; the file before
// goes as with the logo.
func TestPictureUploads(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	uploads := filepath.Join(w.DataDir, "uploads")
	path := func(target string) string { return "/api/settings/branding/upload-logo?for=" + target }
	cases := []struct {
		target          string
		taken, refused  []string
		takenExtensions []string
	}{
		{"logo_dark_url", []string{"image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml"}, []string{"text/html", "image/bmp", "image/x-icon"}, []string{".png", ".jpg", ".gif", ".webp", ".svg"}},
		{"icon_url", []string{"image/png", "image/svg+xml"}, []string{"image/jpeg", "image/gif", "image/webp", "text/html"}, []string{".png", ".svg"}},
		{"mail_logo_url", []string{"image/png", "image/jpeg", "image/gif"}, []string{"image/webp", "image/svg+xml", "text/html"}, []string{".png", ".jpg", ".gif"}},
	}
	for _, c := range cases {
		for i, contentType := range c.taken {
			res := upload(t, admin, path(c.target), part{field: "logo", name: "x.bin", contentType: contentType, content: pictures[contentType]})
			url, _ := decode(t, res.Body)["url"].(string)
			if res.Status != http.StatusOK || !strings.HasPrefix(url, "/uploads/logo-") || !strings.HasSuffix(url, c.takenExtensions[i]) {
				t.Errorf("%s, %s: %d %s", c.target, contentType, res.Status, res.Body)
			}
			if got := lastAudit(t, w); !strings.HasSuffix(got, " ("+c.target+")|127.0.0.1|1") {
				t.Errorf("%s audit: %s", c.target, got)
			}
		}
		before := files(t, uploads)
		for _, contentType := range c.refused {
			res := upload(t, admin, path(c.target), part{field: "logo", name: "x.png", contentType: contentType, content: pngBytes})
			if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid file type"}` {
				t.Errorf("%s, %s: %d %s", c.target, contentType, res.Status, res.Body)
			}
		}
		res := upload(t, admin, path(c.target), part{field: "logo", name: "big.png", contentType: "image/png", content: bytes.Repeat([]byte("a"), branding.LogoMaxBytes+1)})
		if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"File too large (max 2 MB)"}` {
			t.Errorf("%s too large: %d %s", c.target, res.Status, res.Body)
		}
		if got := files(t, uploads); strings.Join(got, ",") != strings.Join(before, ",") {
			t.Errorf("%s: refused uploads left files: %v, before %v", c.target, got, before)
		}
	}
	if res := upload(t, admin, path("bg_image_url"), part{field: "logo", name: "x.png", contentType: "image/png", content: pngBytes}); res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid upload target"}` {
		t.Errorf("another target: %d %s", res.Status, res.Body)
	}

	// the picture before goes, unless another picture setting shows it
	first := decode(t, upload(t, admin, path("icon_url"), part{field: "logo", name: "a.png", contentType: "image/png", content: pngBytes}).Body)["url"].(string)
	admin.Do("POST", "/api/settings/branding", `{"icon_url":"`+first+`","mail_logo_url":"`+first+`"}`)
	second := decode(t, upload(t, admin, path("icon_url"), part{field: "logo", name: "b.png", contentType: "image/png", content: pngBytes}).Body)["url"].(string)
	if _, err := os.Stat(filepath.Join(uploads, filepath.Base(first))); err != nil {
		t.Errorf("the icon before went although the mail logo shows it: %v", err)
	}
	admin.Do("POST", "/api/settings/branding", `{"icon_url":"`+second+`","mail_logo_url":""}`)
	upload(t, admin, path("icon_url"), part{field: "logo", name: "c.png", contentType: "image/png", content: pngBytes})
	if _, err := os.Stat(filepath.Join(uploads, filepath.Base(second))); !os.IsNotExist(err) {
		t.Errorf("the icon before is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(uploads, filepath.Base(first))); err != nil {
		t.Errorf("a picture no setting shows went with another setting's upload: %v", err)
	}
}

// /branding/favicon.svg is the square icon of a custom branding, PNG or
// SVG, with its own content type; in NeoDesk mode and without an icon it
// is the NeoDesk mark.
func TestFaviconIsTheIcon(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		b := w.Server.Deps().Branding
		b.LoadBranding(t.Context())
		mark := w.SignedOut().Do("GET", "/branding/favicon.svg", "")
		if mark.Status != http.StatusOK || !strings.HasPrefix(mark.Header.Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("the mark: %d %s", mark.Status, mark.Header.Get("Content-Type"))
		}
		url := decode(t, upload(t, admin, "/api/settings/branding/upload-logo?for=icon_url", part{field: "logo", name: "icon.png", contentType: "image/png", content: pngBytes}).Body)["url"].(string)
		admin.Do("POST", "/api/settings/branding", `{"icon_url":"`+url+`"}`)
		if res := w.SignedOut().Do("GET", "/branding/favicon.svg", ""); res.Body != mark.Body {
			t.Errorf("NeoDesk mode serves the stored icon: %s", res.Header.Get("Content-Type"))
		}
		if err := b.SetMode(t.Context(), brandmode.Custom); err != nil {
			t.Fatal(err)
		}
		res := w.SignedOut().Do("GET", "/branding/favicon.svg", "")
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "image/png" || res.Body != string(pngBytes) ||
			!strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("custom mode: %d %q %q, %d bytes", res.Status, res.Header.Get("Content-Type"), res.Header.Get("Content-Security-Policy"), len(res.Body))
		}
		svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1"/></svg>`)
		url = decode(t, upload(t, admin, "/api/settings/branding/upload-logo?for=icon_url", part{field: "logo", name: "icon.svg", contentType: "image/svg+xml", content: svg}).Body)["url"].(string)
		admin.Do("POST", "/api/settings/branding", `{"icon_url":"`+url+`"}`)
		if res := w.SignedOut().Do("GET", "/branding/favicon.svg", ""); res.Header.Get("Content-Type") != "image/svg+xml; charset=utf-8" || res.Body != string(svg) {
			t.Errorf("an SVG icon: %q %s", res.Header.Get("Content-Type"), res.Body)
		}
		// an address that is no upload of this service is no icon
		admin.Do("POST", "/api/settings/branding", `{"icon_url":"/img/neodesk_icon.png"}`)
		if res := w.SignedOut().Do("GET", "/branding/favicon.svg", ""); res.Body != mark.Body {
			t.Errorf("an address that is no upload: %q", res.Header.Get("Content-Type"))
		}
	})
}
