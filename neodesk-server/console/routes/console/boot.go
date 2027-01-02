package console

import (
	"net/http"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// publicPaths are the pages that work without a session; the boot script
// starts no bootstrap request on them. They are the pages of the web app's
// (public) group, and "/remote", which covers the remote client: its
// viewer opens for guest links too and gets its data elsewhere, and its
// dashboard asks for the bootstrap itself.
var publicPaths = []any{"/login", "/portal", "/d", "/remote", "/join", "/s", "/invite", "/set-password", "/confirm-email", "/error"}

// publicBoot is what the boot script and the bootstrap share and anyone
// may know: the request language and its direction, the theme mode and
// palettes, the branding revision, whether the "Powered by NeoDesk" badge
// is shown and the address of the strings. The
// caller has refreshed the branding.
func (h *handlers) publicBoot(r *http.Request) *branding.Object {
	lang := kit.Lang(r)
	if lang == "" {
		lang = h.d.Config.DefaultLanguage
	}
	if lang == "" {
		lang = "en"
	}
	dir := "ltr"
	if meta := h.d.I18n.Bundle.Meta(lang); meta != nil {
		if rtl, _ := meta.Get("rtl"); rtl == true {
			dir = "rtl"
		}
	}
	s := h.d.Branding
	boot := branding.NewObject()
	boot.Set("lang", lang)
	boot.Set("dir", dir)
	boot.Set("theme_mode", s.ThemeMode())
	boot.Set("palettes", s.BootPalettes())
	boot.Set("branding_revision", s.Revision())
	// Whether the page carries the "Powered by NeoDesk" badge: the
	// server's answer, which the page only draws
	boot.Set("powered_by", s.PoweredBy())
	boot.Set("strings_url", h.d.I18n.StringsURL(lang))
	return boot
}

// bootScript answers GET /console-boot.js: the script the page runs in its
// head before the first paint. It sets the language, the direction and the
// theme on <html>, applies the accessibility settings and the sidebar
// width the browser keeps, and starts the strings and bootstrap requests.
// What it carries is what the sign-in page shows anyway.
func (h *handlers) bootScript(w http.ResponseWriter, r *http.Request) {
	boot := h.publicBoot(r)
	boot.Set("public_paths", publicPaths)
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteBody(w, r, http.StatusOK, "", bootScriptBody(boot))
}

// bootScriptBody is the script with boot as its argument. JSON is valid
// script; "<" is escaped so that no value can close the script tag.
func bootScriptBody(boot *branding.Object) []byte {
	data := strings.ReplaceAll(branding.Stringify(boot), "<", `\u003c`)
	return []byte(bootScriptHead + data + ");\n")
}

// bootScriptHead is the script up to its argument. It runs synchronously
// in <head>, must stay small and free of dependencies, and must not throw
// when storage is blocked.
const bootScriptHead = `(function (boot) {
    var root = document.documentElement;
    var VARS = {
        bg_primary: '--bg-primary', bg_secondary: '--bg-secondary', bg_tertiary: '--bg-tertiary',
        bg_elevated: '--bg-elevated', text_primary: '--text-primary', text_secondary: '--text-secondary',
        accent_blue: '--accent-blue', accent_blue_hover: '--accent-blue-hover', accent_blue_muted: '--accent-blue-muted',
        accent_green: '--accent-green', accent_green_hover: '--accent-green-hover', accent_green_muted: '--accent-green-muted',
        accent_red: '--accent-red', accent_red_hover: '--accent-red-hover', accent_red_muted: '--accent-red-muted',
        accent_yellow: '--accent-yellow', accent_yellow_hover: '--accent-yellow-hover', accent_yellow_muted: '--accent-yellow-muted',
        accent_purple: '--accent-purple', accent_purple_hover: '--accent-purple-hover', accent_purple_muted: '--accent-purple-muted',
        border_primary: '--border-primary', border_secondary: '--border-secondary'
    };
    function get(k) { try { return localStorage.getItem(k); } catch (e) { return null; } }
    root.lang = boot.lang;
    root.dir = boot.dir;
    root.setAttribute('data-theme-mode', boot.theme_mode);
` + bootScriptTheme + bootScriptA11y + `    window.__ND_BOOT__ = boot;
    // Start both requests now, before the app's modules load
    var opts = { credentials: 'same-origin', headers: { Accept: 'application/json' } };
    window.__ND_BOOT__.strings = fetch(boot.strings_url, opts);
    // Public pages (login, portal, downloads) have no session to ask for
    var path = location.pathname || '/';
    var isPublic = false;
    for (var i = 0; i < boot.public_paths.length; i++) { if (path === boot.public_paths[i] || path.indexOf(boot.public_paths[i] + '/') === 0) isPublic = true; }
    if (!isPublic) window.__ND_BOOT__.session = fetch('/api/console/bootstrap', opts);
})(`

// bootScriptTheme sets the theme: the console's default, or this
// browser's own choice (light, dark or the system's) with the palette of
// the theme it shows, with the same key and rules as
// web-ui/src/lib/shell/theme-choice.ts.
const bootScriptTheme = `    var choice = get('nd-theme-choice');
    var mode = boot.theme_mode;
    if (choice === 'light' || choice === 'dark' || choice === 'system') {
        root.setAttribute('data-theme-default', boot.theme_mode);
        root.setAttribute('data-theme-mode', choice);
        mode = choice;
    }
    var theme = mode === 'dark' ? 'dark' : 'light';
    if (mode === 'system' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches) theme = 'dark';
    // The browser's own choice takes the palette of the theme it shows (web-ui/src/lib/shell/theme-choice.ts)
    var p = mode === boot.theme_mode ? null : boot.palettes[theme];
    if (p && root.hasAttribute('data-theme-default')) { for (var k in VARS) { if (p[k]) root.style.setProperty(VARS[k], p[k]); } }
    root.setAttribute('data-theme', theme);
    root.style.colorScheme = theme;
`

// bootScriptA11y applies the accessibility settings the browser keeps,
// with the same key, defaults and rules as the shared UI kit's
// shell/a11y.svelte.ts (web-ui/kit, applyToRoot; the key is the kit's
// "accessibility" after NeoDesk's prefix, web-ui/src/lib/kit-host.ts).
const bootScriptA11y = `    // Accessibility settings (web-ui/kit/src/lib/shell/a11y.svelte.ts)
    var a = null;
    try { a = JSON.parse(get('neodesk_accessibility') || 'null'); } catch (e) { a = null; }
    if (!a || typeof a !== 'object') a = {};
    function applies(choice, query) {
        if (choice === 'on' || choice === 'off') return choice === 'on';
        try { return !!(window.matchMedia && window.matchMedia(query).matches); } catch (e) { return false; }
    }
    root.dataset.a11yReduceMotion = String(applies(a.reduceMotion, '(prefers-reduced-motion: reduce)'));
    root.dataset.a11yMoreContrast = String(applies(a.moreContrast, '(prefers-contrast: more)'));
    root.dataset.a11yUnderlineLinks = String(a.underlineLinks === true);
    root.dataset.a11yReadableFont = String(a.readableFont === true);
`
