package branding

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// FlattenAppearanceInput turns settings in either shape into the flat one
// that is stored. The nested shape groups the settings in sections
// (identity, palette, login ...), optionally under "appearance"; flat keys
// beside the sections win. The result always carries
// appearance_schema_version "2", unless the input is no object at all.
func FlattenAppearanceInput(input any) (out *Object, err error) {
	defer catch(&err)
	return flattenAppearanceInput(input), nil
}

func flattenAppearanceInput(input any) *Object {
	flat := NewObject()
	if !Truthy(input) || !isObjectLike(input) {
		return flat
	}
	source := input
	if nested := property(input, "appearance"); Truthy(nested) && isObjectLike(nested) {
		source = nested
	}
	for _, section := range appearanceSections {
		data := property(source, section.name)
		if !Truthy(data) || !isObjectLike(data) {
			continue
		}
		for _, key := range section.keys {
			if hasOwn(data, key) {
				flat.Set(key, property(data, key))
			}
		}
	}
	for _, pair := range defaultSettings {
		if key := pair[0]; hasOwn(input, key) {
			flat.Set(key, property(input, key))
		}
	}
	if palette := property(source, "palette"); Truthy(palette) && isObjectLike(palette) {
		if colors := property(palette, "colors"); Truthy(colors) && isObjectLike(colors) {
			flat.Set("colors", colors)
		}
		if semantic := property(palette, "semantic"); Truthy(semantic) && isObjectLike(semantic) {
			merged := NewObject()
			if colors, ok := flat.Get("colors"); ok && Truthy(colors) {
				spread(merged, colors)
			}
			named := NewObject()
			entries(semantic, func(key string, value any) {
				if legacy := semanticAlias(key); legacy != "" {
					named.Set(legacy, value)
				}
			})
			flat.Set("colors", spread(merged, named))
		}
	}
	flat.Set("appearance_schema_version", "2")
	for _, key := range []string{"bg_size", "rdclient_bg_size"} {
		if size, ok := flat.Get(key); ok && Truthy(size) {
			flat.Set(key, normalizeBackgroundSize(size))
		}
	}
	return flat
}

// semanticAlias returns the palette colour a semantic name stands for,
// and "" for an unknown name.
func semanticAlias(name string) string {
	for _, pair := range semanticColorAliases {
		if pair[0] == name {
			return pair[1]
		}
	}
	return objectPrototype[name]
}

func (s *Service) palette(mode string) *Object {
	p, _ := s.palettes.Get(mode)
	out := NewObject()
	spread(out, p)
	return out
}

// resolveThemeColors returns the colours the stylesheet uses for the
// settings: the built-in light palette for light and system, the built-in
// dark one for dark, and for custom the dark palette with the stored
// colours on top.
func (s *Service) resolveThemeColors(branding any) *Object {
	var mode, stored any = Undefined, Undefined
	if Truthy(branding) {
		mode = property(branding, "theme_mode")
	}
	switch normalizeThemeMode(mode) {
	case "light", "system":
		return s.palette("light")
	case "dark":
		return s.palette("dark")
	}
	if Truthy(branding) {
		stored = property(branding, "colors")
	}
	merged := s.palette("dark")
	entries(stored, func(key string, value any) {
		if !Truthy(value) || key == "__proto__" {
			return
		}
		if text := trim(toString(value)); text != "" {
			merged.Set(key, text)
		}
	})
	return merged
}

var reHex6 = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)

// hexToMutedRGBA turns #RRGGBB (the # is optional) into a translucent
// rgba() with the given alpha. ok is false for anything else.
func hexToMutedRGBA(hex any, alpha float64) (string, bool) {
	if hex == nil || hex == Undefined {
		return "", false
	}
	raw := strings.TrimPrefix(trim(toString(hex)), "#")
	if !reHex6.MatchString(raw) {
		return "", false
	}
	if math.IsNaN(alpha) || math.IsInf(alpha, 0) {
		alpha = 0.15
	}
	c, _ := hexToRGB(raw)
	return "rgba(" + strconv.Itoa(c.r) + ", " + strconv.Itoa(c.g) + ", " + strconv.Itoa(c.b) + ", " + httpx.JSNumberString(alpha) + ")", true
}

type rgb struct{ r, g, b int }

// hexToRGB reads a six digit hex colour; the first # anywhere in it is
// ignored.
func hexToRGB(hex any) (rgb, bool) {
	h := trim(strings.Replace(toString(Or(hex, "")), "#", "", 1))
	if !reHex6.MatchString(h) {
		return rgb{}, false
	}
	r, _ := strconv.ParseUint(h[0:2], 16, 8)
	g, _ := strconv.ParseUint(h[2:4], 16, 8)
	b, _ := strconv.ParseUint(h[4:6], 16, 8)
	return rgb{int(r), int(g), int(b)}, true
}

func luminance(c rgb) float64 {
	return float64(0.2126*luminanceComponent[c.r]) + float64(0.7152*luminanceComponent[c.g]) + float64(0.0722*luminanceComponent[c.b])
}

// ContrastRatio is the WCAG contrast of two colours. ok is false when one
// of them is no six digit hex colour.
func ContrastRatio(hexA, hexB any) (float64, bool) {
	a, okA := hexToRGB(hexA)
	b, okB := hexToRGB(hexB)
	if !okA || !okB {
		return 0, false
	}
	lumA, lumB := luminance(a), luminance(b)
	lighter, darker := lumA, lumB
	if lumB > lumA {
		lighter, darker = lumB, lumA
	}
	return (lighter + 0.05) / (darker + 0.05), true
}

// backgroundSpec is one of the login, agent and rdclient backgrounds of
// the appearance model.
func backgroundSpec(branding any, prefix, defaultType string) *Object {
	return object(
		"type", Or(property(branding, prefix+"_bg_type"), defaultType),
		"color", Or(property(branding, prefix+"_bg_color"), ""),
		"gradient", Or(property(branding, prefix+"_bg_gradient"), ""),
		"image_url", Or(property(branding, prefix+"_bg_image_url"), ""),
		"overlay", Or(property(branding, prefix+"_bg_overlay"), ""),
		"size", normalizeBackgroundSize(Or(property(branding, prefix+"_bg_size"), "cover")),
	)
}

// GetAppearanceModel returns the settings in the nested shape (version
// "2.0") the settings page works with. A branding that is nil, or empty in
// JavaScript's eyes, stands for the current settings.
func (s *Service) GetAppearanceModel(branding any) (out *Object, err error) {
	defer catch(&err)
	return s.appearanceModel(branding), nil
}

func (s *Service) appearanceModel(input any) *Object {
	branding := input
	if !Truthy(branding) {
		branding = s.GetBranding()
	}
	get := func(key string) any { return property(branding, key) }
	notFalse := func(key string) bool { return get(key) != "false" }

	colors := get("colors")
	semantic := NewObject()
	for _, pair := range semanticColorAliases {
		var value any = Undefined
		if colors != nil && colors != Undefined {
			value = property(colors, pair[1])
		}
		semantic.Set(pair[0], Or(value, ""))
	}
	out := object(
		"version", "2.0",
		"type", "neodesk-appearance",
		"revision", s.Revision(),
		"identity", object(
			"app_name", get("app_name"),
			"app_description", get("app_description"),
			"logo_type", get("logo_type"),
			"logo_icon", get("logo_icon"),
			"logo_svg", get("logo_svg"),
			"logo_url", get("logo_url"),
			"logo_text", get("logo_text"),
			"logo_text_accent", get("logo_text_accent"),
			"favicon_svg", get("favicon_svg"),
		),
		"typography", object(
			"font_heading", get("font_heading"),
			"font_body", get("font_body"),
		),
		"palette", object(
			"mode", Or(get("theme_mode"), "dark"),
			"colors", spread(NewObject(), Or(colors, NewObject())),
			"semantic", semantic,
		),
		"backgrounds", object(
			"console", object(
				"type", Or(get("bg_type"), "none"),
				"color", Or(get("bg_color"), ""),
				"gradient", Or(get("bg_gradient"), ""),
				"image_url", Or(get("bg_image_url"), ""),
				"blur", Or(get("bg_blur"), ""),
				"overlay", Or(get("bg_overlay"), ""),
				"size", normalizeBackgroundSize(Or(get("bg_size"), "cover")),
			),
			"login", backgroundSpec(branding, "login", "inherit"),
			"agent", backgroundSpec(branding, "agent", "none"),
			"rdclient", backgroundSpec(branding, "rdclient", "inherit"),
		),
		"surfaces", object(
			"glass_enabled", notFalse("glass_enabled"),
			"glass_color", get("glass_color"),
			"glass_blur", get("glass_blur"),
			"glass_opacity", get("glass_opacity"),
		),
	)
	promoMode := normalizeLoginPromoMode(get("login_promo_mode"))
	slides := get("login_slides")
	if _, isArray := slides.([]any); !isArray {
		slides = sanitizeLoginSlides(slides)
	}
	out.Set("login", object(
		"title", get("login_title"),
		"subtitle", get("login_subtitle"),
		"promo_mode", promoMode,
		"slides", slides,
	))
	out.Set("footer", object(
		"text", get("footer_text"),
		"show_powered_by", notFalse("show_powered_by"),
		"agent_show_powered_by", notFalse("agent_show_powered_by"),
	))
	customCSS := false
	if css := get("custom_css"); Truthy(css) {
		text, isString := css.(string)
		if !isString {
			throwType("branding.custom_css.trim is not a function")
		}
		customCSS = trim(text) != ""
	}
	out.Set("advanced", object("custom_css_enabled", customCSS))
	return out
}

// colourPairIssues are the issues of assessReadability about pairs of
// stored colours.
var colourPairIssues = map[string]bool{"page-text": true, "card-text": true, "muted-text": true, "button-primary": true}

// SettingsReadability is assessReadability for the settings
// page: of the stored colours it reports only what a page shows. They show
// with the custom theme. The light, dark and system themes are the
// built-in palettes, which take the accent alone, in a shade that reads on
// them and with black or white text on it, whichever reads better
// (brandAccentCSS), so a warning about white text on the stored accent
// would name a pair no page has. The issues about backgrounds stay.
func (s *Service) SettingsReadability(branding any) (out *Object, err error) {
	defer catch(&err)
	out = s.assessReadability(branding)
	settings := branding
	if !Truthy(settings) {
		settings = s.GetBranding()
	}
	if normalizeThemeMode(property(settings, "theme_mode")) == "custom" {
		return out, nil
	}
	issues, _ := property(out, "issues").([]any)
	kept, ok := []any{}, true
	for _, issue := range issues {
		if id, _ := property(issue, "id").(string); colourPairIssues[id] {
			continue
		}
		if property(issue, "severity") == "error" {
			ok = false
		}
		kept = append(kept, issue)
	}
	return object("ok", ok, "issues", kept), nil
}

// assessReadability checks the contrast of text on its
// backgrounds and whether picture and gradient backgrounds have enough
// overlay. The answer is {ok, issues}; ok is false when an issue is an
// error. A branding that is nil stands for the current settings.
func (s *Service) assessReadability(input any) *Object {
	branding := input
	if !Truthy(branding) {
		branding = s.GetBranding()
	}
	get := func(key string) any { return property(branding, key) }
	colors := NewObject()
	for _, key := range colorKeys {
		colors.Set(key, "")
	}
	spread(colors, Or(get("colors"), NewObject()))
	color := func(key string) any { return property(colors, key) }

	issues := []any{}
	ok := true
	checkPair := func(id string, foreground, background any, minimum float64) {
		ratio, valid := ContrastRatio(foreground, background)
		if !valid || ratio >= minimum {
			return
		}
		severity := "warning"
		if ratio < 3 {
			severity = "error"
			ok = false
		}
		fixed := toFixed2(ratio)
		rounded, _ := strconv.ParseFloat(fixed, 64)
		issues = append(issues, object(
			"id", id,
			"severity", severity,
			"ratio", rounded,
			"minimum", minimum,
			"message_key", "branding.readability_contrast",
			"message_params", object("item", id, "ratio", fixed, "minimum", minimum),
			"message", id+" contrast ratio "+fixed+" is below "+httpx.JSNumberString(minimum)+":1",
		))
	}
	checkPair("page-text", color("text_primary"), color("bg_primary"), 4.5)
	checkPair("card-text", color("text_primary"), color("bg_secondary"), 4.5)
	checkPair("muted-text", color("text_secondary"), color("bg_secondary"), 3)
	checkPair("button-primary", "#ffffff", color("accent_blue"), 3)

	for _, item := range []struct {
		id            string
		kind, overlay any
	}{
		{"console-background", get("bg_type"), get("bg_overlay")},
		{"login-background", get("login_bg_type"), Or(get("login_bg_overlay"), get("bg_overlay"))},
		{"rdclient-background", get("rdclient_bg_type"), Or(get("rdclient_bg_overlay"), get("bg_overlay"))},
	} {
		if item.kind != "image" && item.kind != "gradient" {
			continue
		}
		if overlay, _ := clampNumber(item.overlay, 0, 95); overlay < 25 {
			kind := item.kind.(string)
			issues = append(issues, object(
				"id", item.id,
				"severity", "warning",
				"message_key", "branding.readability_background",
				"message_params", object("item", item.id, "type", kind),
				"message", item.id+" uses "+kind+" with a low overlay; text may be hard to read.",
			))
		}
	}
	return object("ok", ok, "issues", issues)
}

// GetPublicAppearance returns the part of the current appearance that
// clients may read without signing in: identity, a small palette, the
// glass settings, one background and the readability check.
//
// It fails with a TypeError when a stored colour is an object that cannot
// be turned into text, which only a row written past SaveBranding can be.
func (s *Service) GetPublicAppearance() (out *Object, err error) {
	defer catch(&err)
	return s.publicAppearance(), nil
}

func (s *Service) publicAppearance() *Object {
	branding := s.GetBranding()
	appearance := s.appearanceModel(branding)
	sub := func(v any, keys ...string) any {
		for _, key := range keys {
			v = property(v, key)
		}
		return v
	}
	identity := func(key string) any { return sub(appearance, "identity", key) }
	colors := Or(sub(appearance, "palette", "colors"), NewObject())
	color := func(key, fallback string) any { return Or(property(colors, key), fallback) }
	only := func(logoType, key string) any {
		if identity("logo_type") == logoType {
			return identity(key)
		}
		return ""
	}
	background := sub(appearance, "backgrounds", "rdclient")
	if property(background, "type") == "inherit" {
		background = sub(appearance, "backgrounds", "console")
	}
	bg := func(key, fallback string) any { return Or(property(background, key), fallback) }

	return object(
		"version", "2.0",
		"revision", s.Revision(),
		"product", "neodesk-appearance",
		"identity", object(
			"app_name", Or(identity("app_name"), "NeoDesk"),
			"app_description", Or(identity("app_description"), ""),
			"logo_type", Or(identity("logo_type"), "icon"),
			"logo_icon", Or(identity("logo_icon"), "dns"),
			"logo_url", only("image", "logo_url"),
			"logo_text", only("text", "logo_text"),
			"logo_text_accent", only("text", "logo_text_accent"),
		),
		"palette", object(
			"mode", Or(sub(appearance, "palette", "mode"), "dark"),
			"primary", color("accent_blue", "#58a6ff"),
			"primary_hover", color("accent_blue_hover", "#79c0ff"),
			"background", color("bg_primary", "#0d1117"),
			"surface", color("bg_secondary", "#161b22"),
			"surface_raised", color("bg_tertiary", "#21262d"),
			"text", color("text_primary", "#e6edf3"),
			"muted", color("text_secondary", "#8b949e"),
			"border", color("border_primary", "#30363d"),
			"danger", color("accent_red", "#f85149"),
			"warning", color("accent_yellow", "#d29922"),
			"success", color("accent_green", "#2ea44f"),
		),
		"surfaces", object(
			"glass_enabled", sub(appearance, "surfaces", "glass_enabled"),
			"glass_blur", sub(appearance, "surfaces", "glass_blur"),
			"glass_opacity", sub(appearance, "surfaces", "glass_opacity"),
		),
		"background", object(
			"type", bg("type", "none"),
			"color", bg("color", ""),
			"gradient", bg("gradient", ""),
			"image_url", bg("image_url", ""),
			"overlay", bg("overlay", ""),
			"size", normalizeBackgroundSize(bg("size", "cover")),
		),
		"readability", s.assessReadability(branding),
	)
}
