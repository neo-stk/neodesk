package branding

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// storedMode is the row branding_mode of server_config, "" without one.
func storedMode(t testing.TB, db *store.DB) string {
	t.Helper()
	mode, _, err := readConfig(context.Background(), db, brandmode.Key)
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

func setConfig(t testing.TB, db *store.DB, key, value string) {
	t.Helper()
	ctx := context.Background()
	create := db.Pick(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '')`)
	if _, err := db.Exec(ctx, create); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		t.Fatal(err)
	}
}

// insertRows writes settings past the service, as an older version left
// them, without loading.
func insertRows(t testing.TB, db *store.DB, rows ...[2]string) {
	t.Helper()
	for _, row := range rows {
		if _, err := db.Exec(context.Background(), "INSERT INTO branding_config (key, value, updated_at) VALUES (?, ?, "+store.NowSQL(db.Dialect())+")", row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
}

// The upgrade: a server gets its mode at the first load from what it has
// stored. Own name, logo or colours, in the console's settings or in the
// client branding, mean custom; anything else means NeoDesk.
func TestModeOfAnUpgradedServer(t *testing.T) {
	cases := []struct {
		name   string
		rows   [][2]string
		config [][2]string
		want   string
	}{
		{name: "untouched", want: brandmode.NeoDesk},
		{name: "own name", rows: [][2]string{{"app_name", "Nordlicht IT"}}, want: brandmode.Custom},
		{name: "own logo", rows: [][2]string{{"logo_type", "image"}, {"logo_url", "/uploads/logo-0123456789abcdef.png"}}, want: brandmode.Custom},
		{name: "own colours", rows: [][2]string{{"colors", `{"accent_blue":"#c2410c"}`}}, want: brandmode.Custom},
		{name: "own footer", rows: [][2]string{{"footer_text", "Nordlicht IT GmbH"}}, want: brandmode.Custom},
		{name: "badge switched off", rows: [][2]string{{"show_powered_by", "false"}}, want: brandmode.Custom},
		{name: "rows that hold the defaults", rows: [][2]string{{"app_name", "NeoDesk"}, {"appearance_schema_version", "2"}, {"colors", "{}"}}, want: brandmode.NeoDesk},
		{name: "only the theme", rows: [][2]string{{"theme_mode", "dark"}}, want: brandmode.NeoDesk},
		{name: "client company name", config: [][2]string{{"branding_company_name", "Nordlicht IT"}}, want: brandmode.Custom},
		{name: "client logo", config: [][2]string{{"branding_logo", `{"mime":"image/png","data_base64":"iVBORw0KGgo="}`}}, want: brandmode.Custom},
		{name: "client phone", config: [][2]string{{"branding_phone", "+49 40 1234"}}, want: brandmode.Custom},
		{name: "client defaults saved", config: [][2]string{{"branding_company_name", "NeoDesk"}, {"branding_accent_color", "#4F6EF7"}, {"branding_colors", "{}"}, {"branding_revision", "1764000000000"}}, want: brandmode.NeoDesk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Migrated(t)
			insertRows(t, db, tc.rows...)
			for _, c := range tc.config {
				setConfig(t, db, c[0], c[1])
			}
			s := newModeService(t, db)
			s.LoadBranding(context.Background())
			if got := s.Mode(); got != tc.want {
				t.Errorf("mode after the first load: %q, want %q", got, tc.want)
			}
			if got := storedMode(t, db); got != tc.want {
				t.Errorf("stored mode: %q, want %q", got, tc.want)
			}
			// The upgrade changes nothing a client sees
			if revision, _, _ := readConfig(context.Background(), db, "branding_revision"); revision != configValue(tc.config, "branding_revision") {
				t.Errorf("the upgrade moved the client branding's revision to %q", revision)
			}
		})
	}
}

func configValue(config [][2]string, key string) string {
	for _, c := range config {
		if c[0] == key {
			return c[1]
		}
	}
	return ""
}

// A stored mode is kept: the load never guesses again.
func TestStoredModeWins(t *testing.T) {
	db := storetest.Migrated(t)
	insertRows(t, db, [2]string{"app_name", "Nordlicht IT"})
	setConfig(t, db, brandmode.Key, brandmode.NeoDesk)
	s := newModeService(t, db)
	s.LoadBranding(context.Background())
	if s.Mode() != brandmode.NeoDesk || s.GetBranding().Text("app_name") != "NeoDesk" {
		t.Errorf("mode %q, app_name %q: a server in NeoDesk mode with a stored name shows NeoDesk", s.Mode(), s.GetBranding().Text("app_name"))
	}
}

// NeoDesk mode answers the defaults although custom values are stored,
// and custom mode brings them back.
func TestNeoDeskModeShowsTheDefaults(t *testing.T) {
	ctx := context.Background()
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		insertRows(t, db,
			[2]string{"app_name", "Nordlicht IT"},
			[2]string{"app_description", "Remote support"},
			[2]string{"logo_type", "text"},
			[2]string{"logo_text", "Nordlicht"},
			[2]string{"footer_text", "Nordlicht IT GmbH"},
			[2]string{"colors", `{"accent_blue":"#c2410c"}`},
			[2]string{"custom_css", "body{outline:1px solid red}"},
			[2]string{"theme_mode", "dark"},
		)
		s := newModeService(t, db)
		s.LoadBranding(ctx)
		if !s.Custom() {
			t.Fatalf("mode %q, want custom", s.Mode())
		}
		customRevision := s.Revision()
		customCSS := mustCSS(t, s)

		if err := s.SetMode(ctx, brandmode.NeoDesk); err != nil {
			t.Fatal(err)
		}
		b := s.GetBranding()
		defaults := DefaultBranding()
		for _, key := range defaults.Keys() {
			want := Stringify(property(defaults, key))
			if key == "theme_mode" {
				want = `"dark"` // no part of a brand: it applies in both modes
			}
			if got := Stringify(property(b, key)); got != want {
				t.Errorf("NeoDesk mode, %s: %s, want %s", key, got, want)
			}
		}
		if got := s.AppName("Configured"); got != "NeoDesk" {
			t.Errorf("AppName in NeoDesk mode: %q", got)
		}
		if got := s.BootstrapBranding("Configured"); got.Text("app_name") != "NeoDesk" || got.Text("footer_text") != "" || got.Text("logo_text") != "" || got.Text("mode") != brandmode.NeoDesk {
			t.Errorf("bootstrap in NeoDesk mode: %s", Stringify(got))
		}
		if got := s.SignInBranding(); got.Text("footer_text") != "" || got.Text("logo_type") != "default" {
			t.Errorf("sign-in page in NeoDesk mode: %s", Stringify(got))
		}
		if css := mustCSS(t, s); css == customCSS || strings.Contains(css, "outline:1px solid red") || strings.Contains(css, "#c2410c") {
			t.Errorf("the stylesheet of NeoDesk mode carries the hoster's colours or CSS")
		}
		if s.Revision() == customRevision {
			t.Errorf("the revision stayed %q over a switch of the mode", customRevision)
		}
		// What is stored stays, and is what the settings page edits
		if got := s.StoredBranding(); got.Text("app_name") != "Nordlicht IT" || got.Text("footer_text") != "Nordlicht IT GmbH" {
			t.Errorf("stored settings in NeoDesk mode: app_name %q, footer_text %q", got.Text("app_name"), got.Text("footer_text"))
		}
		if preset, err := s.ExportPreset(); err != nil || Stringify(Field(Field(preset, "branding"), "app_name")) != `"Nordlicht IT"` {
			t.Errorf("export in NeoDesk mode: %v, %v", Field(Field(preset, "branding"), "app_name"), err)
		}

		if err := s.SetMode(ctx, brandmode.Custom); err != nil {
			t.Fatal(err)
		}
		b = s.GetBranding()
		if b.Text("app_name") != "Nordlicht IT" || b.Text("logo_text") != "Nordlicht" || b.Text("footer_text") != "Nordlicht IT GmbH" {
			t.Errorf("back in custom mode: app_name %q, logo_text %q, footer_text %q", b.Text("app_name"), b.Text("logo_text"), b.Text("footer_text"))
		}
		if mustCSS(t, s) != customCSS || s.Revision() != customRevision {
			t.Errorf("back in custom mode the stylesheet or the revision differ from before")
		}
		// A second service on the same database, as another instance or
		// the next start, reads the mode
		other := newModeService(t, db)
		other.LoadBranding(ctx)
		if !other.Custom() {
			t.Errorf("a second service reads mode %q", other.Mode())
		}
	})
}

func TestSetModeRefusesOtherValues(t *testing.T) {
	db := storetest.Migrated(t)
	s := newModeService(t, db)
	s.LoadBranding(context.Background())
	for _, mode := range []string{"", "Custom", "white-label"} {
		if err := s.SetMode(context.Background(), mode); err == nil {
			t.Errorf("SetMode(%q) was taken", mode)
		}
	}
	if got := storedMode(t, db); got != brandmode.NeoDesk {
		t.Errorf("stored mode after refused writes: %q", got)
	}
}

// A switch of the mode gives the client branding a new revision, so
// desktop clients fetch it again.
func TestSetModeMovesTheClientRevision(t *testing.T) {
	ctx := context.Background()
	db := storetest.Migrated(t)
	setConfig(t, db, "branding_revision", "1")
	s := newModeService(t, db)
	s.LoadBranding(ctx)
	if err := s.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	if revision, _, _ := readConfig(ctx, db, "branding_revision"); revision == "1" || revision == "" {
		t.Errorf("client revision after the switch: %q", revision)
	}
}

// A save and a reset leave the mode.
func TestWritesLeaveTheMode(t *testing.T) {
	ctx := context.Background()
	db := storetest.Migrated(t)
	s := newModeService(t, db)
	s.LoadBranding(ctx)
	if s.Custom() {
		t.Fatal("a new server starts in custom mode")
	}
	if err := s.SaveBranding(ctx, object("theme_mode", "light")); err != nil {
		t.Fatal(err)
	}
	if s.Custom() || s.GetBranding().Text("theme_mode") != "light" {
		t.Errorf("after saving the theme: mode %q, theme_mode %q", s.Mode(), s.GetBranding().Text("theme_mode"))
	}
	// A name of its own is stored, and not in effect until the mode is custom
	if err := s.SaveBranding(ctx, object("app_name", "Nordlicht IT")); err != nil {
		t.Fatal(err)
	}
	if s.Custom() || s.GetBranding().Text("app_name") != "NeoDesk" || s.StoredBranding().Text("app_name") != "Nordlicht IT" || s.PoweredBy() {
		t.Errorf("after saving a name in NeoDesk mode: mode %q, app_name %q, stored %q, badge %v",
			s.Mode(), s.GetBranding().Text("app_name"), s.StoredBranding().Text("app_name"), s.PoweredBy())
	}
	if err := s.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	if !s.Custom() || s.GetBranding().Text("app_name") != "Nordlicht IT" || !s.PoweredBy() {
		t.Errorf("in custom mode: mode %q, app_name %q, badge %v", s.Mode(), s.GetBranding().Text("app_name"), s.PoweredBy())
	}
	// The reset deletes the settings and leaves the mode: custom mode with
	// nothing of the hoster's own, which still carries the badge
	if err := s.ResetBranding(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Custom() || s.GetBranding().Text("app_name") != "NeoDesk" || !s.PoweredBy() {
		t.Errorf("after the reset: mode %q, app_name %q, badge %v", s.Mode(), s.GetBranding().Text("app_name"), s.PoweredBy())
	}
	// The next load keeps the stored mode, as a restart does
	other := newModeService(t, db)
	other.LoadBranding(ctx)
	if !other.Custom() {
		t.Errorf("after a restart the mode is %q, want the stored custom", other.Mode())
	}
}

// The badge is shown in custom mode and never in NeoDesk mode. The line
// "Powered by NeoDesk" of the sign-in page, the console and the download
// page, which is older than the badge, is on in both modes. The two stored
// switches do nothing and cannot be turned off, until the gate opens.
func TestPoweredByAndTheGate(t *testing.T) {
	ctx := context.Background()
	db := storetest.Migrated(t)
	// a server that had both switches off before the upgrade
	insertRows(t, db, [2]string{"app_name", "Nordlicht IT"}, [2]string{"show_powered_by", "false"}, [2]string{"agent_show_powered_by", "false"})
	s := newModeService(t, db)
	s.LoadBranding(ctx)

	// the badge, the badge of the download page, then the line of the
	// sign-in page, of the console and of the download page
	shown := func() [5]bool {
		return [5]bool{
			s.PoweredBy(), s.DownloadPoweredBy(),
			Truthy(Field(s.SignInBranding(), "show_powered_by")), Truthy(Field(s.BootstrapBranding(""), "show_powered_by")),
			s.GetBranding().Text("agent_show_powered_by") != "false",
		}
	}
	all, neodesk := [5]bool{true, true, true, true, true}, [5]bool{false, false, true, true, true}
	if got := shown(); got != all {
		t.Errorf("custom mode, both switches stored off, gate closed: badge %v, want everywhere", got)
	}
	if Truthy(Field(s.BootstrapBranding(""), "can_hide_powered_by")) {
		t.Error("the bootstrap says the server may hide the badge")
	}
	// The stored values and their rows stay
	if v, _ := storedValue(t, s, "show_powered_by"); v != "false" {
		t.Errorf("stored show_powered_by: %q", v)
	}

	// A save cannot turn a switch off
	insertOn := func() {
		t.Helper()
		if _, err := db.Exec(ctx, "UPDATE branding_config SET value = 'true' WHERE key IN ('show_powered_by', 'agent_show_powered_by')"); err != nil {
			t.Fatal(err)
		}
		s.LoadBranding(ctx)
	}
	insertOn()
	for _, updates := range []any{
		object("show_powered_by", "false", "agent_show_powered_by", "false"),
		object("show_powered_by", false, "agent_show_powered_by", false),
		mustParse(t, `{"appearance":{"footer":{"show_powered_by":false},"agent":{"agent_show_powered_by":false}}}`),
	} {
		if err := s.SaveBranding(ctx, updates); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"show_powered_by", "agent_show_powered_by"} {
			if v, _ := storedValue(t, s, key); v != "true" {
				t.Errorf("gate closed: a save of %s stored %s = %q", Stringify(updates), key, v)
			}
		}
	}
	if got := shown(); got != all {
		t.Errorf("after the refused saves: badge %v", got)
	}

	// NeoDesk mode shows none, whatever is stored
	if err := s.SetMode(ctx, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	if got := shown(); got != neodesk {
		t.Errorf("NeoDesk mode: %v, want no badge and the lines as before the mode, %v", got, neodesk)
	}
	if err := s.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}

	// The gate opens: the switches work again, with nothing else changed
	t.Run("gate open", func(t *testing.T) {
		gate.OpenHidePoweredBy(t)
		if !Truthy(Field(s.BootstrapBranding(""), "can_hide_powered_by")) {
			t.Error("the bootstrap does not say the server may hide the badge")
		}
		if got := shown(); got != all {
			t.Errorf("gate open, switches stored on: badge %v", got)
		}
		if err := s.SaveBranding(ctx, object("show_powered_by", "false")); err != nil {
			t.Fatal(err)
		}
		if got, want := shown(), [5]bool{false, true, false, false, true}; got != want {
			t.Errorf("gate open, show_powered_by off: badge %v, want %v", got, want)
		}
		if err := s.SaveBranding(ctx, object("agent_show_powered_by", false, "show_powered_by", true)); err != nil {
			t.Fatal(err)
		}
		if got, want := shown(), [5]bool{true, false, true, true, false}; got != want {
			t.Errorf("gate open, agent_show_powered_by off: badge %v, want %v", got, want)
		}
	})
	// Closed again, the switch that was turned off does nothing
	if got := shown(); got != all {
		t.Errorf("gate closed again: badge %v, want everywhere", got)
	}
}

// The custom theme is the hoster's colours. NeoDesk mode does not apply
// them, so a stored custom theme shows as the default one there (the
// visitor's own light or dark), and not as the dark palette the stylesheet
// would lay the empty default colours over. The stored theme stays and is
// back with custom mode. Light and dark apply in both modes.
func TestNeoDeskModeShowsNoCustomTheme(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		setRows(t, s, [2]string{"theme_mode", "custom"}, [2]string{"colors", `{"bg_primary":"#fff7ed","text_primary":"#1b1e1f","accent_blue":"#7c3aed"}`})
		s.pinned = brandmode.Custom
		s.LoadBranding(context.Background())
		custom := mustCSS(t, s)
		if s.ThemeMode() != "custom" || !strings.Contains(custom, "#fff7ed") {
			t.Fatalf("custom mode: theme %q, stylesheet without the stored background:\n%s", s.ThemeMode(), custom)
		}

		s.pinned = brandmode.NeoDesk
		s.LoadBranding(context.Background())
		if got := s.GetBranding().Text("theme_mode"); got != "system" {
			t.Errorf("NeoDesk mode with the custom theme stored: the theme in effect is %q, want system", got)
		}
		if got := s.ThemeMode(); got != "system" {
			t.Errorf("NeoDesk mode: the boot script's theme is %q, want system", got)
		}
		css := mustCSS(t, s)
		light := s.palette("light").Text("bg_primary")
		if strings.Contains(css, "#fff7ed") || strings.Contains(css, "#7c3aed") {
			t.Errorf("NeoDesk mode shows stored colours:\n%s", css)
		}
		if light == "" || !strings.Contains(css, "--bg-primary: "+light+";") || !strings.Contains(css, "color-scheme: light dark;") ||
			!strings.Contains(css, "@media (prefers-color-scheme: dark)") {
			t.Errorf("NeoDesk mode with the custom theme stored is not the system theme (light %s, dark for a dark device):\n%s", light, css)
		}
		if got := s.StoredBranding().Text("theme_mode"); got != "custom" {
			t.Errorf("the stored theme is %q, want custom still", got)
		}

		// Light and dark are NeoDesk's own palettes and stay
		for _, mode := range []string{"light", "dark"} {
			setRows(t, s, [2]string{"theme_mode", mode})
			s.LoadBranding(context.Background())
			if got := s.ThemeMode(); got != mode {
				t.Errorf("NeoDesk mode with the %s theme stored shows %q", mode, got)
			}
		}

		setRows(t, s, [2]string{"theme_mode", "custom"}, [2]string{"colors", `{"bg_primary":"#fff7ed","text_primary":"#1b1e1f","accent_blue":"#7c3aed"}`})
		s.pinned = brandmode.Custom
		s.LoadBranding(context.Background())
		if s.ThemeMode() != "custom" || mustCSS(t, s) != custom {
			t.Errorf("back in custom mode the custom theme is not as before: theme %q", s.ThemeMode())
		}
	})
}
