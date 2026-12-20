package console_test

import (
	"context"
	"encoding/json"
	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/noderoles"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// fixtures is the copy of the old console's branding files the branding
// package tests with.
var fixtures = filepath.Join("..", "..", "branding", "testdata", "console")

// world is a console with three small language files (English, German,
// Arabic), the branding fixtures and a product version of 9.8.7.
func world(t *testing.T, db *store.DB) *routetest.World {
	t.Helper()
	return worldWithLanguages(t, db, smallLangDir(t))
}

// smallLangDir is a folder with three language files of a few texts.
func smallLangDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for code, content := range map[string]string{
		"en": `{"meta":{"name":"English"},"errors":{"server_error":"Server error"}}`,
		"de": `{"meta":{"name":"German"},"errors":{"server_error":"Serverfehler"}}`,
		"ar": `{"meta":{"name":"Arabic"}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, code+".json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func worldWithLanguages(t *testing.T, db *store.DB, langDir string) *routetest.World {
	t.Helper()
	w := routetest.New(t, routetest.Options{DB: db, Config: func(cfg *config.Config) {
		cfg.LangDir = langDir
		cfg.Version = "9.8.7"
		cfg.PalettesFile = filepath.Join(fixtures, "config", "theme-palettes.json")
		cfg.FaviconFile = filepath.Join(fixtures, "public", "favicon.svg")
		cfg.ThemesDir = filepath.Join(fixtures, "themes")
	}})
	w.Server.Router().Get("/__test/emergency", func(rw http.ResponseWriter, r *http.Request) {
		kit.Session(r).Set("emergencyMode", true)
		kit.OK(rw, r, nil)
	})
	// viewer, signed in with German as the preferred language
	w.Server.Router().Get("/__test/signin-german", func(rw http.ResponseWriter, r *http.Request) {
		sess := kit.Session(r)
		if err := sess.Regenerate(); err != nil {
			t.Error(err)
		}
		user := session.User{ID: routetest.RoleIDs["viewer"], Username: "e2e_viewer", Role: "viewer", PreferredLanguage: "de"}
		if _, err := sess.Establish(user, w.Server.Deps().Sessions.ClientMeta(r, "")); err != nil {
			t.Error(err)
		}
		kit.OK(rw, r, nil)
	})
	return w
}

// sourceLangDir is the console's language files in the source tree, ""
// when they are not there.
func sourceLangDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "static", "files", "lang")
	if _, err := os.Stat(filepath.Join(dir, "en.json")); err != nil {
		return ""
	}
	return dir
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("not JSON: %v: %s", err, body)
	}
	return out
}

func exec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// The navigation and the panel access of the bootstrap under an account
// policy are what the Node console answered under the same policy
// (testdata/bootstrap_with_policy.json, from its contract recording).
// A super admin is the exception: Node lowered it by its rows, here the
// rows change nothing in its bootstrap (A92).
func TestBootstrapUnderAPolicyAsNodeAnswered(t *testing.T) {
	// Node's role table (internal/noderoles): the operator and viewer here
	// have the rights they had before the technician role was narrowed
	noderoles.Use(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "bootstrap_with_policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Policy [][2]string `json:"policy"`
		Roles  map[string]struct {
			Access      json.RawMessage `json:"access"`
			Nav         json.RawMessage `json:"nav"`
			Permissions json.RawMessage `json:"permissions"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var sections []map[string]string
	for _, s := range fixture.Policy {
		sections = append(sections, map[string]string{"resource_key": s[0], "access_level": s[1]})
	}
	body, _ := json.Marshal(map[string]any{"sections": sections, "features": []any{}})
	// The language files of the source tree when they are there
	langDir := sourceLangDir(t)
	if langDir == "" {
		langDir = smallLangDir(t)
	}
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := worldWithLanguages(t, db, langDir)
		for role, want := range fixture.Roles {
			// One session per account: a new sign-in as admin ends the last one
			admin := w.As("admin")
			id := routetest.RoleIDs[role]
			type parts struct {
				Access      json.RawMessage `json:"access"`
				Nav         json.RawMessage `json:"nav"`
				Permissions json.RawMessage `json:"permissions"`
			}
			if auth.IsSuperAdminRole(role) {
				// What the account's bootstrap holds without a policy
				// stands in for Node's answer
				if role != "admin" {
					t.Fatalf("the fixture's super admin %s needs its own sign-in here", role)
				}
				res := admin.Do("GET", "/api/console/bootstrap", "")
				if res.Status != http.StatusOK {
					t.Fatalf("bootstrap as %s: %d %s", role, res.Status, res.Body)
				}
				var before parts
				if err := json.Unmarshal([]byte(res.Body), &before); err != nil {
					t.Fatal(err)
				}
				want.Access, want.Nav, want.Permissions = before.Access, before.Nav, before.Permissions
			}
			if res := admin.Do("PUT", "/api/panel/access/users/"+itoa(id), string(body)); res.Status != http.StatusOK {
				t.Fatalf("policy for %s: %d %s", role, res.Status, res.Body)
			}
			reader := admin
			if role != "admin" {
				reader = w.As(role)
			}
			res := reader.Do("GET", "/api/console/bootstrap", "")
			if res.Status != http.StatusOK {
				t.Fatalf("bootstrap as %s: %d %s", role, res.Status, res.Body)
			}
			var got parts
			if err := json.Unmarshal([]byte(res.Body), &got); err != nil {
				t.Fatal(err)
			}
			for _, part := range []struct {
				name      string
				want, got json.RawMessage
			}{{"access", want.Access, got.Access}, {"nav", want.Nav, got.Nav}, {"permissions", want.Permissions, got.Permissions}} {
				part.want, part.got = withoutFixed(part.name, part.want), withoutFixed(part.name, part.got)
				if part.name == "nav" {
					part.want, part.got = navPages(part.want), navPages(part.got)
				}
				if !sameJSON(part.want, part.got) {
					t.Errorf("%s of %s differs\n  node: %s\n    go: %s", part.name, role, part.want, part.got)
				}
			}
		}
	})
}

// sameJSON compares two JSON texts by value, keys sorted (the fixture was
// written with sorted keys).
func sameJSON(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestBootstrap(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		ctx := context.Background()
		if res := w.SignedOut().Do("GET", "/api/console/bootstrap", ""); res.Status != http.StatusUnauthorized {
			t.Errorf("signed out: %d %s", res.Status, res.Body)
		}

		viewer := w.As("viewer")
		res := viewer.Do("GET", "/api/console/bootstrap", "")
		if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("viewer: %d, Cache-Control %q: %s", res.Status, res.Header.Get("Cache-Control"), res.Body)
		}
		keys := keyOrder(t, res.Body)
		if keys != "success,user,permissions,access,is_super_admin,emergency_mode,nav,lang,branding,palettes,session_policy,csrf_token,app_version,server_time_zone,formats_locales" {
			t.Errorf("keys = %s", keys)
		}
		got := decode(t, res.Body)
		user, _ := json.Marshal(got["user"])
		if string(user) != `{"accessibility":null,"avatar_version":null,"clock":"auto","display_name":"e2e_viewer","formats":"auto","id":6,"preferred_language":null,"role":"viewer","time_zone":"","username":"e2e_viewer"}` {
			t.Errorf("user = %s", user)
		}
		// The Formats list is humanize's, in its order
		if locales, _ := json.Marshal(got["formats_locales"]); !strings.HasPrefix(string(locales), `["en-GB","en-US",`) || strings.Count(string(locales), ",")+1 != len(humanize.Locales()) {
			t.Errorf("formats_locales = %s", locales)
		}
		// The account menu names the person by first and last name
		if _, err := db.Exec(ctx, `UPDATE users SET first_name = 'Vic', last_name = 'Viewer' WHERE id = 6`); err != nil {
			t.Fatal(err)
		}
		if body := viewer.Do("GET", "/api/console/bootstrap", "").Body; !strings.Contains(body, `"display_name":"Vic Viewer"`) {
			t.Errorf("no display name in %.300s", body)
		}
		if _, err := db.Exec(ctx, `UPDATE users SET first_name = '', last_name = '' WHERE id = 6`); err != nil {
			t.Fatal(err)
		}
		if got["app_version"] != "9.8.7" || got["emergency_mode"] != false || got["is_super_admin"] != false {
			t.Errorf("app_version %v, emergency_mode %v, is_super_admin %v", got["app_version"], got["emergency_mode"], got["is_super_admin"])
		}
		// The server's time zone, which the pages name next to times the
		// server schedules
		if got["server_time_zone"] != "UTC" {
			t.Errorf("server_time_zone = %v", got["server_time_zone"])
		}
		auckland, _ := time.LoadLocation("Pacific/Auckland")
		restore := serverzone.Swap(auckland)
		body := viewer.Do("GET", "/api/console/bootstrap", "").Body
		restore()
		if !strings.Contains(body, `"server_time_zone":"Pacific/Auckland"`) {
			t.Errorf("no server_time_zone Pacific/Auckland in %.300s", body)
		}
		if token, _ := got["csrf_token"].(string); len(token) < 32 {
			t.Errorf("csrf_token = %q", token)
		}
		palettes, _ := json.Marshal(got["palettes"])
		if !strings.Contains(string(palettes), `"light":{`) || !strings.Contains(string(palettes), `"dark":{`) || strings.Contains(string(palettes), `null`) {
			t.Errorf("palettes = %s", palettes)
		}
		policy, _ := json.Marshal(got["session_policy"])
		if string(policy) != `{"idle_timeout_ms":1800000,"max_age_ms":86400000,"max_sessions_per_user":10,"warn_before_ms":60000}` {
			t.Errorf("session_policy = %s", policy)
		}
		branding, _ := got["branding"].(map[string]any)
		if branding["app_name"] != "NeoDesk" || branding["revision"] != "0" || branding["show_powered_by"] != true || branding["mode"] != "neodesk" || branding["can_hide_powered_by"] != false {
			t.Errorf("branding = %v", branding)
		}

		// A picture, a preferred language and the emergency flag of the session
		exec(t, db, "INSERT INTO user_avatars (user_id, mime_type, data, version, source, source_url, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			6, "image/png", []byte{0x89, 'P', 'N', 'G'}, "0123456789abcdef", "profile", "", "2026-01-01 00:00:00")
		w.Server.Deps().Avatars.ResetCache()
		viewer.Do("GET", "/__test/emergency", "")
		got = decode(t, viewer.Do("GET", "/api/console/bootstrap", "").Body)
		if user := got["user"].(map[string]any); user["avatar_version"] != "0123456789abcdef" || got["emergency_mode"] != true {
			t.Errorf("avatar_version %v, emergency_mode %v", user["avatar_version"], got["emergency_mode"])
		}

		// The branding as stored, once loaded: a name of its own puts the
		// server into custom mode, where the line is on whatever the
		// stored switch says
		exec(t, db, "INSERT INTO branding_config (key, value, updated_at) VALUES ('app_name', 'Stored Name', '2026-01-02 03:04:05'), ('show_powered_by', 'false', '2026-01-02 03:04:05')")
		w.Server.Deps().Branding.DeriveMode(ctx)
		branding = decode(t, viewer.Do("GET", "/api/console/bootstrap", "").Body)["branding"].(map[string]any)
		if branding["app_name"] != "Stored Name" || branding["show_powered_by"] != true || branding["mode"] != "custom" {
			t.Errorf("branding after a load = %v", branding)
		}
		if branding["revision"] != "65214acd" {
			t.Errorf("revision = %v", branding["revision"])
		}

		// The accessibility settings the account saved
		if res := viewer.Do("PUT", "/api/accessibility", `{"more_contrast":"on","pause_live_updates":true}`); res.Status != http.StatusOK {
			t.Fatalf("save the accessibility settings: %d %s", res.Status, res.Body)
		}
		saved, _ := json.Marshal(decode(t, viewer.Do("GET", "/api/console/bootstrap", "").Body)["user"].(map[string]any)["accessibility"])
		if string(saved) != `{"more_contrast":"on","no_single_key_shortcuts":false,"pause_live_updates":true,"readable_font":false,"reduce_motion":"system","underline_links":false}` {
			t.Errorf("accessibility = %s", saved)
		}

		german := w.SignedOut()
		german.Do("GET", "/__test/signin-german", "")
		if user := decode(t, german.Do("GET", "/api/console/bootstrap", "").Body)["user"].(map[string]any); user["preferred_language"] != "de" {
			t.Errorf("preferred_language = %v", user["preferred_language"])
		}

		admin := decode(t, w.As("admin").Do("GET", "/api/console/bootstrap", "").Body)
		if admin["is_super_admin"] != true || len(admin["permissions"].([]any)) != 69 {
			t.Errorf("admin: is_super_admin %v, %d permissions", admin["is_super_admin"], len(admin["permissions"].([]any)))
		}
	})
}

// keyOrder is the keys of a JSON object in the order they were written.
func keyOrder(t *testing.T, body string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %s", body)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(keys, ",")
}

// The boot script and the bootstrap read the branding service's cache: a
// save through the service shows in the next answer, a row written past
// it only after the next load, as in the Node console.
func TestBrandingSavedShowsAtOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		ctx := context.Background()
		w.Server.Deps().Branding.LoadBranding(ctx)
		// what is saved is in effect in custom mode
		if err := w.Server.Deps().Branding.SetMode(ctx, brandmode.Custom); err != nil {
			t.Fatal(err)
		}
		viewer := w.As("viewer")
		appName := func() any {
			return decode(t, viewer.Do("GET", "/api/console/bootstrap", "").Body)["branding"].(map[string]any)["app_name"]
		}
		before := bootRevision(t, viewer.Do("GET", "/console-boot.js", "").Body)
		exec(t, db, "INSERT INTO branding_config (key, value, updated_at) VALUES ('app_name', 'Written past it', '2026-01-02 03:04:05')")
		if name, after := appName(), bootRevision(t, viewer.Do("GET", "/console-boot.js", "").Body); name != "NeoDesk" || after != before {
			t.Errorf("a row written past the service shows: app_name %v, revision %q before and %q after", name, before, after)
		}
		if err := w.Server.Deps().Branding.SaveBranding(ctx, branding.NewObject()); err != nil {
			t.Fatal(err)
		}
		if name, after := appName(), bootRevision(t, viewer.Do("GET", "/console-boot.js", "").Body); name != "Written past it" || after == before {
			t.Errorf("after a save: app_name %v, revision %q before and %q after", name, before, after)
		}
		// The logo for dark backgrounds goes out with the logo
		dark := branding.NewObject()
		dark.Set("logo_dark_url", "/uploads/logo-00000000000000aa.png")
		if err := w.Server.Deps().Branding.SaveBranding(ctx, dark); err != nil {
			t.Fatal(err)
		}
		if got := decode(t, viewer.Do("GET", "/api/console/bootstrap", "").Body)["branding"].(map[string]any)["logo_dark_url"]; got != "/uploads/logo-00000000000000aa.png" {
			t.Errorf("bootstrap logo_dark_url = %v, want the saved one", got)
		}
	})
}

// bootRevision is the branding revision a boot script carries.
func bootRevision(t *testing.T, script string) string {
	t.Helper()
	_, rest, ok := strings.Cut(script, `"branding_revision":"`)
	revision, _, ok2 := strings.Cut(rest, `"`)
	if !ok || !ok2 {
		t.Fatalf("no revision in the boot script: %s", tailOf(script))
	}
	return revision
}

func tailOf(s string) string {
	if len(s) > 300 {
		return s[len(s)-300:]
	}
	return s
}

func TestBootScriptAnswer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		boot := w.SignedOut().Do("GET", "/console-boot.js", "", "Accept-Language", "ar")
		if boot.Status != http.StatusOK || boot.Header.Get("Content-Type") != "application/javascript; charset=utf-8" ||
			boot.Header.Get("Cache-Control") != "no-store" || boot.Header.Get("ETag") == "" {
			t.Errorf("boot script: %d %v", boot.Status, boot.Header)
		}
		for _, part := range []string{`{"lang":"ar","dir":"rtl","theme_mode":"system","palettes":{"light":{`, `"branding_revision":"0","powered_by":false,"strings_url":"/api/console/strings/ar?v=`, `"public_paths":["/login","/portal","/d","/remote","/join","/s","/invite","/set-password","/confirm-email","/error"]});` + "\n"} {
			if !strings.Contains(boot.Body, part) {
				t.Errorf("boot script lacks %s:\n%s", part, tailOf(boot.Body))
			}
		}
		if again := w.SignedOut().Do("GET", "/console-boot.js", "", "Accept-Language", "ar", "If-None-Match", boot.Header.Get("ETag")); again.Status != http.StatusNotModified {
			t.Errorf("boot script with its ETag: %d", again.Status)
		}
	})
}

// withoutTexts is a navigation without its translated texts.
// fixedSections are the panel sections whose catalog entry, rules or
// levels the panel access fixes changed against what Node answered, with
// the bugs; fixedRules are page rules the fixes removed, and fixedPages
// the navigation pages those fixes show or hide. The comparison leaves
// them out on both sides. A194 removed the server terminal's page.
var (
	fixedSections = map[string]string{"organizations": "PA4, G16", "cross-platform": "PA4", "reports": "PA3 (F6)", "server-attestation": "PA5 (F9)", "network": "PA3 (F4)", "toolkit": "PA3 (F7)", "commercialization": "PA3 (F11)", "registrations": "UM12 (F10)", "dataguard": "PA3 (F5)", "automation": "PA3 (F8)", "chat": "A242", "team-chat": "A242"}
	fixedRules    = map[string]string{"/settings": "PA3 (F1)", "/keys": "PA3 (F1)", "/tokens": "PA3 (F1)", "/policies": "PA3 (F1)", "/client-branding": "PA3 (F1)", "/security-checks": "L494", "/billing": "L494"}
	fixedPages    = map[string]string{
		"cross-platform": "PA4", "network": "PA3 (F4)", "settings:general": "PA3 (F1)", "settings:branding": "PA3 (F1)", "settings:auth": "PA3 (F1)",
		"keys": "PA3 (F1)", "tokens": "PA3 (F1)", "policies": "PA3 (F1)", "client-branding": "PA3 (F1)",
		"server-management:terminal": "A194",
		// The console structure plan (L494): pages that are new, gone, or
		// shown to other roles than in Node
		"security-checks": "L494", "billing": "L494", "commercialization:sessions": "L494", "commercialization:packages": "L494",
		"settings:brand": "L494", "devices-add": "L494", "agents": "L494", "pairing": "L494", "activate-agent": "L494",
		// Sites and their relay nodes, which Node never had
		"sites": "sites",
		// Shared address books, which Node never had
		"address-books": "address books",
		// Recordings kept on the server: the page and its settings tab
		"recordings": "recordings", "settings:recordings": "recordings",
		// Outgoing webhooks and notification channels
		"settings:integrations": "integrations",
		// The fields admins define for devices
		"settings:device-fields": "device fields",
		// The new shell splits multi-tab pages into tabs and surfaces Wazuh
		"devices-add:invites": "console shell", "devices-add:tokens": "console shell",
		"devices-add:pairing": "console shell", "devices-add:companion": "console shell",
		"devices-add:silent-install": "console shell", "devices-add:server": "console shell",
		"devices-add:manual": "console shell",
		"billing:packages":   "console shell", "billing:sessions": "console shell", "billing:reports": "console shell",
		"security-audit:events": "console shell", "security-audit:forwarding": "console shell",
		"settings:wazuh": "console shell",
		// The Flow builder asks cdap.command since the technician role got
		// the support pages only (console menus M9), not the role operator
		"cdap-studio": "technician role",
	}
	// changedPages stay in the navigation with another address, label,
	// keywords and tab: the comparison keeps the page and its place and
	// leaves those four out on both sides. A234 and L479 made the remote
	// page Remote sessions inside the console; the new shell adds the
	// chat unread count id.
	changedPages = map[string]string{"remote": "A234, L479", "chat": "console shell"}
)

// withoutFixed drops the fixed sections from the bootstrap's access (their
// catalog entries, levels and page rules) and the fixed pages from its
// navigation, with the navigation sections left empty by that.
func withoutFixed(part string, raw json.RawMessage) json.RawMessage {
	switch part {
	case "access":
		var access map[string]any
		if json.Unmarshal(raw, &access) != nil || access == nil {
			return raw
		}
		keep := func(list any, key string) []any {
			out := []any{}
			items, _ := list.([]any)
			for _, item := range items {
				if m, ok := item.(map[string]any); ok {
					if name, _ := m[key].(string); fixedSections[name] != "" {
						continue
					}
					if prefix, _ := m["prefix"].(string); fixedRules[prefix] != "" {
						continue
					}
				}
				out = append(out, item)
			}
			return out
		}
		access["catalog"] = keep(access["catalog"], "key")
		access["pages"] = keep(access["pages"], "section")
		if sections, ok := access["sections"].(map[string]any); ok {
			for key := range fixedSections {
				delete(sections, key)
			}
		}
		out, _ := json.Marshal(access)
		return out
	case "nav":
		// Accepts both Node's old shape (sections -> pages) and the new
		// shell shape (areas -> entries -> tabs), flattening both to a
		// filtered list of page objects.
		var groups []map[string]any
		if json.Unmarshal(raw, &groups) != nil {
			return raw
		}
		filter := func(page map[string]any) (map[string]any, bool) {
			name, _ := page["page"].(string)
			if name == "security-audit:audit" {
				name = "security-audit"
				page["page"] = name
			}
			if fixedPages[name] != "" {
				return nil, false
			}
			if changedPages[name] != "" {
				for _, key := range []string{"href", "keywords", "external", "text", "count_id"} {
					delete(page, key)
				}
			}
			delete(page, "core")
			return page, true
		}
		kept := []map[string]any{}
		for _, g := range groups {
			if pages, ok := g["pages"].([]any); ok {
				for _, p := range pages {
					if page, ok := p.(map[string]any); ok {
						if out, keep := filter(page); keep {
							kept = append(kept, out)
						}
					}
				}
			}
			if entries, ok := g["entries"].([]any); ok {
				for _, e := range entries {
					entry, ok := e.(map[string]any)
					if !ok {
						continue
					}
					tabs, _ := entry["tabs"].([]any)
					for _, t := range tabs {
						if tab, ok := t.(map[string]any); ok {
							if out, keep := filter(tab); keep {
								kept = append(kept, out)
							}
						}
					}
				}
			}
		}
		body, _ := json.Marshal(kept)
		return body
	case "permissions":
		// A242: Node's chat.access is chat.support, chat.team, chat.assign
		// and chat.canned_manage now; the chat's own tests pin them. Node had
		// no user.security, user.impersonate and user.personal_data either
		// (user management of 26 Nov 2026) and no recording permissions (recordings kept on the
		// server, 29 Nov 2026), nor audit.verify (the hash chain check, 2 Dec
		// 2026), and never sent agent.files and device.shell (the agent's
		// Files view and a headless server's shell, #620) nor
		// device.security_view (the Security tab, Wazuh phase 3) nor
		// device.respond and device.isolate (the response actions);
		// TestBootstrap counts them
		var list []string
		if json.Unmarshal(raw, &list) != nil {
			return raw
		}
		kept := []string{}
		for _, p := range list {
			if !strings.HasPrefix(p, "chat.") && !strings.HasPrefix(p, "recording.") && p != "user.security" && p != "user.impersonate" && p != "user.personal_data" && !strings.HasPrefix(p, "device.fields_") && p != "audit.verify" && p != "agent.files" && p != "device.shell" && p != "device.security_view" && p != "device.respond" && p != "device.isolate" {
				kept = append(kept, p)
			}
		}
		body, _ := json.Marshal(kept)
		return body
	}
	return raw
}

// navPages is a navigation as the list of its pages, sorted, without
// their texts, group and keywords. The new shell splits the menu into
// areas, entries and tabs with new names and search words; which pages a
// policy shows, and where they lead, is still Node's.
func navPages(nav json.RawMessage) json.RawMessage {
	var pages []map[string]any
	if json.Unmarshal(nav, &pages) != nil {
		return nav
	}
	for _, page := range pages {
		delete(page, "text")
		delete(page, "group")
		delete(page, "keywords")
	}
	sort.Slice(pages, func(i, j int) bool {
		a, _ := pages[i]["page"].(string)
		b, _ := pages[j]["page"].(string)
		return a < b
	})
	out, _ := json.Marshal(pages)
	return out
}

// TestBootstrapNavUnderPolicy verifies the new areas -> entries -> tabs
// bootstrap shape under an account policy: denied sections drop their tabs,
// empty entries disappear, and an entry's href shifts to its first remaining tab.
func TestBootstrapNavUnderPolicy(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		id := routetest.RoleIDs["operator"]
		policyBody := `{"sections":[` +
			`{"resource_key":"devices","access_level":"none"},` +
			`{"resource_key":"chat","access_level":"none"},` +
			`{"resource_key":"remote","access_level":"none"}` +
			`],"features":[]}`
		if res := admin.Do("PUT", "/api/panel/access/users/"+itoa(id), policyBody); res.Status != http.StatusOK {
			t.Fatalf("save policy: %d %s", res.Status, res.Body)
		}
		res := w.As("operator").Do("GET", "/api/console/bootstrap", "")
		if res.Status != http.StatusOK {
			t.Fatalf("bootstrap: %d %s", res.Status, res.Body)
		}
		var body struct {
			Nav []struct {
				ID      string `json:"id"`
				Entries []struct {
					ID   string `json:"id"`
					Href string `json:"href"`
					Tabs []struct {
						Page string `json:"page"`
					} `json:"tabs"`
				} `json:"entries"`
			} `json:"nav"`
		}
		if err := json.Unmarshal([]byte(res.Body), &body); err != nil {
			t.Fatal(err)
		}
		entries := map[string]struct {
			href string
			tabs []string
		}{}
		for _, a := range body.Nav {
			for _, e := range a.Entries {
				tabs := make([]string, 0, len(e.Tabs))
				for _, tab := range e.Tabs {
					tabs = append(tabs, tab.Page)
				}
				entries[a.ID+"/"+e.ID] = struct {
					href string
					tabs []string
				}{href: e.Href, tabs: tabs}
			}
		}
		// Chat lost all its tabs for operator so that entry disappears.
		if _, ok := entries["support/chat"]; ok {
			t.Errorf("support/chat should be hidden when its section is none")
		}
		// Sessions lost Remote sessions, so its href shifts to Network tools.
		if sess, ok := entries["support/sessions"]; !ok || sess.href != "/toolkit" || strings.Join(sess.tabs, ",") != "toolkit" {
			t.Errorf("support/sessions = %+v, want href /toolkit and tabs toolkit", sess)
		}
		// Devices lost All devices, so its href shifts to Address books.
		if dev, ok := entries["support/devices"]; !ok || dev.href != "/address-books" || strings.Join(dev.tabs, ",") != "address-books,sites" {
			t.Errorf("support/devices = %+v, want href /address-books and tabs address-books,sites", dev)
		}
	})
}
