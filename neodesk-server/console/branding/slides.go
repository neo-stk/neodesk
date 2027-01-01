package branding

import (
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

var builtinSlideKeys = []string{"free", "remote", "secure", "platforms"}

// DefaultLoginSlides returns the four built-in sign-in slides.
func DefaultLoginSlides() []any {
	out := make([]any, len(builtinSlideKeys))
	for i, key := range builtinSlideKeys {
		out[i] = object(
			"id", key,
			"slide_key", key,
			"order", float64(i),
			"image_url", "/img/login-slides/"+key+".jpg",
			"title", "",
			"body", "",
			"overlay", "45",
		)
	}
	return out
}

// normalizeLoginPromoMode returns the sign-in layout: classic, single or
// slides, and classic for anything else.
func normalizeLoginPromoMode(mode any) string {
	switch m := toLower(trim(toString(Or(mode, "")))); m {
	case "classic", "single", "slides":
		return m
	}
	return "classic"
}

// normalizeThemeMode returns system, dark, light or custom. The old value
// auto and everything unknown become dark.
func normalizeThemeMode(mode any) string {
	switch m := toString(Or(mode, "dark")); m {
	case "system", "dark", "light", "custom":
		return m
	}
	return "dark"
}

// colorSchemeFor is the CSS color-scheme value of a theme mode.
func colorSchemeFor(mode string) string {
	switch mode {
	case "system":
		return "light dark"
	case "light":
		return "light"
	}
	return "dark"
}

// keepRunes drops every character keep does not accept. Halves of a
// broken pair never pass, as in JavaScript.
func keepRunes(s string, keep func(r rune) bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x80 && keep(rune(c)) {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isSlideKeyRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-'
}

func isSlideIDRune(r rune) bool {
	return isSlideKeyRune(r) || r >= 'A' && r <= 'Z'
}

// sanitizeLoginSlides cleans a list of sign-in slides: at most
// MaxLoginSlides, each with a safe id, key, picture address, texts of
// limited length and an overlay from 0 to 90. Text is read as JSON first.
// Anything that is no list, an empty list, and a list without a usable
// slide give the built-in slides.
func sanitizeLoginSlides(raw any) []any {
	list := raw
	if text, ok := list.(string); ok {
		parsed, err := parseJSON(text)
		if err != nil {
			return DefaultLoginSlides()
		}
		list = parsed
	}
	items, ok := list.([]any)
	if !ok || len(items) == 0 {
		return DefaultLoginSlides()
	}
	out := []any{}
	for i := 0; i < len(items) && len(out) < MaxLoginSlides; i++ {
		item := items[i]
		if !Truthy(item) || !isObjectLike(item) {
			continue
		}
		imageURL, valid := validateBrandingURL(property(item, "image_url"))
		if !valid {
			continue
		}
		fallbackID := "slide-" + strconv.Itoa(i+1)
		slideKey := keepRunes(toLower(trim(toString(Or(property(item, "slide_key"), "")))), isSlideKeyRune)
		if len(slideKey) > 32 {
			slideKey = ""
		}
		idRaw := substring(trim(toString(Or(Or(property(item, "id"), slideKey), fallbackID))), 64)
		id := keepRunes(idRaw, isSlideIDRune)
		if id == "" {
			id = fallbackID
		}
		overlay := "null"
		if n, ok := clampNumber(property(item, "overlay"), 0, 90); ok {
			overlay = httpx.JSNumberString(n)
		}
		out = append(out, object(
			"id", id,
			"slide_key", slideKey,
			"order", float64(len(out)),
			"image_url", imageURL,
			"title", substring(toString(Or(property(item, "title"), "")), 120),
			"body", substring(toString(Or(property(item, "body"), "")), 400),
			"overlay", overlay,
		))
	}
	if len(out) == 0 {
		return DefaultLoginSlides()
	}
	return out
}

// usesDefaultLogo reports whether the console shows the NeoDesk logo:
// logo_type "default", or what older versions stored as the default (the
// icon "dns", the old logo image, or a type whose content is empty).
func usesDefaultLogo(branding any) bool {
	b := Or(branding, NewObject())
	logoType := toString(Or(property(b, "logo_type"), ""))
	if logoType == "default" {
		return true
	}
	if logoType == "text" && Truthy(property(b, "logo_text")) {
		return false
	}
	if logoType == "svg" && Truthy(property(b, "logo_svg")) {
		return false
	}
	if logoURL := property(b, "logo_url"); logoType == "image" && Truthy(logoURL) {
		return logoURL == LegacyDefaultLogoURL
	}
	icon := trim(toString(Or(property(b, "logo_icon"), "")))
	return icon == "" || icon == "dns"
}
