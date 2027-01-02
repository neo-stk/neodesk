package branding

import (
	"context"
	"errors"
	"fmt"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// renamedKeys are the settings and the members of the appearance answers
// that NeoDesk 4.0.0 renamed from camelCase to snake_case, by old name.
// Rows, profiles and slides stored before are converted once
// (convertOldKeys); a theme file that still holds an old name is refused
// (ErrOldThemeFile).
var renamedKeys = map[string]string{
	"accentBlue":              "accent_blue",
	"accentBlueHover":         "accent_blue_hover",
	"accentBlueMuted":         "accent_blue_muted",
	"accentGreen":             "accent_green",
	"accentGreenHover":        "accent_green_hover",
	"accentGreenMuted":        "accent_green_muted",
	"accentPurple":            "accent_purple",
	"accentPurpleHover":       "accent_purple_hover",
	"accentPurpleMuted":       "accent_purple_muted",
	"accentRed":               "accent_red",
	"accentRedHover":          "accent_red_hover",
	"accentRedMuted":          "accent_red_muted",
	"accentYellow":            "accent_yellow",
	"accentYellowHover":       "accent_yellow_hover",
	"accentYellowMuted":       "accent_yellow_muted",
	"agentBgColor":            "agent_bg_color",
	"agentBgGradient":         "agent_bg_gradient",
	"agentBgImageUrl":         "agent_bg_image_url",
	"agentBgOverlay":          "agent_bg_overlay",
	"agentBgSize":             "agent_bg_size",
	"agentBgType":             "agent_bg_type",
	"agentShowPoweredBy":      "agent_show_powered_by",
	"appDescription":          "app_description",
	"appName":                 "app_name",
	"appearanceSchemaVersion": "appearance_schema_version",
	"bgBlur":                  "bg_blur",
	"bgColor":                 "bg_color",
	"bgElevated":              "bg_elevated",
	"bgGradient":              "bg_gradient",
	"bgImageUrl":              "bg_image_url",
	"bgOverlay":               "bg_overlay",
	"bgPrimary":               "bg_primary",
	"bgSecondary":             "bg_secondary",
	"bgSize":                  "bg_size",
	"bgTertiary":              "bg_tertiary",
	"bgType":                  "bg_type",
	"borderPrimary":           "border_primary",
	"borderSecondary":         "border_secondary",
	"brandingMode":            "branding_mode",
	"canHidePoweredBy":        "can_hide_powered_by",
	"customCss":               "custom_css",
	"customCssEnabled":        "custom_css_enabled",
	"dangerHover":             "danger_hover",
	"dangerMuted":             "danger_muted",
	"faviconSvg":              "favicon_svg",
	"fontBody":                "font_body",
	"fontHeading":             "font_heading",
	"footerText":              "footer_text",
	"glassBlur":               "glass_blur",
	"glassColor":              "glass_color",
	"glassEnabled":            "glass_enabled",
	"glassOpacity":            "glass_opacity",
	"iconUrl":                 "icon_url",
	"imageUrl":                "image_url",
	"inUse":                   "in_use",
	"infoHover":               "info_hover",
	"infoMuted":               "info_muted",
	"loginBgColor":            "login_bg_color",
	"loginBgGradient":         "login_bg_gradient",
	"loginBgImageUrl":         "login_bg_image_url",
	"loginBgOverlay":          "login_bg_overlay",
	"loginBgSize":             "login_bg_size",
	"loginBgType":             "login_bg_type",
	"loginPromoMode":          "login_promo_mode",
	"loginSlides":             "login_slides",
	"loginSubtitle":           "login_subtitle",
	"loginTitle":              "login_title",
	"logoDarkUrl":             "logo_dark_url",
	"logoIcon":                "logo_icon",
	"logoSvg":                 "logo_svg",
	"logoText":                "logo_text",
	"logoTextAccent":          "logo_text_accent",
	"logoType":                "logo_type",
	"logoUrl":                 "logo_url",
	"mailLogoUrl":             "mail_logo_url",
	"messageKey":              "message_key",
	"messageParams":           "message_params",
	"primaryHover":            "primary_hover",
	"primaryMuted":            "primary_muted",
	"promoMode":               "promo_mode",
	"rdclientBgColor":         "rdclient_bg_color",
	"rdclientBgGradient":      "rdclient_bg_gradient",
	"rdclientBgImageUrl":      "rdclient_bg_image_url",
	"rdclientBgOverlay":       "rdclient_bg_overlay",
	"rdclientBgSize":          "rdclient_bg_size",
	"rdclientBgType":          "rdclient_bg_type",
	"removePictures":          "remove_pictures",
	"showPoweredBy":           "show_powered_by",
	"slideKey":                "slide_key",
	"successHover":            "success_hover",
	"successMuted":            "success_muted",
	"surfaceElevated":         "surface_elevated",
	"surfaceRaised":           "surface_raised",
	"textMuted":               "text_muted",
	"textPrimary":             "text_primary",
	"textSecondary":           "text_secondary",
	"themeMode":               "theme_mode",
	"updatedAt":               "updated_at",
	"warningHover":            "warning_hover",
	"warningMuted":            "warning_muted",
}

// RenamedKeys returns the old and new names of renamedKeys.
func RenamedKeys() map[string]string {
	out := make(map[string]string, len(renamedKeys))
	for old, name := range renamedKeys {
		out[old] = name
	}
	return out
}

// ErrOldThemeFile is the refusal of a theme file that a NeoDesk version
// before 4.0.0 wrote: its settings have the names from before the rename.
var ErrOldThemeFile = errors.New("Theme file from before 4.0.0")

// holdsOldKeys reports whether a parsed JSON value has a member named as
// before the rename, at any depth.
func holdsOldKeys(v any) bool {
	switch v := v.(type) {
	case *Object:
		for _, key := range v.Keys() {
			if _, old := renamedKeys[key]; old {
				return true
			}
			if value, _ := v.Get(key); holdsOldKeys(value) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if holdsOldKeys(item) {
				return true
			}
		}
	}
	return false
}

// renameOldKeys returns v with every member named as before the rename
// named the new way, at any depth, in the same order. A member whose new
// name is there too is dropped: the new one was written later.
func renameOldKeys(v any) any {
	switch v := v.(type) {
	case *Object:
		out := NewObject()
		for _, key := range v.Keys() {
			if _, taken := renamedKeys[key]; taken && v.Has(renamedKeys[key]) {
				continue
			}
			value, _ := v.Get(key)
			name := key
			if renamed, old := renamedKeys[key]; old {
				name = renamed
			}
			out.Set(name, renameOldKeys(value))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = renameOldKeys(item)
		}
		return out
	}
	return v
}

// renameInJSON renames the old members of a JSON text. ok is false when
// the text is no JSON or holds no old member.
func renameInJSON(text string) (renamed string, ok bool) {
	parsed, err := parseJSON(text)
	if err != nil || !holdsOldKeys(parsed) {
		return text, false
	}
	return Stringify(renameOldKeys(parsed)), true
}

// convertOldKeys renames what was stored before NeoDesk 4.0.0: the rows of
// branding_config named the old way (a row of the new name wins over one
// of the old), the members of the JSON values (the colours, the slides)
// and the settings in branding_profiles. It changes nothing on a database
// without old names, so it runs at every load: at start and after a
// restore of an older backup. When branding_config cannot be read it does
// nothing and answers no error: the load reads the table next and reports
// that itself. A failure after that is its own. written is how many rows
// it changed: none on a database it has converted before.
func convertOldKeys(ctx context.Context, db *store.DB) (written int, err error) {
	if db == nil {
		return 0, nil
	}
	rows, err := getBrandingConfig(ctx, db)
	if err != nil {
		// the load reads the same table next and says it failed
		return 0, nil
	}
	have := map[string]bool{}
	for _, row := range rows {
		have[row.key] = true
	}
	type change struct{ from, to, value string }
	var changes []change
	for _, row := range rows {
		to := row.key
		if renamed, old := renamedKeys[row.key]; old {
			to = renamed
		}
		value, renamedValue := renameInJSON(row.value)
		if to == row.key && !renamedValue {
			continue
		}
		changes = append(changes, change{row.key, to, value})
	}
	profiles, err := listBrandingProfileRows(ctx, db)
	if err != nil {
		return 0, fmt.Errorf("read the branding profiles: %w", err)
	}
	type profileChange struct {
		id   int64
		data string
	}
	var profileChanges []profileChange
	for _, p := range profiles {
		if data, ok := renameInJSON(p.data); ok {
			profileChanges = append(profileChanges, profileChange{p.id, data})
		}
	}
	if len(changes) == 0 && len(profileChanges) == 0 {
		return 0, nil
	}
	return len(changes) + len(profileChanges), db.InTx(ctx, func(tx *store.Tx) error {
		for _, c := range changes {
			switch {
			case c.from == c.to:
				_, err = tx.Exec(ctx, "UPDATE branding_config SET value = ? WHERE key = ?", wellFormed(c.value), c.from)
			case have[c.to]:
				_, err = tx.Exec(ctx, "DELETE FROM branding_config WHERE key = ?", c.from)
			default:
				_, err = tx.Exec(ctx, "UPDATE branding_config SET key = ?, value = ? WHERE key = ?", c.to, wellFormed(c.value), c.from)
			}
			if err != nil {
				return err
			}
		}
		for _, p := range profileChanges {
			if _, err := tx.Exec(ctx, "UPDATE branding_profiles SET data = ? WHERE id = ?", wellFormed(p.data), p.id); err != nil {
				return err
			}
		}
		return nil
	})
}

// WithNewNames is a parsed setting, set of settings or theme with every
// member named as before 4.0.0 renamed, at any depth (renameOldKeys). A
// restore of an older settings snapshot reads its branding with it.
func WithNewNames(v any) any { return renameOldKeys(v) }
