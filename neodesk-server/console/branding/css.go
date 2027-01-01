package branding

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

var reHashHex6 = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// semanticAliasLines are the custom properties that map the newer names
// (--color-*, --ux35-*) onto the palette. The color-scheme line goes
// between the two blocks.
var semanticAliasLines = [2][]string{
	{
		"    --color-primary: var(--accent-blue);",
		"    --color-primary-hover: var(--accent-blue-hover);",
		"    --color-primary-muted: var(--accent-blue-muted);",
		"    --accent-color: var(--accent-blue);",
		"    --color-success: var(--accent-green);",
		"    --color-success-hover: var(--accent-green-hover);",
		"    --color-success-muted: var(--accent-green-muted);",
		"    --color-danger: var(--accent-red);",
		"    --color-danger-hover: var(--accent-red-hover);",
		"    --color-danger-muted: var(--accent-red-muted);",
		"    --color-warning: var(--accent-yellow);",
		"    --color-warning-hover: var(--accent-yellow-hover);",
		"    --color-warning-muted: var(--accent-yellow-muted);",
		"    --color-info: var(--accent-purple);",
		"    --color-info-hover: var(--accent-purple-hover);",
		"    --color-info-muted: var(--accent-purple-muted);",
		"    --color-surface: var(--bg-secondary);",
		"    --color-surface-alt: var(--bg-primary);",
		"    --color-surface-hover: var(--bg-tertiary);",
		"    --color-surface-raised: var(--bg-elevated);",
		"    --color-text: var(--text-primary);",
		"    --color-text-muted: var(--text-secondary);",
		"    --color-border: var(--border-primary);",
		"    --focus-ring-color: var(--accent-blue-muted);",
	},
	{
		"    /* UX 3.5 chrome aliases — solid surfaces (no glass/blur in this shell) */",
		"    --ux35-bg: var(--bg-primary);",
		"    --ux35-sidebar-bg: var(--bg-secondary);",
		"    --ux35-card-bg: var(--bg-secondary);",
		"    --ux35-border: var(--border-primary);",
		"    --ux35-border-light: var(--border-secondary);",
		"    --ux35-text: var(--text-primary);",
		"    --ux35-muted: var(--text-secondary);",
		"    --ux35-hover: var(--bg-hover);",
		"    --ux35-primary: var(--accent-blue);",
		"    --ux35-focus-ring: var(--accent-blue);",
		"    --ux35-active-bg: var(--accent-blue-muted);",
		"    --ux35-glass-blur: 0px;",
		"    --ux35-glass-saturate: 1;",
		"    /* UX 3.5 topbar chrome — theme-invariant (always dark) */",
		"    --ux35-topbar-bg: #161b22;",
		"    --ux35-topbar-fg: #e6edf3;",
		"    --ux35-topbar-fg-muted: #8b949e;",
		"    --ux35-topbar-border: #30363d;",
	},
}

func semanticAliasCSS(themeMode string) string {
	lines := append([]string{}, semanticAliasLines[0]...)
	lines = append(lines, "    color-scheme: "+colorSchemeFor(themeMode)+";")
	lines = append(lines, semanticAliasLines[1]...)
	return ":root {\n" + strings.Join(lines, "\n") + "\n}\n"
}

// paletteDeclarations are the custom property lines of one palette. A
// muted colour given as hex becomes a translucent rgba.
func paletteDeclarations(colors *Object) []string {
	var out []string
	for _, key := range colorKeys {
		value := property(colors, key)
		if !Truthy(value) {
			continue
		}
		text := toString(value)
		if trim(text) == "" {
			continue
		}
		if strings.HasSuffix(key, "_muted") && strings.HasPrefix(text, "#") {
			if muted, ok := hexToMutedRGBA(value, 0.15); ok {
				text = muted
			}
		}
		out = append(out, "    --"+strings.ReplaceAll(key, "_", "-")+": "+text+";")
	}
	return out
}

const glassOffCSS = `:root {
    --surface-glass-blur: 0px;
    --surface-glass-saturate: 1;
    --surface-glass-bg-secondary: var(--bg-secondary);
    --surface-glass-bg-tertiary: var(--bg-tertiary);
    --surface-glass-bg-elevated: var(--bg-elevated);
    --surface-glass-border: var(--border-primary);
    --card-bg: var(--bg-secondary);
    --sidebar-glass-bg-rail: var(--sidebar-rail-bg);
    --sidebar-glass-bg-flyout: var(--sidebar-flyout-bg);
}
`

// glassCSS are the custom properties of the frosted panel surfaces.
func glassCSS(branding *Object, themeMode string, colors *Object) string {
	if v, _ := branding.Get("glass_enabled"); v == "false" {
		return glassOffCSS
	}
	blur, ok := clampNumber(property(branding, "glass_blur"), 0, 40)
	if !ok {
		blur = 16
	}
	percent, ok := clampNumber(property(branding, "glass_opacity"), 0, 100)
	if !ok {
		percent = 55
	}
	opacity := percent / 100
	color := trim(toString(Or(property(branding, "glass_color"), "")))
	if !reHashHex6.MatchString(color) {
		if fromColors := toString(Or(property(colors, "bg_secondary"), "")); reHashHex6.MatchString(fromColors) {
			color = fromColors
		} else if themeMode == "light" {
			color = "#ffffff"
		} else {
			color = "#161b22"
		}
	}
	c, ok := hexToRGB(color)
	if !ok {
		return ""
	}
	rgba := func(alpha float64) string {
		return "rgba(" + httpx.JSNumberString(float64(c.r)) + ", " + httpx.JSNumberString(float64(c.g)) + ", " + httpx.JSNumberString(float64(c.b)) + ", " + toFixed2(alpha) + ")"
	}
	return ":root {\n" +
		"    --surface-glass-blur: " + httpx.JSNumberString(blur) + "px;\n" +
		"    --surface-glass-saturate: 1.2;\n" +
		"    --surface-glass-bg-secondary: " + rgba(opacity) + ";\n" +
		"    --surface-glass-bg-tertiary: " + rgba(math.Min(1, opacity+0.08)) + ";\n" +
		"    --surface-glass-bg-elevated: " + rgba(math.Min(1, opacity+0.15)) + ";\n" +
		"    --surface-glass-border: " + rgba(math.Min(1, opacity+0.35)) + ";\n" +
		"    --card-bg: var(--surface-glass-bg-secondary);\n" +
		"    --sidebar-glass-bg-rail: " + rgba(math.Max(0.32, math.Min(0.78, opacity-0.07))) + ";\n" +
		"    --sidebar-glass-bg-flyout: " + rgba(math.Max(0.42, math.Min(0.84, opacity+0.03))) + ";\n" +
		"}\n"
}

func sizeRule(size any) string {
	switch size {
	case "contain":
		return "background-size: contain; background-repeat: no-repeat; background-position: center;"
	case "repeat":
		return "background-repeat: repeat;"
	case "auto", "center":
		return "background-size: auto; background-repeat: no-repeat; background-position: center;"
	}
	return "background-size: cover; background-repeat: no-repeat; background-position: center;"
}

// overlayAlpha is the opacity of a dark overlay with two decimals. ok is
// false when the setting holds no number above zero.
func overlayAlpha(v any) (string, bool) {
	n, ok := clampNumber(v, 0, 95)
	if !ok || n == 0 {
		return "", false
	}
	return toFixed2(n / 100), true
}

// backgroundCSS paints the wallpapers: behind the console, on the sign-in
// page (or its promo pane) and behind the remote desktop page. The sign-in
// and remote backgrounds can take over the console's.
func backgroundCSS(branding *Object) string {
	get := func(key string) any { return property(branding, key) }
	var out strings.Builder

	consoleBg := buildBackgroundValue(get("bg_type"), get("bg_color"), get("bg_gradient"), get("bg_image_url"))
	if consoleBg != "" {
		size := ""
		if get("bg_type") == "image" {
			size = sizeRule(get("bg_size"))
		}
		out.WriteString("body.app-page::before {\n" +
			"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: 0;\n    pointer-events: none;\n" +
			"    background: " + consoleBg + ";\n    " + size + "\n")
		if blur, ok := clampNumber(get("bg_blur"), 0, 40); ok && blur != 0 {
			out.WriteString("    filter: blur(" + httpx.JSNumberString(blur) + "px);\n    transform: scale(1.05);\n")
		}
		out.WriteString("}\n")
		if alpha, ok := overlayAlpha(get("bg_overlay")); ok {
			out.WriteString("body.app-page::after {\n" +
				"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: 0;\n" +
				"    background: rgba(0, 0, 0, " + alpha + ");\n    pointer-events: none;\n}\n")
		}
		out.WriteString("body.app-page { background-color: transparent; position: relative; isolation: isolate; }\n")
		out.WriteString("body.app-page .app-layout,\nbody.app-page .ux35-shell,\nbody.app-page #desktop-shell,\nbody.app-page #modal-container,\nbody.app-page #toast-container { position: relative; z-index: 1; }\n")
		out.WriteString("body.app-page .main-wrapper,\nbody.app-page .app-layout,\nbody.app-page .ux35-shell { background: transparent; }\n")
		out.WriteString("body.app-page .main-content,\nbody.app-page .ux35-content { background: transparent; }\n")
	}

	loginType := get("login_bg_type")
	ownLogin := Truthy(loginType) && loginType != "none"
	switch normalizeLoginPromoMode(get("login_promo_mode")) {
	case "classic":
		loginBg := ""
		var overlay any
		if loginType == "inherit" {
			loginBg, overlay = consoleBg, get("bg_overlay")
		} else if ownLogin {
			loginBg = buildBackgroundValue(loginType, get("login_bg_color"), get("login_bg_gradient"), get("login_bg_image_url"))
			overlay = get("login_bg_overlay")
		}
		alpha, hasOverlay := "", false
		if loginType == "inherit" || ownLogin {
			alpha, hasOverlay = overlayAlpha(overlay)
		}
		if loginBg != "" {
			out.WriteString("body.login-page::before {\n" +
				"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: -2;\n" +
				"    background: " + loginBg + ";\n    background-size: cover;\n    background-position: center;\n    background-repeat: no-repeat;\n}\n")
			if hasOverlay {
				out.WriteString("body.login-page::after {\n" +
					"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: -1;\n" +
					"    background: rgba(0, 0, 0, " + alpha + ");\n    pointer-events: none;\n}\n")
			}
			out.WriteString("body.login-page { background-color: transparent; }\n")
		}
	case "single":
		promoBg := ""
		if loginType == "inherit" {
			promoBg = consoleBg
		} else if ownLogin {
			promoBg = buildBackgroundValue(loginType, get("login_bg_color"), get("login_bg_gradient"), get("login_bg_image_url"))
		}
		if promoBg != "" {
			out.WriteString("body.login-page.login-layout-single .login-promo {\n    background: " + promoBg + ";\n    background-size: cover;\n    background-position: center;\n}\n")
		}
		overlay := get("login_bg_overlay")
		if loginType == "inherit" {
			overlay = get("bg_overlay")
		}
		if alpha, ok := overlayAlpha(overlay); ok {
			out.WriteString("body.login-page.login-layout-single .login-promo::after {\n" +
				"    content: '';\n    position: absolute;\n    inset: 0;\n    background: rgba(0, 0, 0, " + alpha + ");\n    pointer-events: none;\n}\n")
		}
	}

	rdType := Or(get("rdclient_bg_type"), "inherit")
	rdBg := ""
	rdAlpha, rdOverlay := "", false
	if rdType == "inherit" {
		rdBg = consoleBg
		rdType = get("bg_type")
		rdAlpha, rdOverlay = overlayAlpha(get("bg_overlay"))
	} else if rdType != "none" {
		rdBg = buildBackgroundValue(rdType, get("rdclient_bg_color"), get("rdclient_bg_gradient"), get("rdclient_bg_image_url"))
		rdAlpha, rdOverlay = overlayAlpha(get("rdclient_bg_overlay"))
	}
	if rdBg != "" {
		size := ""
		if rdType == "image" {
			size = sizeRule(Or(get("rdclient_bg_size"), get("bg_size")))
		}
		out.WriteString("body.rd-desk-body::before {\n" +
			"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: 0;\n    pointer-events: none;\n" +
			"    background: " + rdBg + ";\n    " + size + "\n}\n")
		if rdOverlay {
			out.WriteString("body.rd-desk-body::after {\n" +
				"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: 0;\n" +
				"    background: rgba(0, 0, 0, " + rdAlpha + ");\n    pointer-events: none;\n}\n")
		}
		out.WriteString("body.rd-desk-body { background-color: transparent; position: relative; isolation: isolate; }\n")
		out.WriteString("body.rd-desk-body .rd-desk-app { position: relative; z-index: 1; }\n")
	}
	return out.String()
}

// consoleRulesMark starts the rules for the console's own pages
// (consoleCSS) in the stylesheet.
const consoleRulesMark = "/* --- console pages --- */\n"

// wallpaperRules paints a background behind the page that scope finds:
// a fixed layer under the page, with blur and a dark overlay, in a stacking
// context of the body, so it sits above the body's own background and
// below everything on the page. surface is the page's own element, which
// loses its solid background so the layer shows through.
func wallpaperRules(scope, surface, background, size string, blur float64, overlay string, hasOverlay bool) string {
	var out strings.Builder
	out.WriteString(scope + " { isolation: isolate; }\n")
	out.WriteString(scope + "::before {\n" +
		"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: -1;\n    pointer-events: none;\n" +
		"    background: " + background + ";\n")
	if size != "" {
		out.WriteString("    " + size + "\n")
	}
	if blur != 0 {
		out.WriteString("    filter: blur(" + httpx.JSNumberString(blur) + "px);\n    transform: scale(1.05);\n")
	}
	out.WriteString("}\n")
	if hasOverlay {
		out.WriteString(scope + "::after {\n" +
			"    content: '';\n    position: fixed;\n    inset: 0;\n    z-index: -1;\n    pointer-events: none;\n" +
			"    background: rgba(0, 0, 0, " + overlay + ");\n}\n")
	}
	out.WriteString(surface + " { background: transparent; }\n")
	return out.String()
}

// customAccents are the accent colours of a custom theme whose hover and
// tint shades are made from them.
var customAccents = [][3]string{
	{"accent_blue", "--accent-blue-hover", "--accent-blue-muted"},
	{"accent_green", "--accent-green-hover", "--accent-green-muted"},
	{"accent_red", "--accent-red-hover", "--accent-red-muted"},
	{"accent_yellow", "--accent-yellow-hover", "--accent-yellow-muted"},
	{"accent_purple", "--accent-purple-hover", "--accent-purple-muted"},
}

// mixHex moves a #rrggbb colour toward black (toward 0) or white (255) by
// share, each channel rounded.
func mixHex(hex string, toward int, share float64) (string, bool) {
	c, ok := hexToRGB(hex)
	if !ok {
		return "", false
	}
	mix := func(v int) int { return int(float64(v) + float64(toward-v)*share + 0.5) }
	return fmt.Sprintf("#%02x%02x%02x", mix(c.r), mix(c.g), mix(c.b)), true
}

// customShadesCSS gives the accents of a custom theme their own hover and
// tint shades. The stylesheet lays the custom colours over the built-in
// dark palette, and the form sets only the accents, so their hover and
// tint came from the dark palette (light blue on a purple accent). A shade
// is darker on a light page and lighter on a dark one, as in the built-in
// palettes; a shade that is stored (a theme file's) stays.
func customShadesCSS(colors any) string {
	stored := func(key string) string {
		if !Truthy(colors) {
			return ""
		}
		return trim(toString(Or(property(colors, key), "")))
	}
	toward, share := 255, 0.2
	if bg := stored("bg_primary"); reHashHex6.MatchString(bg) {
		if c, ok := hexToRGB(bg); ok && luminance(c) > 0.5 {
			toward, share = 0, 0.15
		}
	}
	var lines []string
	for _, accent := range customAccents {
		color := stored(accent[0])
		if !reHashHex6.MatchString(color) {
			continue
		}
		if stored(accent[0]+"_hover") == "" {
			if hover, ok := mixHex(color, toward, share); ok {
				lines = append(lines, "    "+accent[1]+": "+hover+";")
			}
		}
		if stored(accent[0]+"_muted") == "" {
			if muted, ok := hexToMutedRGBA(color, 0.15); ok {
				lines = append(lines, "    "+accent[2]+": "+muted+";")
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return ":root {\n" + strings.Join(lines, "\n") + "\n}\n"
}

// brandAccent is the accent colour of the stored colours
// (colors.accent_blue) as #rrggbb, "" when there is none.
func brandAccent(colors any) string {
	if !Truthy(colors) {
		return ""
	}
	accent := trim(toString(Or(property(colors, "accent_blue"), "")))
	if reHashHex3.MatchString(accent) {
		accent = "#" + string([]byte{accent[1], accent[1], accent[2], accent[2], accent[3], accent[3]})
	}
	if !reHashHex6.MatchString(accent) {
		return ""
	}
	return strings.ToLower(accent)
}

var reHashHex3 = regexp.MustCompile(`^#[0-9a-fA-F]{3}$`)

// accentSurfaces are the surfaces of the built-in light and dark themes a
// brand accent has to read on as text: their second surface (bg_secondary:
// the sidebar, table heads and cards), which is the harder of the two
// page surfaces for an accent in both palettes.
type accentSurfaces struct{ light, dark string }

// The surfaces of the console's own stylesheet (tokens.css), for a server
// without a palette file.
var builtinSurfaces = accentSurfaces{light: "#f3f4f4", dark: "#1b1e1e"}

func (s *Service) accentSurfaces() accentSurfaces {
	out := builtinSurfaces
	if c := s.palette("light").Text("bg_secondary"); reHashHex6.MatchString(c) {
		out.light = c
	}
	if c := s.palette("dark").Text("bg_secondary"); reHashHex6.MatchString(c) {
		out.dark = c
	}
	return out
}

func (a accentSurfaces) of(dark bool) string {
	if dark {
		return a.dark
	}
	return a.light
}

// accentTextContrast is the contrast a brand accent needs on a theme's
// surface: links, the current page in the sidebar and outlined buttons
// show it as text (WCAG AA).
const accentTextContrast = 4.5

// readableAccent is a brand accent as a light or a dark theme shows it:
// the colour itself when it reads as text on the theme's surface, else the
// nearest shade that does, mixed toward black on a light page and toward
// white on a dark one in steps of a twentieth. A brand picks one accent,
// and one colour seldom reads on white and on near black alike: a navy is
// lost on the dark theme, a light blue or a yellow on the light one. The
// hue stays the brand's. The custom theme shows the stored colours as they
// are; its readability is the hoster's (assessReadability).
func readableAccent(accent, surface string, dark bool) string {
	toward := 0
	if dark {
		toward = 255
	}
	for step := 0; step < 20; step++ {
		shade, ok := mixHex(accent, toward, float64(step)/20)
		if !ok {
			return accent
		}
		if ratio, ok := ContrastRatio(shade, surface); !ok || ratio >= accentTextContrast {
			return shade
		}
	}
	if dark {
		return "#ffffff"
	}
	return "#000000"
}

// accentShades are the custom properties of a brand accent on a light or a
// dark page with the given surface: the colour as that page shows it
// (readableAccent), its hover shade (darker on a light page, lighter on a
// dark one, as in the built-in palettes) and its tint.
func accentShades(accent string, dark bool, surface string) [][2]string {
	accent = readableAccent(accent, surface, dark)
	toward, share := 0, 0.15
	if dark {
		toward, share = 255, 0.2
	}
	out := [][2]string{{"accent_blue", accent}}
	if hover, ok := mixHex(accent, toward, share); ok {
		out = append(out, [2]string{"accent_blue_hover", hover})
	}
	if muted, ok := hexToMutedRGBA(accent, 0.15); ok {
		out = append(out, [2]string{"accent_blue_muted", muted})
	}
	return out
}

// brandAccentCSS lays the accent colour of the branding over the built-in
// palettes of the light, dark and system themes. The Branding tab sets
// one accent colour (colors.accent_blue) for the whole brand, but the
// stored colours used to apply only with the custom theme, so a brand's
// accent never reached the buttons of a console on light, dark or system.
// The custom theme has its own rules (customShadesCSS).
//
// Each theme shows the accent in a shade that reads as text on its
// surfaces (readableAccent), so a colour picked for one theme does not
// leave the links of the other unreadable.
//
// The text on the accent (--on-accent) is black or white, whichever reads
// better on the shade of the theme shown: the dark theme's own is dark,
// for NeoDesk's light blue, and a darker brand colour needs white. Both
// themes get their rule whatever the default theme is, because a viewer
// can pick the other one for themselves (the boot palettes).
// html:root[data-theme='...'] outweighs the console's
// :root[data-theme='dark'], which comes after this sheet, and gives way to
// the more contrast settings, which name more.
func brandAccentCSS(themeMode string, colors any, surfaces accentSurfaces) string {
	accent := brandAccent(colors)
	if accent == "" {
		return ""
	}
	vars := map[string]string{"accent_blue": "--accent-blue", "accent_blue_hover": "--accent-blue-hover", "accent_blue_muted": "--accent-blue-muted"}
	block := func(dark bool) string {
		var lines []string
		for _, shade := range accentShades(accent, dark, surfaces.of(dark)) {
			lines = append(lines, "    "+vars[shade[0]]+": "+shade[1]+";")
		}
		return ":root {\n" + strings.Join(lines, "\n") + "\n}\n"
	}
	onAccent := ""
	for _, theme := range []struct {
		name string
		dark bool
	}{{"light", false}, {"dark", true}} {
		onAccent += "html:root[data-theme='" + theme.name + "'] {\n    --on-accent: " +
			textOnColor(readableAccent(accent, surfaces.of(theme.dark), theme.dark)) + ";\n}\n"
	}
	switch themeMode {
	case "dark":
		return block(true) + onAccent
	case "system":
		return block(false) + "@media (prefers-color-scheme: dark) {\n" + block(true) + "}\n" + onAccent
	}
	return block(false) + onAccent
}

// textOnColor is black or white, whichever has the higher contrast on the
// #rrggbb colour (WCAG).
func textOnColor(hex string) string {
	c, ok := hexToRGB(hex)
	if !ok {
		return "#ffffff"
	}
	l := luminance(c)
	if (l+0.05)/0.05 >= 1.05/(l+0.05) {
		return "#000000"
	}
	return "#ffffff"
}

// consoleCSS are the rules for the pages of this console. The rules Node
// wrote (backgroundCSS, generateFontCSS) aim at the markup of the old
// console: body.app-page, body.rd-desk-body and --font-family, which no
// page has now. These rules paint the console background behind the
// console's pages (the shell, .shell), the Viewer's background
// behind its device list (/remote, .desk) and set the text font as the
// console's --font. They are "" when none of the three is set.
func consoleCSS(branding *Object, surfaces accentSurfaces) string {
	get := func(key string) any { return property(branding, key) }
	var out strings.Builder

	imageSize := func(kind, size any) string {
		if kind == "image" {
			return sizeRule(size)
		}
		return ""
	}
	consoleBg := buildBackgroundValue(get("bg_type"), get("bg_color"), get("bg_gradient"), get("bg_image_url"))
	if consoleBg != "" {
		blur, ok := clampNumber(get("bg_blur"), 0, 40)
		if !ok {
			blur = 0
		}
		alpha, hasOverlay := overlayAlpha(get("bg_overlay"))
		out.WriteString(wallpaperRules("body:has(> #bd-root .shell)", "#bd-root .shell", consoleBg, imageSize(get("bg_type"), get("bg_size")), blur, alpha, hasOverlay))
	}

	rdType := Or(get("rdclient_bg_type"), "inherit")
	rdBg, rdSize := "", ""
	rdAlpha, rdOverlay := "", false
	if rdType == "inherit" {
		rdBg, rdSize = consoleBg, imageSize(get("bg_type"), get("bg_size"))
		rdAlpha, rdOverlay = overlayAlpha(get("bg_overlay"))
	} else if rdType != "none" {
		rdBg = buildBackgroundValue(rdType, get("rdclient_bg_color"), get("rdclient_bg_gradient"), get("rdclient_bg_image_url"))
		rdSize = imageSize(rdType, Or(get("rdclient_bg_size"), get("bg_size")))
		rdAlpha, rdOverlay = overlayAlpha(get("rdclient_bg_overlay"))
	}
	if rdBg != "" {
		out.WriteString(wallpaperRules("body:has(> #bd-root .desk)", "#bd-root .desk", rdBg, rdSize, 0, rdAlpha, rdOverlay))
	}

	if themeMode := normalizeThemeMode(get("theme_mode")); themeMode == "custom" {
		out.WriteString(customShadesCSS(get("colors")))
	} else {
		out.WriteString(brandAccentCSS(themeMode, get("colors"), surfaces))
	}

	if font, ok := get("font_body").(string); ok && trim(font) != "" {
		// html:root outweighs the :root of the console's own stylesheet,
		// which comes after this one
		out.WriteString("html:root {\n    --font: '" + escapeCSSString(trim(font)) +
			"', 'IBM Plex Sans', system-ui, -apple-system, 'Segoe UI', Roboto, 'Noto Sans', sans-serif;\n}\n")
	}

	if out.Len() == 0 {
		return ""
	}
	return consoleRulesMark + out.String()
}

// GenerateThemeCSS returns the stylesheet /css/branding.css serves for
// the current settings: the font rules, the palette as custom properties
// (with the dark palette under prefers-color-scheme when the theme follows
// the system), color-scheme, the alias and glass properties, the
// wallpapers, the rules for this console's pages (consoleCSS), and the
// administrator's own CSS at the end.
//
// It fails when a chosen font has a name without any ASCII letter or
// digit; the route then answers with a comment instead of a stylesheet.
func (s *Service) GenerateThemeCSS() (css string, err error) {
	return s.generateThemeCSS(true)
}

// GenerateThemeCSSWithoutCustom is GenerateThemeCSS without the
// administrator's own CSS: the stylesheet of the pages of quick support and
// invite links, which custom CSS must not restyle.
func (s *Service) GenerateThemeCSSWithoutCustom() (css string, err error) {
	return s.generateThemeCSS(false)
}

func (s *Service) generateThemeCSS(withCustom bool) (css string, err error) {
	defer catch(&err)
	branding := s.GetBranding()
	themeMode := normalizeThemeMode(property(branding, "theme_mode"))
	colors := s.resolveThemeColors(branding)
	overrides := paletteDeclarations(colors)

	var out strings.Builder
	if fontCSS := s.generateFontCSS(property(branding, "font_heading"), property(branding, "font_body")); fontCSS != "" {
		out.WriteString(fontCSS + "\n")
	}
	if len(overrides) > 0 {
		out.WriteString(":root {\n" + strings.Join(overrides, "\n") + "\n}\n")
	}
	if themeMode == "system" {
		dark := paletteDeclarations(s.palette("dark"))
		out.WriteString("@media (prefers-color-scheme: dark) {\n:root {\n" + strings.Join(dark, "\n") + "\n}\n}\n")
	}
	out.WriteString("html { color-scheme: " + colorSchemeFor(themeMode) + "; }\n")
	out.WriteString(semanticAliasCSS(themeMode))
	out.WriteString(glassCSS(branding, themeMode, colors))
	out.WriteString(backgroundCSS(branding))
	out.WriteString(consoleCSS(branding, s.accentSurfaces()))
	if custom := sanitizeCustomCSS(property(branding, "custom_css")); withCustom && trim(custom) != "" {
		out.WriteString("\n/* --- custom branding CSS --- */\n" + custom + "\n")
	}
	return out.String(), nil
}
