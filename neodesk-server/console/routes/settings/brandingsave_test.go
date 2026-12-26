package settings_test

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	gen "github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// writes are the routes that change the branding, with a body that would
// pass their checks.
var writes = []struct{ method, path, body string }{
	{"POST", "/api/settings/branding", `{"app_name":"x"}`},
	{"POST", "/api/settings/branding/upload-logo", ""},
	{"POST", "/api/settings/branding/upload-background", ""},
	{"POST", "/api/settings/branding/reset", "{}"},
	{"GET", "/api/settings/branding/export", ""},
	{"POST", "/api/settings/branding/import", "{}"},
	{"POST", "/api/settings/branding/profiles", `{"name":"x"}`},
	{"PUT", "/api/settings/branding/profiles/1", `{"name":"x"}`},
	{"POST", "/api/settings/branding/profiles/1/apply", "{}"},
	{"POST", "/api/settings/branding/profiles/1/duplicate", "{}"},
	{"DELETE", "/api/settings/branding/profiles/1", ""},
	{"POST", "/api/settings/themes/light/apply", "{}"},
	{"POST", "/api/settings/fonts/download", "{}"},
	{"DELETE", "/api/settings/fonts/Inter", ""},
	{"POST", "/api/settings/fonts/upload", ""},
}

// Every write needs a session and branding.edit. The branding routes have
// no panel section (PA3, F1): viewer and server_admin are refused by the
// permission.
func TestWritesNeedBrandingEdit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		out, viewer, server, admin := w.SignedOut(), w.As("viewer"), w.As("server_admin"), w.As("admin")
		for _, c := range writes {
			if res := out.Do(c.method, c.path, c.body); res.Status != http.StatusUnauthorized || res.Body != `{"success":false,"error":"Unauthorized. Please log in.","code":"session_required"}` {
				t.Errorf("%s %s signed out: %d %s", c.method, c.path, res.Status, res.Body)
			}
			if res := viewer.Do(c.method, c.path, c.body); res.Status != http.StatusForbidden || res.Body != `{"success":false,"error":"Permission denied: branding.edit"}` {
				t.Errorf("%s %s as viewer: %d %s", c.method, c.path, res.Status, res.Body)
			}
			if res := server.Do(c.method, c.path, c.body); res.Status != http.StatusForbidden || res.Body != `{"success":false,"error":"Permission denied: branding.edit"}` {
				t.Errorf("%s %s as server_admin: %d %s", c.method, c.path, res.Status, res.Body)
			}
		}
		before := len(w.AuditRows())
		if before != 0 || w.Server.Deps().Branding.GetBranding().Text("app_name") != "NeoDesk" {
			t.Errorf("refused writes changed something: %v, app_name %q", w.AuditRows(), w.Server.Deps().Branding.GetBranding().Text("app_name"))
		}
		for _, c := range writes {
			if res := admin.Do(c.method, c.path, c.body); res.Status == http.StatusUnauthorized || res.Status == http.StatusForbidden {
				t.Errorf("%s %s as admin: %d %s", c.method, c.path, res.Status, res.Body)
			}
		}
		// the refused requests changed nothing that is audited; admin's did
		if rows := w.AuditRows(); len(rows) == before {
			t.Errorf("admin's writes left no audit rows")
		}
		if got := w.Server.Deps().Branding.GetBranding().Text("app_name"); got != "NeoDesk" {
			t.Errorf("app_name after the writes (the last that changes it is a reset): %q", got)
		}
	})
}

func TestSaveBranding(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		res := admin.Do("POST", "/api/settings/branding", `{"theme_mode":"light","colors":{"accent_blue":"#123456"}}`)
		if res.Status != http.StatusOK || keyOrder(t, res.Body) != "success,data,appearance,readability,revision,mode,can_hide_powered_by" {
			t.Fatalf("theme save: %d %s", res.Status, res.Body)
		}
		if got := lastAudit(t, w); got != "theme_toggle|Theme switched to light|127.0.0.1|1" {
			t.Errorf("theme save audit: %s", got)
		}
		res = admin.Do("POST", "/api/settings/branding", `{"app_name":"Saved","logo_svg":"<svg><rect/></svg>","bg_image_url":"/uploads/bg.png","theme_mode":"dark"}`)
		data := decode(t, res.Body)["data"].(map[string]any)
		if res.Status != http.StatusOK || data["app_name"] != "Saved" || data["logo_svg"] != "<svg><rect/></svg>" || data["bg_image_url"] != "/uploads/bg.png" {
			t.Errorf("save: %d %v", res.Status, data)
		}
		if got := lastAudit(t, w); got != "branding_update|Updated branding configuration|127.0.0.1|1" {
			t.Errorf("save audit: %s", got)
		}
		if got := decode(t, res.Body)["revision"]; got != w.Server.Deps().Branding.Revision() {
			t.Errorf("revision %v, the service has %s", got, w.Server.Deps().Branding.Revision())
		}
		// a list names no setting: refused, with no new revision and no
		// audit entry
		for _, body := range []string{`["theme_mode"]`, `[1,2]`, `[]`} {
			before, revision := len(w.AuditRows()), w.Server.Deps().Branding.Revision()
			if res := admin.Do("POST", "/api/settings/branding", body); res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid branding data"}` {
				t.Errorf("%s: %d %s, want 400", body, res.Status, res.Body)
			}
			if rows := w.AuditRows(); len(rows) != before || w.Server.Deps().Branding.Revision() != revision {
				t.Errorf("%s: audit %v, revision %s after %s", body, rows[before:], w.Server.Deps().Branding.Revision(), revision)
			}
		}
		// a theme switch with another key and an empty object are both a
		// branding update
		for _, body := range []string{`{"theme_mode":"light","app_name":"Saved"}`, `{}`} {
			before := len(w.AuditRows())
			if res := admin.Do("POST", "/api/settings/branding", body); res.Status != http.StatusOK {
				t.Errorf("%s: %d %s", body, res.Status, res.Body)
			}
			if rows := w.AuditRows(); len(rows) != before+1 || !strings.HasPrefix(rows[len(rows)-1], "branding_update|") {
				t.Errorf("%s: audit %v", body, rows[before:])
			}
		}
		// a value that cannot be made text
		for _, body := range []string{`{"app_name":{"toString":1}}`} {
			if res := admin.Do("POST", "/api/settings/branding", body); res.Status != http.StatusInternalServerError || res.Body != `{"success":false,"error":"Server error"}` {
				t.Errorf("%s: %d %s", body, res.Status, res.Body)
			}
		}
		if res := admin.Do("POST", "/api/settings/branding", "app_name=x", "Content-Type", "application/x-www-form-urlencoded"); res.Status != http.StatusUnsupportedMediaType {
			t.Errorf("a form: %d %s", res.Status, res.Body)
		}
	})
}

func TestExportImportReset(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		admin.Do("POST", "/api/settings/branding", `{"app_name":"Exported"}`)
		res := admin.Do("GET", "/api/settings/branding/export", "")
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "application/json" ||
			res.Header.Get("Content-Disposition") != `attachment; filename="neodesk-theme.json"` ||
			keyOrder(t, res.Body) != "version,type,appearance,branding" || decode(t, res.Body)["branding"].(map[string]any)["app_name"] != "Exported" {
			t.Errorf("export: %d %v %.80s", res.Status, res.Header, res.Body)
		}
		exported := res.Body
		if res := admin.Do("POST", "/api/settings/branding/reset", "{}"); res.Body != `{"success":true,"message":"Branding reset to defaults"}` {
			t.Errorf("reset: %s", res.Body)
		}
		if got := lastAudit(t, w); got != "branding_reset|Reset branding to defaults|127.0.0.1|1" {
			t.Errorf("reset audit: %s", got)
		}
		if got := w.Server.Deps().Branding.GetBranding().Text("app_name"); got != "NeoDesk" {
			t.Errorf("after the reset: %s", got)
		}
		if res := admin.Do("POST", "/api/settings/branding/import", exported); res.Body != `{"success":true,"message":"Theme imported successfully"}` {
			t.Errorf("import: %s", res.Body)
		}
		if got := lastAudit(t, w); got != "branding_import|Imported branding preset|127.0.0.1|1" {
			t.Errorf("import audit: %s", got)
		}
		// the import brings the exported settings back (BUGS BR5)
		if got := w.Server.Deps().Branding.GetBranding().Text("app_name"); got != "Exported" {
			t.Errorf("after the import: %s", got)
		}
		before := len(w.AuditRows())
		for _, c := range []struct{ body, contentType string }{
			{`{"type":"other","branding":{"app_name":"x"}}`, ""},
			{`{"type":"neodesk-theme"}`, ""},
			{`[]`, ""},
			{"not json", "text/plain"},
		} {
			header := []string{}
			if c.contentType != "" {
				header = []string{"Content-Type", c.contentType}
			}
			if res := admin.Do("POST", "/api/settings/branding/import", c.body, header...); res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid theme preset file"}` {
				t.Errorf("import %s: %d %s", c.body, res.Status, res.Body)
			}
		}
		if res := admin.Do("POST", "/api/settings/branding/import", `{"type":"neodesk-theme","branding":{"colors":"red"}}`); res.Status != http.StatusInternalServerError {
			t.Errorf("colours as text: %d %s", res.Status, res.Body)
		}
		// a form is read: branding "x" is a theme with nothing in it
		if res := admin.Do("POST", "/api/settings/branding/import", "type=neodesk-theme&branding=x", "Content-Type", "application/x-www-form-urlencoded"); res.Status != http.StatusOK {
			t.Errorf("a form: %d %s", res.Status, res.Body)
		}
		if rows := w.AuditRows(); len(rows) != before+1 {
			t.Errorf("refused imports were audited: %v", rows[before:])
		}
	})
}

func TestApplyTheme(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		if res := admin.Do("POST", "/api/settings/themes/example/apply", "{}"); res.Body != `{"success":true,"message":"Theme \"example\" applied"}` {
			t.Errorf("apply: %d %s", res.Status, res.Body)
		}
		if got := lastAudit(t, w); got != "theme_apply|Applied theme: example|127.0.0.1|1" {
			t.Errorf("audit: %s", got)
		}
		if got := w.Server.Deps().Branding.GetBranding().Text("app_name"); got != "example Core Server" {
			t.Errorf("after the theme: %s", got)
		}
		before := len(w.AuditRows())
		for path, want := range map[string]string{
			"/api/settings/themes/bad.id/apply":  `400 {"success":false,"error":"Invalid theme id"}`,
			"/api/settings/themes/nothing/apply": `404 {"success":false,"error":"Theme not found"}`,
		} {
			if res := admin.Do("POST", path, "{}"); strconv.Itoa(res.Status)+" "+res.Body != want {
				t.Errorf("%s: %d %s", path, res.Status, res.Body)
			}
		}
		// a file that is JSON but no theme, and one that is no JSON
		themes := w.Server.Deps().Config.ThemesDir
		for name, content := range map[string]string{"notatheme.json": `{"type":"other"}`, "broken.json": `{`} {
			if err := os.WriteFile(filepath.Join(themes, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if res := admin.Do("POST", "/api/settings/themes/notatheme/apply", "{}"); res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid theme format"}` {
			t.Errorf("no theme: %d %s", res.Status, res.Body)
		}
		if res := admin.Do("POST", "/api/settings/themes/broken/apply", "{}"); res.Status != http.StatusInternalServerError || res.Body != `{"success":false,"error":"Failed to apply theme"}` {
			t.Errorf("no JSON: %d %s", res.Status, res.Body)
		}
		if rows := w.AuditRows(); len(rows) != before {
			t.Errorf("refused themes were audited: %v", rows[before:])
		}
	})
}

// A save through the route reaches every route that reads the branding
// at once, in every group: the cache of the branding service is the one
// copy they all read.
func TestASaveReachesEveryReader(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin, visitor := w.As("admin"), w.SignedOut()
		ctx := context.Background()
		bundle, err := w.Server.Deps().Generator.CreateBundle(ctx, gen.NewBundle{BundleID: "readerbundle01", Name: "Readers", Branding: "{}", BrandingHash: "h"})
		if err != nil {
			t.Fatal(err)
		}
		res := admin.Do("POST", "/api/settings/branding", `{"app_name":"Reached Everywhere","theme_mode":"light","agent_bg_type":"color","agent_bg_color":"#123456",`+
			`"favicon_svg":"<svg xmlns=\"http://www.w3.org/2000/svg\"><circle r=\"9\"/></svg>","custom_css":".reached-everywhere{color:red}","logo_type":"text"}`)
		if res.Status != http.StatusOK {
			t.Fatalf("save: %d %s", res.Status, res.Body)
		}
		revision := w.Server.Deps().Branding.Revision()
		readers := []struct {
			who, path string
			wants     []string
		}{
			{"admin", "/api/settings/branding", []string{`"app_name":"Reached Everywhere"`, `"revision":"` + revision + `"`}},
			{"admin", "/api/settings/appearance", []string{`"app_name":"Reached Everywhere"`, `"revision":"` + revision + `"`}},
			{"admin", "/api/console/bootstrap", []string{`"app_name":"Reached Everywhere"`}},
			{"visitor", "/console-boot.js", []string{`"theme_mode":"light"`, `"branding_revision":"` + revision + `"`}},
			{"visitor", "/api/auth/login-page", []string{`"app_name":"Reached Everywhere"`}},
			{"visitor", "/api/nd/server-info", []string{`"panel_name":"Reached Everywhere"`}},
			{"visitor", "/css/branding.css", []string{".reached-everywhere{color:red}"}},
			{"visitor", "/css/theme.css", []string{".reached-everywhere{color:red}"}},
			{"visitor", "/branding/favicon.svg", []string{`<circle r="9"/>`}},
			{"visitor", "/api/d/" + bundle.PublicID() + "/page", []string{`"company_name":"Reached Everywhere"`, "#123456"}},
			{"admin", "/api/server-attestation/badge-config", []string{"Reached Everywhere"}},
			{"admin", "/api/settings/backup", []string{"Reached Everywhere"}},
		}
		for _, reader := range readers {
			agent := visitor
			if reader.who == "admin" {
				agent = admin
			}
			res := agent.Do("GET", reader.path, "")
			if strings.HasPrefix(res.Body, "\x1f\x8b") {
				// the backup is a gzip file
				unzipped, err := gzip.NewReader(strings.NewReader(res.Body))
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(unzipped)
				if err != nil {
					t.Fatal(err)
				}
				res.Body = string(raw)
			}
			for _, want := range reader.wants {
				if res.Status != http.StatusOK || !strings.Contains(res.Body, want) {
					t.Errorf("%s: %d, %q not in %.300s", reader.path, res.Status, want, res.Body)
				}
			}
		}
		// The pages of quick support and invite links ask for the stylesheet
		// without the administrator's own CSS; the palette stays
		if res := visitor.Do("GET", "/css/branding.css?custom=0", ""); res.Status != http.StatusOK ||
			strings.Contains(res.Body, ".reached-everywhere") || !strings.Contains(res.Body, "color-scheme") {
			t.Errorf("/css/branding.css?custom=0: %d %.300s", res.Status, res.Body)
		}
		if got := visitor.Do("GET", "/css/branding.css", "").Header.Get("X-Branding-Revision"); got != revision {
			t.Errorf("X-Branding-Revision %q, want %q", got, revision)
		}
	})
}

// The routes that change the settings by other means than a save reach
// the readers as well: a reset, an import, a profile, a theme.
func TestEveryWriteReachesTheReaders(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin, visitor := w.As("admin"), w.SignedOut()
		readName := func() string {
			body := visitor.Do("GET", "/api/nd/server-info", "").Body
			m := regexp.MustCompile(`"panel_name":"([^"]*)"`).FindStringSubmatch(body)
			if m == nil {
				t.Fatalf("no panel_name in %s", body)
			}
			return m[1]
		}
		profile := decode(t, admin.Do("POST", "/api/settings/branding/profiles", `{"name":"P","branding":{"app_name":"From profile"}}`).Body)["data"].(map[string]any)["id"].(float64)
		steps := []struct{ method, path, body, want string }{
			{"POST", "/api/settings/branding/import", `{"type":"neodesk-theme","branding":{"app_name":"Imported"}}`, "Imported"},
			{"POST", "/api/settings/branding/profiles/" + strconv.Itoa(int(profile)) + "/apply", "{}", "From profile"},
			{"POST", "/api/settings/themes/example/apply", "{}", "example Core Server"},
			{"POST", "/api/settings/branding/reset", "{}", "NeoDesk"},
		}
		for _, s := range steps {
			if res := admin.Do(s.method, s.path, s.body); res.Status != http.StatusOK {
				t.Fatalf("%s: %d %s", s.path, res.Status, res.Body)
			}
			if got := readName(); got != s.want {
				t.Errorf("after %s the device API says %q, want %q", s.path, got, s.want)
			}
		}
	})
}

// A save refuses what it would store otherwise than given, and names the
// field and the reason (BUGS L366, L367, L368): nothing is stored then.
func TestSaveRefusesWhatItWouldClean(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	if res := admin.Do("POST", "/api/settings/branding", `{"app_name":"Before","bg_color":"#102030"}`); res.Status != http.StatusOK {
		t.Fatalf("first save: %d %s", res.Status, res.Body)
	}
	before := len(w.AuditRows())
	for _, c := range []struct{ body, field, reason string }{
		{`{"bg_color":"red;}"}`, "bg_color", "refused_color"},
		{`{"colors":{"accent_blue":"#12345g"}}`, "colors.accent_blue", "refused_color"},
		{`{"rdclient_bg_gradient":"url(javascript:alert(1))"}`, "rdclient_bg_gradient", "refused_gradient"},
		{`{"logo_url":"javascript:alert(1)"}`, "logo_url", "refused_address"},
		{`{"bg_image_url":"//evil.example/a.png"}`, "bg_image_url", "refused_address"},
		{`{"login_bg_image_url":"https://example.com/a.jpg"}`, "login_bg_image_url", "refused_outside_address"},
		{`{"login_slides":[{"image_url":"/img/a.jpg","title":"One"},{"image_url":"javascript:alert(1)","title":"Two"}]}`, "login_slides.1.image_url", "refused_address"},
		{`{"logo_svg":"<svg onload=\"x()\"><script>x()</script><rect/></svg>"}`, "logo_svg", "refused_svg_parts"},
		{`{"logo_svg":"<svg><a href=\"javascript:x()\"><rect/></a><foreignObject/></svg>"}`, "logo_svg", "refused_svg_parts"},
		{`{"favicon_svg":"not svg"}`, "favicon_svg", "refused_svg"},
		{`{"custom_css":"@import url(x.css); .a { color: red }"}`, "custom_css", "refused_custom_css"},
		{`{"theme_mode":"auto"}`, "theme_mode", "refused_choice"},
		{`{"theme_mode":""}`, "theme_mode", "refused_choice"},
		{`{"bg_size":"huge"}`, "bg_size", "refused_choice"},
	} {
		res := admin.Do("POST", "/api/settings/branding", c.body)
		body := decode(t, res.Body)
		// the test console has no language files: the texts are their keys
		if res.Status != http.StatusBadRequest || body["field"] != c.field || toText(body["error"]) != "settings.appearance."+c.reason {
			t.Errorf("%s: %d %s, want 400 for %s: %s", c.body, res.Status, res.Body, c.field, c.reason)
		}
	}
	if rows := w.AuditRows(); len(rows) != before {
		t.Errorf("refused saves were audited: %v", rows[before:])
	}
	b := w.Server.Deps().Branding.GetBranding()
	if b.Text("app_name") != "Before" || b.Text("bg_color") != "#102030" || b.Text("logo_svg") != "" {
		t.Errorf("a refused save changed the settings: %s", b.Text("bg_color"))
	}

	// every problem of one save is listed; an editor's SVG data goes without a word
	res := admin.Do("POST", "/api/settings/branding", `{"bg_color":"nope","custom_css":"`+strings.Repeat("a", 20001)+`"}`)
	if fields, _ := decode(t, res.Body)["fields"].([]any); res.Status != http.StatusBadRequest || len(fields) != 2 {
		t.Errorf("two problems: %d %s", res.Status, res.Body)
	}
	ok := `{"bg_color":"rgb(10, 20, 30)","bg_gradient":"linear-gradient(135deg, #1e293b 0%, #0f172a 100%)","colors":{"accent_blue":"#123456"},` +
		`"logo_svg":"<svg xmlns:inkscape=\"http://www.inkscape.org/namespaces/inkscape\" inkscape:version=\"1\"><metadata>x</metadata><rect/></svg>",` +
		`"custom_css":".a { color: red }","login_slides":[{"image_url":"/img/login-slides/free.jpg","title":"One"}],"theme_mode":"custom","bg_size":"contain"}`
	if res := admin.Do("POST", "/api/settings/branding", ok); res.Status != http.StatusOK {
		t.Errorf("clean values: %d %s", res.Status, res.Body)
	}
}

func toText(v any) string {
	s, _ := v.(string)
	return s
}
