package branding

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// camelName is a member name in camelCase, which no answer of the
// branding routes may hold since 4.0.0.
var camelName = regexp.MustCompile(`"[a-z][a-z0-9]*[A-Z][A-Za-z0-9]*"\s*:`)

// A server updated from a version before 4.0.0 has its settings, their
// colours and slides and its profiles stored with the old names. The
// first load renames them, keeps a row of the new name over one of the
// old, and a second load changes nothing.
func TestLoadRenamesTheSettingsStoredBefore400(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, row := range [][2]string{
			{"appName", "Nordlicht IT"},
			{"logoDarkUrl", "/uploads/logo-dark.png"},
			{"colors", `{"accentBlue":"#123456","bgPrimary":"#0a0b0c"}`},
			{"loginSlides", `[{"id":"one","slideKey":"one","imageUrl":"/img/a.jpg","title":"One"}]`},
			{"footerText", "old footer"},
			{"footer_text", "new footer"},
		} {
			if _, err := db.Exec(ctx, "INSERT INTO branding_config (key, value, updated_at) VALUES (?, ?, "+store.NowSQL(db.Dialect())+")", row[0], row[1]); err != nil {
				t.Fatal(err)
			}
		}
		profile := `{"version":"2.0","type":"neodesk-theme","branding":{"appName":"Profile Name","colors":{"accentBlue":"#654321"}}}`
		if _, err := createBrandingProfile(ctx, db, "Old", "", profile); err != nil {
			t.Fatal(err)
		}

		s := newService(t, db)
		for load := 1; load <= 2; load++ {
			b := s.LoadBranding(ctx)
			colors, _ := b.Get("colors")
			slides, _ := b.Get("login_slides")
			if b.Text("app_name") != "Nordlicht IT" || b.Text("logo_dark_url") != "/uploads/logo-dark.png" ||
				property(colors, "accent_blue") != "#123456" || property(colors, "bg_primary") != "#0a0b0c" ||
				b.Text("footer_text") != "new footer" {
				t.Errorf("load %d: settings %s", load, Stringify(b))
			}
			if got := Stringify(slides); !strings.Contains(got, `"slide_key":"one"`) || !strings.Contains(got, `"image_url":"/img/a.jpg"`) {
				t.Errorf("load %d: slides %s", load, got)
			}
			rows, err := getBrandingConfig(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			keys := map[string]string{}
			for _, row := range rows {
				keys[row.key] = row.value
			}
			if len(rows) != 5 || keys["app_name"] != "Nordlicht IT" || keys["footer_text"] != "new footer" ||
				keys["colors"] != `{"accent_blue":"#123456","bg_primary":"#0a0b0c"}` ||
				keys["login_slides"] != `[{"id":"one","slide_key":"one","image_url":"/img/a.jpg","title":"One"}]` {
				t.Errorf("load %d: rows %v", load, keys)
			}
			data, err := listBrandingProfileData(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) != 1 || data[0] != `{"version":"2.0","type":"neodesk-theme","branding":{"app_name":"Profile Name","colors":{"accent_blue":"#654321"}}}` {
				t.Errorf("load %d: profile %v", load, data)
			}
		}
		if got := Stringify(s.StoredBranding()); camelName.MatchString(got) {
			t.Errorf("a camelCase name is left in the settings: %s", got)
		}
		// converted once: a later start reads and writes nothing more
		if written, err := convertOldKeys(ctx, db); written != 0 || err != nil {
			t.Errorf("a conversion after the loads wrote %d rows (%v)", written, err)
		}
	})
}

// A theme file a version before 4.0.0 exported names its settings the old
// way and is refused, whichever part holds the old name; one written now
// is applied.
func TestImportRefusesThemeFilesFromBefore400(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db)
		for _, old := range []string{
			`{"version":"2.0","type":"neodesk-theme","branding":{"appName":"Old"}}`,
			`{"version":"2.0","type":"neodesk-theme","appearance":{"identity":{"appName":"Old"}}}`,
			`{"type":"neodesk-theme","branding":{"app_name":"Old","colors":{"accentBlue":"#123456"}}}`,
		} {
			preset, err := parseJSON(old)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := s.ImportPreset(ctx, preset); ok || err != ErrOldThemeFile {
				t.Errorf("%s: ok %v, err %v", old, ok, err)
			}
		}
		if got := s.StoredBranding().Text("app_name"); got == "Old" {
			t.Errorf("an old theme file was applied")
		}
		exported, err := s.ExportPreset()
		if err != nil {
			t.Fatal(err)
		}
		if text := Stringify(exported); camelName.MatchString(text) {
			t.Errorf("the export holds a camelCase name: %s", text)
		}
		branding, _ := exported.Get("branding")
		branding.(*Object).Set("app_name", "New")
		if ok, err := s.ImportPreset(ctx, exported); !ok || err != nil {
			t.Fatalf("import of a new theme file: ok %v, err %v", ok, err)
		}
		if got := s.StoredBranding().Text("app_name"); got != "New" {
			t.Errorf("after the import app_name = %q", got)
		}
	})
}

// No answer about the appearance holds a camelCase name.
func TestAppearanceAnswersHaveNoCamelCaseNames(t *testing.T) {
	s := newService(t, storetest.Migrated(t))
	ctx := context.Background()
	s.LoadBranding(ctx)
	model, err := s.GetAppearanceModel(s.StoredBranding())
	if err != nil {
		t.Fatal(err)
	}
	public, err := s.GetPublicAppearance()
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{
		"stored":     s.StoredBranding(),
		"in effect":  s.GetBranding(),
		"appearance": model,
		"public":     public,
		"sign-in":    s.SignInBranding(),
		"bootstrap":  s.BootstrapBranding("x"),
	} {
		if got := Stringify(v); camelName.MatchString(got) {
			t.Errorf("%s: %s", name, camelName.FindString(got))
		}
	}
}

// A conversion that fails on a database the load can read says so; one
// whose table cannot be read is left to the load, which says it once.
func TestLoadReportsAFailedConversionOnce(t *testing.T) {
	db := storetest.Migrated(t)
	s := newService(t, db)
	ctx := context.Background()
	if _, err := db.Exec(ctx, "INSERT INTO branding_config (key, value, updated_at) VALUES ('appName', 'Old', '2026-01-02 03:04:05')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "ALTER TABLE branding_profiles RENAME TO branding_profiles_gone"); err != nil {
		t.Fatal(err)
	}
	var logged []string
	s.opts.Logf = func(format string, args ...any) { logged = append(logged, format) }
	s.LoadBranding(ctx)
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "[Branding] Failed to rename the settings stored before 4.0.0") {
		t.Errorf("log lines: %q", logged)
	}
}
