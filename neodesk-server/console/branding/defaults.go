package branding

// MaxLoginSlides is the most slides the sign-in page shows.
const MaxLoginSlides = 10

// LegacyDefaultLogoURL is the logo image older versions stored as the
// default. It counts as "no logo of your own".
const LegacyDefaultLogoURL = "/img/neodesk_icon.png"

// colorKeys are the colours of a palette, in the order they are stored and
// written. The CSS custom property of bg_primary is --bg-primary, and so on.
var colorKeys = []string{
	"bg_primary", "bg_secondary", "bg_tertiary", "bg_elevated",
	"text_primary", "text_secondary",
	"accent_blue", "accent_blue_hover", "accent_blue_muted",
	"accent_green", "accent_green_hover", "accent_green_muted",
	"accent_red", "accent_red_hover", "accent_red_muted",
	"accent_yellow", "accent_yellow_hover", "accent_yellow_muted",
	"accent_purple", "accent_purple_hover", "accent_purple_muted",
	"border_primary", "border_secondary",
}

// semanticColorAliases pairs the names of the appearance model with the
// palette colours they stand for.
var semanticColorAliases = [][2]string{
	{"primary", "accent_blue"},
	{"primary_hover", "accent_blue_hover"},
	{"primary_muted", "accent_blue_muted"},
	{"success", "accent_green"},
	{"success_hover", "accent_green_hover"},
	{"success_muted", "accent_green_muted"},
	{"danger", "accent_red"},
	{"danger_hover", "accent_red_hover"},
	{"danger_muted", "accent_red_muted"},
	{"warning", "accent_yellow"},
	{"warning_hover", "accent_yellow_hover"},
	{"warning_muted", "accent_yellow_muted"},
	{"info", "accent_purple"},
	{"info_hover", "accent_purple_hover"},
	{"info_muted", "accent_purple_muted"},
	{"surface", "bg_secondary"},
	{"surface_raised", "bg_tertiary"},
	{"surface_elevated", "bg_elevated"},
	{"text_primary", "text_primary"},
	{"text_muted", "text_secondary"},
	{"border", "border_primary"},
}

// appearanceSections lists, for each section of the nested appearance
// shape, the flat settings it holds.
var appearanceSections = []struct {
	name string
	keys []string
}{
	{"identity", []string{"app_name", "app_description", "logo_type", "logo_icon", "logo_svg", "logo_url", "logo_text", "logo_text_accent", "favicon_svg", "logo_dark_url", "icon_url", "mail_logo_url"}},
	{"typography", []string{"font_heading", "font_body"}},
	{"palette", []string{"theme_mode", "colors"}},
	{"console", []string{"bg_type", "bg_color", "bg_gradient", "bg_image_url", "bg_blur", "bg_overlay", "bg_size"}},
	{"surfaces", []string{"glass_enabled", "glass_color", "glass_blur", "glass_opacity"}},
	{"login", []string{"login_bg_type", "login_bg_color", "login_bg_gradient", "login_bg_image_url", "login_bg_overlay", "login_title", "login_subtitle", "login_promo_mode", "login_slides"}},
	{"agent", []string{"agent_bg_type", "agent_bg_color", "agent_bg_gradient", "agent_bg_image_url", "agent_show_powered_by"}},
	{"rdclient", []string{"rdclient_bg_type", "rdclient_bg_color", "rdclient_bg_gradient", "rdclient_bg_image_url", "rdclient_bg_overlay", "rdclient_bg_size"}},
	{"footer", []string{"footer_text", "show_powered_by"}},
	{"advanced", []string{"custom_css"}},
}

// defaultSettings are the settings of an untouched console, in the order
// the console lists them. "login_slides" and "colors" are filled in by
// DefaultBranding.
var defaultSettings = [][2]string{
	{"app_name", "NeoDesk"},
	{"app_description", "NeoDesk Server Management"},
	{"logo_type", "default"},
	{"logo_icon", "dns"},
	{"logo_svg", ""},
	{"logo_url", ""},
	{"logo_text", ""},
	{"logo_text_accent", ""},
	{"font_heading", ""},
	{"font_body", ""},
	{"favicon_svg", ""},
	{"bg_type", "none"},
	{"bg_color", ""},
	{"bg_gradient", ""},
	{"bg_image_url", ""},
	{"bg_blur", ""},
	{"bg_overlay", ""},
	{"bg_size", "cover"},
	{"glass_enabled", "false"},
	{"glass_color", "#161b22"},
	{"glass_blur", "16"},
	{"glass_opacity", "55"},
	{"login_bg_type", "inherit"},
	{"login_bg_color", ""},
	{"login_bg_gradient", ""},
	{"login_bg_image_url", ""},
	{"login_bg_overlay", ""},
	{"login_title", ""},
	{"login_subtitle", ""},
	{"login_promo_mode", "classic"},
	{"login_slides", ""},
	{"footer_text", ""},
	{"show_powered_by", "true"},
	{"agent_bg_type", "none"},
	{"agent_bg_color", ""},
	{"agent_bg_gradient", ""},
	{"agent_bg_image_url", ""},
	{"agent_show_powered_by", "true"},
	{"custom_css", ""},
	{"appearance_schema_version", "2"},
	{"theme_mode", "system"},
	{"colors", ""},
	{"rdclient_bg_type", "inherit"},
	{"rdclient_bg_color", ""},
	{"rdclient_bg_gradient", ""},
	{"rdclient_bg_image_url", ""},
	{"rdclient_bg_overlay", ""},
	{"rdclient_bg_size", "cover"},
	// The pictures of a custom branding next to the logo, each an upload
	// stored as the logo is (StoreLogo): the logo for dark backgrounds, the
	// square icon (favicon) and the logo for mails. They are newer than the
	// recordings of the Node console, which is why they come last and the
	// oracle tests compare only the recorded settings (recordedOnly).
	{"logo_dark_url", ""},
	{"icon_url", ""},
	{"mail_logo_url", ""},
}

// isSetting reports whether key is one of the settings.
var isSetting = func() map[string]bool {
	m := make(map[string]bool, len(defaultSettings))
	for _, pair := range defaultSettings {
		m[pair[0]] = true
	}
	return m
}()

// DefaultBranding returns the settings of an untouched console as a new
// object: every setting a string, "colors" an object of empty strings and
// "login_slides" the four built-in slides.
func DefaultBranding() *Object {
	o := NewObject()
	for _, pair := range defaultSettings {
		switch pair[0] {
		case "login_slides":
			o.Set("login_slides", DefaultLoginSlides())
		case "colors":
			colors := NewObject()
			for _, key := range colorKeys {
				colors.Set(key, "")
			}
			o.Set("colors", colors)
		default:
			o.Set(pair[0], pair[1])
		}
	}
	return o
}

// objectPrototype lists the names every JavaScript object answers to
// without having them as keys. Code that asks "is this name in the
// object" or looks a name up in a table gets a yes for these, and the text
// below when the found value is used as a key.
var objectPrototype = map[string]string{
	"constructor":          "function Object() { [native code] }",
	"__defineGetter__":     "function __defineGetter__() { [native code] }",
	"__defineSetter__":     "function __defineSetter__() { [native code] }",
	"hasOwnProperty":       "function hasOwnProperty() { [native code] }",
	"__lookupGetter__":     "function __lookupGetter__() { [native code] }",
	"__lookupSetter__":     "function __lookupSetter__() { [native code] }",
	"isPrototypeOf":        "function isPrototypeOf() { [native code] }",
	"propertyIsEnumerable": "function propertyIsEnumerable() { [native code] }",
	"toString":             "function toString() { [native code] }",
	"valueOf":              "function valueOf() { [native code] }",
	"__proto__":            "[object Object]",
	"toLocaleString":       "function toLocaleString() { [native code] }",
}
