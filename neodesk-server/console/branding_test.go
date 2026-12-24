package console

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The console loads the stored branding at start, before it listens, and
// renames a setting stored before 4.0.0 (here appName) on the way. A
// palettes file that cannot be read stops the start, as it stopped the
// Node console.
func TestBrandingAtStart(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, "INSERT INTO branding_config (key, value, updated_at) VALUES ('appName', 'Stored', '2026-01-02 03:04:05')"); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Host: "127.0.0.1", DataDir: t.TempDir(), UploadsDir: t.TempDir(),
		LangDir: "static/files/lang", WebUIDir: t.TempDir(), DefaultLanguage: "en",
		PalettesFile: filepath.Join("branding", "testdata", "console", "config", "theme-palettes.json"),
		Getenv:       testEnv,
	}
	s, err := New(ctx, Options{Config: cfg, Store: db, API: http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Deps().Branding.GetBranding().Text("app_name"); got != "NeoDesk" {
		t.Errorf("app_name before Start = %q", got)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, rev := s.Deps().Branding.GetBranding().Text("app_name"), s.Deps().Branding.Revision(); got != "Stored" || rev != "be1482b7" {
		t.Errorf("after Start: app_name %q, revision %q", got, rev)
	}
	s.Stop()

	missing := &config.Config{Host: "127.0.0.1", DataDir: t.TempDir(), PalettesFile: filepath.Join(t.TempDir(), "missing.json"),
		Getenv: func(string) string { return testSecret }}
	if _, err := New(context.Background(), Options{Config: missing, Store: storetest.Migrated(t), API: http.NotFoundHandler()}); err == nil {
		t.Error("the console was built without its palettes file")
	}
}
