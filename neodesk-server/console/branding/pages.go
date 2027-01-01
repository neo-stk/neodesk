package branding

import (
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// What the sign-in page and the console's bootstrap send of the branding.
// Both read the cache only.

// orEmpty is the value of a setting, and "" when it is empty or missing.
func orEmpty(b *Object, key string) any {
	return Or(property(b, key), "")
}

// showPoweredBy reports whether the settings in effect show the line
// "Powered by NeoDesk" in the console and on the sign-in page (see
// inEffect).
func showPoweredBy(b *Object) bool {
	return b.Text("show_powered_by") != "false"
}

// AppName returns the name of the console: the app_name setting, and
// fallback when that is empty.
func (s *Service) AppName(fallback string) string {
	if name := s.GetBranding().Text("app_name"); name != "" {
		return name
	}
	return fallback
}

// SignInBranding returns the "branding" object of GET
// /api/auth/login-page: the logo and the logo for dark backgrounds, the
// sign-in texts, the layout (login_promo_mode: classic, single or slides),
// the slides when the layout is slides (an empty list otherwise, each
// slide with its overlay as a number), the footer text and show_powered_by
// as a boolean.
func (s *Service) SignInBranding() *Object {
	b := s.GetBranding()
	// the cache holds one of classic, single and slides
	mode := b.Text("login_promo_mode")
	slides := []any{}
	if list, ok := property(b, "login_slides").([]any); ok && mode == "slides" {
		for _, slide := range list {
			text := func(key string) string {
				value, _ := Field(slide, key).(string)
				return value
			}
			// the overlay is stored as the text of a number, or "null"
			overlay, err := strconv.ParseFloat(text("overlay"), 64)
			if err != nil {
				overlay = 0
			}
			slides = append(slides, object(
				"id", text("id"),
				"slide_key", text("slide_key"),
				"image_url", text("image_url"),
				"title", text("title"),
				"body", text("body"),
				"overlay", overlay,
			))
		}
	}
	return object(
		"logo_type", Or(property(b, "logo_type"), "default"),
		// the icon of the icon logo, which the sign-in page draws too (BUGS L370)
		"logo_icon", orEmpty(b, "logo_icon"),
		"logo_svg", orEmpty(b, "logo_svg"),
		"logo_url", orEmpty(b, "logo_url"),
		// the logo for dark backgrounds, shown instead while the page is dark
		"logo_dark_url", orEmpty(b, "logo_dark_url"),
		"logo_text", orEmpty(b, "logo_text"),
		"logo_text_accent", orEmpty(b, "logo_text_accent"),
		"login_title", orEmpty(b, "login_title"),
		"login_subtitle", orEmpty(b, "login_subtitle"),
		"login_promo_mode", mode,
		"login_slides", slides,
		"footer_text", orEmpty(b, "footer_text"),
		"show_powered_by", showPoweredBy(b),
	)
}

// ThemeMode returns the theme_mode setting, and "system" when it is empty:
// what /console-boot.js and the bootstrap send as theme_mode.
func (s *Service) ThemeMode() string {
	if mode := s.GetBranding().Text("theme_mode"); mode != "" {
		return mode
	}
	return "system"
}

// BootPalettes returns the built-in palettes as /console-boot.js sends
// them: {light, dark}. The browser sets one of them on the page when
// someone picks light or dark for themselves, so the accent colour of the
// branding in effect is laid over both, each in the shade that reads on
// that theme (brandAccentCSS).
func (s *Service) BootPalettes() *Object {
	light, dark := s.palette("light"), s.palette("dark")
	if accent := brandAccent(property(s.GetBranding(), "colors")); accent != "" {
		surfaces := s.accentSurfaces()
		for _, shade := range accentShades(accent, false, surfaces.light) {
			light.Set(shade[0], shade[1])
		}
		for _, shade := range accentShades(accent, true, surfaces.dark) {
			dark.Set(shade[0], shade[1])
		}
	}
	return object("light", light, "dark", dark)
}

// BootstrapBranding returns the "branding" object of GET
// /api/console/bootstrap. fallbackAppName is the configured name of the
// console, used when the app_name setting is empty. mode is the branding
// mode and can_hide_powered_by the gate's answer, for the settings page: the
// two switches that hide the badge are shown only on a server that may
// hide it.
func (s *Service) BootstrapBranding(fallbackAppName string) *Object {
	b := s.GetBranding()
	return object(
		"app_name", s.AppName(fallbackAppName),
		"app_description", orEmpty(b, "app_description"),
		"theme_mode", s.ThemeMode(),
		"logo_type", Or(property(b, "logo_type"), nil),
		"logo_icon", orEmpty(b, "logo_icon"),
		"logo_svg", orEmpty(b, "logo_svg"),
		"logo_url", orEmpty(b, "logo_url"),
		"logo_dark_url", orEmpty(b, "logo_dark_url"),
		"logo_text", orEmpty(b, "logo_text"),
		"logo_text_accent", orEmpty(b, "logo_text_accent"),
		"footer_text", orEmpty(b, "footer_text"),
		"show_powered_by", showPoweredBy(b),
		"mode", s.Mode(),
		"can_hide_powered_by", gate.HidePoweredBy(),
		"revision", s.Revision(),
	)
}
