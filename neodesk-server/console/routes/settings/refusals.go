package settings

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/renamed"
)

// refusalKeys are the fixed English refusals of the appearance and
// branding routes and the keys of their texts in the language files, so
// a refusal comes in the caller's language (BUGS L419).
var refusalKeys = map[string]string{
	"Invalid theme preset file":        "settings.appearance.refused_theme_file",
	"Theme file from before 4.0.0":     "settings.appearance.refused_old_theme_file",
	"Invalid font file type":           "settings.appearance.refused_font_file",
	"Invalid file type":                "settings.appearance.refused_image_file",
	"Profile name is required":         "settings.appearance.refused_profile_name",
	"Profile name already exists":      "settings.appearance.refused_profile_taken",
	"Cannot delete the active profile": "settings.appearance.refused_active_profile",
	"Invalid branding mode":            "settings.brand.refused_mode",
	"Invalid upload target":            "settings.brand.refused_upload_target",
	"Picture not found":                "settings.appearance.refused_picture_missing",
	"Picture is in use":                "settings.appearance.refused_picture_in_use",
}

// inCallersLanguage is an English refusal of refusalKeys in the caller's
// language; English, and any other text, as it is.
func inCallersLanguage(r *http.Request, english string) string {
	key, ok := refusalKeys[english]
	if !ok {
		return english
	}
	if text := kit.T(r, key, nil); text != key && text != "" {
		return text
	}
	return english
}

// oldBrandingName is the refusal of a body that sends a branding setting
// under the name it had before 4.0.0, at any depth (the nested appearance,
// a profile's branding, a slide), "" when it sends none.
func oldBrandingName(body any) string {
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case *branding.Object:
			for _, key := range v.Keys() {
				seen[key] = true
				value, _ := v.Get(key)
				walk(value)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(body)
	return renamed.Refusal(renamed.Branding, func(name string) bool { return seen[name] })
}
