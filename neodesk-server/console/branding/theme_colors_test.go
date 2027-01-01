package branding

import (
	"context"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// brandedTheme is a theme file of a brand, as an admin may add one to the
// themes folder: its own theme mode, name, text logo, fonts and colours.
const brandedTheme = `{
  "version": "1.0",
  "type": "neodesk-theme",
  "displayName": "Example Core Server",
  "branding": {
    "theme_mode": "custom",
    "app_name": "Example Core Server",
    "app_description": "Example Device Management",
    "logo_type": "text",
    "logo_text": "example",
    "logo_text_accent": "Core Server",
    "logo_icon": "",
    "logo_svg": "",
    "logo_url": "",
    "favicon_svg": "",
    "font_heading": "Space Grotesk",
    "font_body": "Inter",
    "colors": {
      "bg_primary": "#0c0f14",
      "bg_secondary": "#12161e",
      "bg_tertiary": "#1a1f2b",
      "bg_elevated": "#252b38",
      "text_primary": "#e8ecf1",
      "text_secondary": "#8a94a6",
      "accent_blue": "#ffd600",
      "accent_blue_hover": "#ffe040",
      "accent_blue_muted": "#c8a800",
      "accent_green": "#2ea44f",
      "accent_green_hover": "#3fb950",
      "accent_green_muted": "#2ea44f",
      "accent_red": "#f85149",
      "accent_red_hover": "#ff6b6b",
      "accent_red_muted": "#f85149",
      "accent_yellow": "#ffd600",
      "accent_yellow_hover": "#ffe040",
      "accent_yellow_muted": "#c8a800",
      "accent_purple": "#a371f7",
      "accent_purple_hover": "#bc8cff",
      "accent_purple_muted": "#a371f7",
      "border_primary": "#6e7481",
      "border_secondary": "#1a1f2b"
    }
  }
}`

// shippedThemes is a service on db with the theme files the console ships
// (console/static/files/themes), not the recorded copies, and brandedTheme
// beside them as branded.json.
func shippedThemes(t testing.TB, db *store.DB) *Service {
	t.Helper()
	dir := t.TempDir()
	opts := fixtureOptions(dir)
	opts.DB = db
	opts.ThemesDir = filepath.Join(dir, "themes")
	if err := os.MkdirAll(opts.ThemesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shipped := filepath.Join("..", "static", "files", "themes")
	entries, err := os.ReadDir(shipped)
	if err != nil || len(entries) == 0 {
		t.Fatalf("theme files: %v", err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(shipped, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(opts.ThemesDir, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(opts.ThemesDir, "branded.json"), []byte(brandedTheme), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func applyShipped(t testing.TB, s *Service, id string) {
	t.Helper()
	result, err := s.ApplyTheme(context.Background(), id)
	if err != nil || result != ThemeApplied {
		t.Fatalf("ApplyTheme(%q) = %v, %v", id, result, err)
	}
}

// A built-in theme shows its colours (BUGS L364): the theme files set the
// theme mode, and the NeoDesk themes take back the name, logo and fonts a
// branded theme set.
func TestBuiltinThemesShowTheirColours(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := shippedThemes(t, db)

		applyShipped(t, s, "branded")
		b := s.GetBranding()
		if got := b.Text("theme_mode"); got != "custom" {
			t.Errorf("after the branded theme the theme mode is %q, want custom", got)
		}
		if got := b.Text("app_name"); got != "Example Core Server" {
			t.Errorf("after the branded theme the name is %q", got)
		}
		if css := mustCSS(t, s); !strings.Contains(stripConsoleRules(css), "--accent-blue: #ffd600;") {
			t.Errorf("after the branded theme the accent is not the theme's yellow:\n%s", css)
		}

		applyShipped(t, s, "light")
		b = s.GetBranding()
		for key, want := range map[string]string{
			"theme_mode": "light", "app_name": "NeoDesk", "logo_type": "default",
			"logo_text": "", "logo_text_accent": "", "font_heading": "", "font_body": "",
		} {
			if got := b.Text(key); got != want {
				t.Errorf("after NeoDesk Light %s = %q, want %q", key, got, want)
			}
		}

		applyShipped(t, s, "default")
		if got := s.GetBranding().Text("theme_mode"); got != "dark" {
			t.Errorf("after NeoDesk Dark the theme mode is %q, want dark", got)
		}
	})
}

// mixHex is a #rrggbb colour moved toward black (to < 0) or white (to > 0)
// by the share given, each channel rounded.
func mixHexForTest(hex string, toward byte, share float64) string {
	c, _ := hexToRGB(hex)
	mix := func(v int) int {
		return int(float64(v)+(float64(toward)-float64(v))*share+0.5) - 0
	}
	return "#" + hex2(mix(c.r)) + hex2(mix(c.g)) + hex2(mix(c.b))
}

func hex2(v int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[v>>4], digits[v&15]})
}

// Custom colours get hover and tint shades made from them (BUGS L365),
// not those of the built-in dark palette: darker on a light page, lighter
// on a dark one. Shades a theme file stored stay.
func TestCustomColoursHaveTheirOwnHoverShades(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		setRows(t, s, [2]string{"theme_mode", "custom"},
			[2]string{"colors", `{"bg_primary":"#ffffff","accent_blue":"#6633cc","accent_red":"#b00020","accent_green":"#1c7a3b","accent_green_hover":"#123456"}`})
		css := mustCSS(t, s)
		darkBlueHover, _ := s.palette("dark").Get("accent_blue_hover")
		for _, want := range []string{
			"--accent-blue-hover: " + mixHexForTest("#6633cc", 0, 0.15) + ";",
			"--accent-blue-muted: rgba(102, 51, 204, 0.15);",
			"--accent-red-hover: " + mixHexForTest("#b00020", 0, 0.15) + ";",
		} {
			if i := strings.Index(css, want); i < 0 || i < strings.Index(css, consoleRulesMark) {
				t.Errorf("the rules for the console's pages lack %q in:\n%s", want, css)
			}
		}
		if mark := strings.Index(css, consoleRulesMark); mark >= 0 && strings.Contains(css[mark:], "--accent-green-hover") {
			t.Errorf("a stored hover shade was replaced:\n%s", css)
		}
		if darkBlueHover == mixHexForTest("#6633cc", 0, 0.15) {
			t.Fatal("the test colour gives the dark palette's hover")
		}

		// a dark page: lighter shades
		setRows(t, s, [2]string{"theme_mode", "custom"}, [2]string{"colors", `{"bg_primary":"#101418","accent_blue":"#6633cc"}`})
		if css := mustCSS(t, s); !strings.Contains(css, "--accent-blue-hover: "+mixHexForTest("#6633cc", 255, 0.2)+";") {
			t.Errorf("on a dark page the hover is not lighter:\n%s", css)
		}

		// not custom: the built-in palettes, with no stored colour but the
		// accent (TestTheBrandAccentAppliesInEveryTheme)
		setRows(t, s, [2]string{"theme_mode", "light"}, [2]string{"colors", `{"accent_red":"#b00020"}`})
		if css := mustCSS(t, s); strings.Contains(css, consoleRulesMark) {
			t.Errorf("the light theme got shades of stored colours:\n%s", css)
		}
	})
}

// shadeForTest is the first shade of an accent, mixed toward black (light
// page) or white (dark page) in twentieths, that reaches 4.5:1 on the
// surface: what a built-in theme shows of a brand accent.
func shadeForTest(t *testing.T, accent, surface string, dark bool) string {
	t.Helper()
	toward := byte(0)
	if dark {
		toward = 255
	}
	for step := 0; step < 20; step++ {
		shade := mixHexForTest(accent, toward, float64(step)/20)
		if ratio, ok := ContrastRatio(shade, surface); !ok {
			t.Fatalf("no contrast of %s on %s", shade, surface)
		} else if ratio >= 4.5 {
			return shade
		}
	}
	t.Fatalf("no shade of %s reads on %s", accent, surface)
	return ""
}

// The accent colour of the Branding tab (colors.accent_blue) is the
// brand's: it reaches the buttons in the light, dark and system themes
// too, not only in the custom theme, and the palettes the boot script
// sends for a viewer's own light or dark choice carry it. Each theme
// shows it in a shade that reads as text on that theme. The other stored
// colours stay with the custom theme.
func TestTheBrandAccentAppliesInEveryTheme(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		const accent = "#c2410c"
		surfaces := s.accentSurfaces()
		// This orange reads on the light theme as it is, and is too dark for the dark one
		lightAccent, darkAccent := accent, shadeForTest(t, accent, surfaces.dark, true)
		if darkAccent == accent {
			t.Fatalf("the test's accent %s reads on the dark surface %s: pick a darker one", accent, surfaces.dark)
		}
		if got := shadeForTest(t, accent, surfaces.light, false); got != accent {
			t.Fatalf("the test's accent %s does not read on the light surface %s (%s does)", accent, surfaces.light, got)
		}
		lightHover, darkHover := mixHexForTest(lightAccent, 0, 0.15), mixHexForTest(darkAccent, 255, 0.2)
		muted := func(hex string) string {
			c, _ := hexToRGB(hex)
			return fmt.Sprintf("rgba(%d, %d, %d, 0.15)", c.r, c.g, c.b)
		}
		rule := func(dark bool) string {
			shown, hover := lightAccent, lightHover
			if dark {
				shown, hover = darkAccent, darkHover
			}
			return ":root {\n    --accent-blue: " + shown + ";\n    --accent-blue-hover: " + hover + ";\n    --accent-blue-muted: " + muted(shown) + ";\n}\n"
		}
		// White text reads better on the orange the light theme shows, black
		// on the lighter shade of the dark theme. Both rules are there in
		// every theme: a viewer can pick the other theme for themselves
		onAccent := "html:root[data-theme='light'] {\n    --on-accent: #ffffff;\n}\n" +
			"html:root[data-theme='dark'] {\n    --on-accent: #000000;\n}\n"
		for _, c := range []struct{ mode, want string }{
			{"light", rule(false) + onAccent},
			{"dark", rule(true) + onAccent},
			{"system", rule(false) + "@media (prefers-color-scheme: dark) {\n" + rule(true) + "}\n" + onAccent},
		} {
			setRows(t, s, [2]string{"theme_mode", c.mode}, [2]string{"colors", `{"accent_blue":"#C2410C","accent_red":"#b00020"}`})
			css := mustCSS(t, s)
			mark := strings.Index(css, consoleRulesMark)
			if mark < 0 || !strings.Contains(css[mark:], c.want) {
				t.Errorf("%s theme: the rules for the console's pages lack the accent %q in:\n%s", c.mode, c.want, css)
			}
			if strings.Contains(css, "#b00020") {
				t.Errorf("%s theme: a stored colour other than the accent applies:\n%s", c.mode, css)
			}
			palettes := s.BootPalettes()
			light, _ := palettes.Get("light")
			dark, _ := palettes.Get("dark")
			if l, d := light.(*Object), dark.(*Object); l.Text("accent_blue") != lightAccent || l.Text("accent_blue_hover") != lightHover ||
				d.Text("accent_blue") != darkAccent || d.Text("accent_blue_hover") != darkHover || l.Text("accent_red") == "#b00020" {
				t.Errorf("%s theme: boot palettes %s", c.mode, clip(Stringify(palettes)))
			}
		}
		// a light accent gets black text
		setRows(t, s, [2]string{"theme_mode", "dark"}, [2]string{"colors", `{"accent_blue":"#fde68a"}`})
		if css := mustCSS(t, s); !strings.Contains(css, "html:root[data-theme='dark'] {\n    --on-accent: #000000;") ||
			!strings.Contains(css, "--accent-blue: #fde68a;") {
			t.Errorf("a light accent does not stay as it is on the dark theme, with black text:\n%s", css)
		}
		// #rgb counts as the same colour
		setRows(t, s, [2]string{"theme_mode", "light"}, [2]string{"colors", `{"accent_blue":"#b30"}`})
		if css := mustCSS(t, s); !strings.Contains(css, "--accent-blue: #bb3300;") {
			t.Errorf("a #rgb accent does not apply:\n%s", css)
		}

		// NeoDesk mode: NeoDesk's palettes, whatever is stored
		s.pinned = brandmode.NeoDesk
		setRows(t, s, [2]string{"theme_mode", "light"}, [2]string{"colors", `{"accent_blue":"#c2410c"}`})
		if css := mustCSS(t, s); strings.Contains(css, accent) {
			t.Errorf("NeoDesk mode shows the stored accent:\n%s", css)
		}
		if light, _ := s.BootPalettes().Get("light"); light.(*Object).Text("accent_blue") == accent {
			t.Error("NeoDesk mode sends the stored accent in the boot palettes")
		}
	})
}

// A brand has one accent, and the light and the dark theme each show it in
// a shade that reads as text there (4.5:1 on the theme's second surface):
// the colour itself where it does, else darker on the light theme and
// lighter on the dark one. Before, a colour saved for one theme left the
// links of the other unreadable: the dark theme's own light blue on white,
// a navy on near black.
func TestABrandAccentReadsOnBothThemes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		surfaces := s.accentSurfaces()
		if !reHashHex6.MatchString(surfaces.light) || !reHashHex6.MatchString(surfaces.dark) {
			t.Fatalf("surfaces %+v", surfaces)
		}
		darker := func(a, b string) bool {
			x, _ := hexToRGB(a)
			y, _ := hexToRGB(b)
			return luminance(x) < luminance(y)
		}
		for _, c := range []struct {
			name, accent        string
			keepLight, keepDark bool
		}{
			{"the dark theme's own blue", "#58a6ff", false, true},
			{"the light theme's own blue", "#1b62cf", true, false},
			{"a navy", "#1e3a8a", true, false},
			{"a yellow", "#facc15", false, true},
			{"black", "#000000", true, false},
			{"white", "#ffffff", false, true},
		} {
			for _, mode := range []string{"light", "dark", "system"} {
				setRows(t, s, [2]string{"theme_mode", mode}, [2]string{"colors", `{"accent_blue":"` + c.accent + `"}`})
				palettes := s.BootPalettes()
				css := mustCSS(t, s)
				for _, theme := range []struct {
					name    string
					dark    bool
					surface string
					keep    bool
				}{{"light", false, surfaces.light, c.keepLight}, {"dark", true, surfaces.dark, c.keepDark}} {
					p, _ := palettes.Get(theme.name)
					shown := p.(*Object).Text("accent_blue")
					ratio, ok := ContrastRatio(shown, theme.surface)
					if !ok || ratio < 4.5 {
						t.Errorf("%s, default theme %s: the %s theme shows %s, %.2f:1 on %s", c.name, mode, theme.name, shown, ratio, theme.surface)
					}
					if theme.keep && shown != c.accent {
						t.Errorf("%s reads on the %s theme and is shown as %s", c.name, theme.name, shown)
					}
					if !theme.keep && (shown == c.accent || darker(shown, c.accent) == theme.dark) {
						t.Errorf("%s on the %s theme is shown as %s: not a %s shade", c.name, theme.name, shown, map[bool]string{false: "darker", true: "lighter"}[theme.dark])
					}
					if want := shadeForTest(t, c.accent, theme.surface, theme.dark); shown != want {
						t.Errorf("%s on the %s theme is %s, the nearest shade that reads is %s", c.name, theme.name, shown, want)
					}
					// The text on it reads too, in the theme's own rule
					on := "html:root[data-theme='" + theme.name + "'] {\n    --on-accent: " + textOnColor(shown) + ";"
					if r, _ := ContrastRatio(textOnColor(shown), shown); r < 4.5 || !strings.Contains(css, on) {
						t.Errorf("%s, default theme %s: no readable text on the %s theme's accent %s (%.2f:1) in:\n%s", c.name, mode, theme.name, shown, r, css)
					}
					// The stylesheet has the shade for the themes it paints
					if mode == theme.name || mode == "system" {
						if !strings.Contains(css, "--accent-blue: "+shown+";") {
							t.Errorf("%s, default theme %s: the stylesheet lacks %s", c.name, mode, shown)
						}
					}
				}
			}
		}

		// The custom theme shows the stored colours as they are
		setRows(t, s, [2]string{"theme_mode", "custom"}, [2]string{"colors", `{"bg_primary":"#ffffff","accent_blue":"#facc15"}`})
		if css := mustCSS(t, s); !strings.Contains(css, "--accent-blue: #facc15;") {
			t.Errorf("the custom theme does not show its accent as stored:\n%s", css)
		}
	})
}

// The settings page reports the contrast of stored colours only with the
// custom theme, which shows them. A light, dark or system console shows
// the built-in palettes and a readable shade of the accent, so "white text
// on the accent" is no pair of any page there. Backgrounds are reported in
// every theme.
func TestSettingsReadabilityFollowsTheTheme(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		settings := func(mode string) *Object {
			return mustParse(t, `{"theme_mode":"`+mode+`","colors":{"text_primary":"#777777","bg_primary":"#888888","bg_secondary":"#888888","text_secondary":"#808080","accent_blue":"#58a6ff"},"bg_type":"image","bg_overlay":"10"}`).(*Object)
		}
		ids := func(o *Object) string {
			issues, _ := property(o, "issues").([]any)
			var out []string
			for _, issue := range issues {
				id, _ := property(issue, "id").(string)
				out = append(out, id)
			}
			return strings.Join(out, " ")
		}
		custom, err := s.SettingsReadability(settings("custom"))
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(custom); got != "page-text card-text muted-text button-primary console-background" || property(custom, "ok") != false {
			t.Errorf("custom theme: %s", Stringify(custom))
		}
		for _, mode := range []string{"light", "dark", "system"} {
			got, err := s.SettingsReadability(settings(mode))
			if err != nil {
				t.Fatal(err)
			}
			if ids(got) != "console-background" || property(got, "ok") != true {
				t.Errorf("%s theme: %s", mode, Stringify(got))
			}
		}
		// nil stands for the settings in effect
		setRows(t, s, [2]string{"theme_mode", "light"}, [2]string{"colors", `{"accent_blue":"#58a6ff"}`})
		if got, _ := s.SettingsReadability(nil); Stringify(got) != `{"ok":true,"issues":[]}` {
			t.Errorf("the light theme with a light accent: %s", Stringify(got))
		}
		setRows(t, s, [2]string{"theme_mode", "custom"}, [2]string{"colors", `{"accent_blue":"#58a6ff"}`})
		if got, _ := s.SettingsReadability(nil); ids(got) != "button-primary" {
			t.Errorf("the custom theme with a light accent: %s", Stringify(got))
		}
	})
}
