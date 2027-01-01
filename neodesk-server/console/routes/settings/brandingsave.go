package settings

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// requestBody is req.body as the branding service reads it: the JSON the
// client sent, the fields of a form, {} for anything else. It is read
// with branding.ParseJSON because the cleaning rules depend on what was
// really sent (a number, a list, a repeated key).
func requestBody(r *http.Request) (any, error) {
	return branding.ParseJSON(middleware.BodyValue(r).Raw())
}

// failMessage answers status with err.message, or with fallback when the
// error has no message.
func failMessage(w http.ResponseWriter, r *http.Request, status int, err error, fallback string) {
	message := branding.Message(err)
	if message == "" {
		message = fallback
	}
	kit.Fail(w, r, status, inCallersLanguage(r, message))
}

// saveBranding answers POST /api/settings/branding: the settings in the
// flat or the nested shape are cleaned and stored, and the answer is what
// GET /api/settings/branding answers now. A body that only switches the
// theme (theme_mode with at most colors and glass_color) is audited as a
// theme switch.
//
// branding_mode, next to the settings, sets the branding mode (neodesk or
// custom, see console/branding/storage.md); any other value is refused
// with 400 before anything is stored. A body without it leaves the mode
// as it is, whatever the settings are.
func (h *handlers) saveBranding(w http.ResponseWriter, r *http.Request) {
	updates, err := requestBody(r)
	if err != nil {
		h.serverError(w, r, "Save branding", err)
		return
	}
	// The settings are an object; a list names no setting and would only
	// be stored as a new revision and audited as a change
	settings, isObject := updates.(*branding.Object)
	if !isObject {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_branding_data", nil))
		return
	}
	if refused := oldBrandingName(updates); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	mode, setMode := "", false
	if settings.Has(modeField) {
		value, _ := settings.Get(modeField)
		text, isText := value.(string)
		if !isText || !brandmode.Valid(text) {
			kit.Fail(w, r, http.StatusBadRequest, inCallersLanguage(r, "Invalid branding mode"))
			return
		}
		mode, setMode = text, true
	}
	if problems := branding.CheckSettings(updates, h.d.Branding.StoredBranding()); len(problems) > 0 {
		refuseSettings(w, r, problems)
		return
	}
	b := h.d.Branding
	// A body that only sets the mode stores no settings: a save writes the
	// schema version too, which would give the settings a new revision
	if !modeOnly(updates) {
		if err := b.SaveBranding(r.Context(), updates); err != nil {
			h.serverError(w, r, "Save branding", err)
			return
		}
	}
	modeChanged := setMode && mode != b.Mode()
	if modeChanged {
		if err := b.SetMode(r.Context(), mode); err != nil {
			h.serverError(w, r, "Save branding", err)
			return
		}
	}
	saved := b.StoredBranding()
	readability, err := b.SettingsReadability(saved)
	if err != nil {
		h.serverError(w, r, "Save branding", err)
		return
	}
	action, details := "branding_update", "Updated branding configuration"
	if themeOnly(updates) {
		action, details = "theme_toggle", "Theme switched to "+settings.Text("theme_mode")
	}
	if !modeOnly(updates) {
		_ = h.d.LogAction(r, action, details)
	}
	if modeChanged {
		_ = h.d.LogAction(r, "branding_update", "Branding mode set to "+mode)
	}
	model, err := b.GetAppearanceModel(saved)
	if err != nil {
		h.serverError(w, r, "Save branding", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, brandingAnswer{Success: true, Data: saved, Appearance: model, Readability: readability, Revision: b.Revision(),
		Mode: b.Mode(), CanHidePoweredBy: gate.HidePoweredBy()})
}

// modeField is the member of the save's body that sets the branding mode.
const modeField = "branding_mode"

// modeOnly reports a body that sets the branding mode and nothing else.
func modeOnly(updates any) bool {
	o, ok := updates.(*branding.Object)
	return ok && o.Len() == 1 && o.Has(modeField)
}

type refusedField struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type refusedSettings struct {
	Success bool           `json:"success"`
	Error   string         `json:"error"`
	Field   string         `json:"field"`
	Fields  []refusedField `json:"fields"`
}

// refuseSettings answers 400 for values a save would clean or drop
// (branding.CheckSettings): error and field name the first, fields lists
// each with its reason in the caller's language. Nothing is stored.
func refuseSettings(w http.ResponseWriter, r *http.Request, problems []branding.Problem) {
	answer := refusedSettings{Fields: make([]refusedField, 0, len(problems))}
	for _, p := range problems {
		var vars []any
		for name, value := range p.Params {
			vars = append(vars, name, value)
		}
		message := kit.T(r, "settings.appearance.refused_"+p.Reason, kit.Vars(vars...))
		answer.Fields = append(answer.Fields, refusedField{Field: p.Field, Message: message})
	}
	answer.Error, answer.Field = answer.Fields[0].Message, answer.Fields[0].Field
	kit.JSON(w, r, http.StatusBadRequest, answer)
}

// themeOnly reports a body whose keys are all theme_mode, colors or
// glass_color, with a theme_mode that is not empty. A list has index keys
// and never is one.
func themeOnly(updates any) bool {
	o, ok := updates.(*branding.Object)
	if !ok || o.Len() == 0 {
		return false
	}
	for _, key := range o.Keys() {
		if key != "theme_mode" && key != "colors" && key != "glass_color" {
			return false
		}
	}
	return branding.Truthy(branding.Field(o, "theme_mode"))
}

type messageAnswer struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type resetAnswer struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	// Removed are the pictures deleted with remove_pictures
	Removed []string `json:"removed,omitempty"`
}

// resetBranding answers POST /api/settings/branding/reset: every stored
// setting is deleted, so the defaults apply. With remove_pictures true in
// the body, the uploaded logos and backgrounds that no saved profile uses
// are deleted too (branding.RemoveUnusedPictures); the answer names them
// in removed.
func (h *handlers) resetBranding(w http.ResponseWriter, r *http.Request) {
	body, _ := requestBody(r)
	if refused := oldBrandingName(body); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	removePictures := branding.Field(body, "remove_pictures") == true
	b := h.d.Branding
	if err := b.ResetBranding(r.Context()); err != nil {
		h.serverError(w, r, "Reset branding", err)
		return
	}
	answer := resetAnswer{Success: true, Message: "Branding reset to defaults"}
	if !removePictures {
		_ = h.d.LogAction(r, "branding_reset", "Reset branding to defaults")
		kit.JSON(w, r, http.StatusOK, answer)
		return
	}
	removed, err := b.RemoveUnusedPictures(r.Context())
	// The count as a field: the console names it in its language (#635)
	_ = h.d.LogAction(r, "branding_reset", "Reset branding to defaults; pictures_deleted="+strconv.Itoa(len(removed)))
	if err != nil {
		h.serverError(w, r, "Reset branding", err)
		return
	}
	answer.Removed = removed
	kit.JSON(w, r, http.StatusOK, answer)
}

// exportBranding answers GET /api/settings/branding/export: the current
// settings as a theme file to download.
func (h *handlers) exportBranding(w http.ResponseWriter, r *http.Request) {
	preset, err := h.d.Branding.ExportPreset()
	if err != nil {
		h.serverError(w, r, "Export branding", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="neodesk-theme.json"`)
	kit.JSON(w, r, http.StatusOK, preset)
}

// importBranding answers POST /api/settings/branding/import with a theme
// file as the body.
func (h *handlers) importBranding(w http.ResponseWriter, r *http.Request) {
	preset, err := requestBody(r)
	if err != nil {
		h.serverError(w, r, "Import branding", err)
		return
	}
	ok, err := h.d.Branding.ImportPreset(r.Context(), preset)
	if errors.Is(err, branding.ErrOldThemeFile) {
		kit.Fail(w, r, http.StatusBadRequest, inCallersLanguage(r, err.Error()))
		return
	}
	if err != nil {
		h.serverError(w, r, "Import branding", err)
		return
	}
	if !ok {
		kit.Fail(w, r, http.StatusBadRequest, inCallersLanguage(r, "Invalid theme preset file"))
		return
	}
	_ = h.d.LogAction(r, "branding_import", "Imported branding preset")
	kit.JSON(w, r, http.StatusOK, messageAnswer{Success: true, Message: "Theme imported successfully"})
}

// applyTheme answers POST /api/settings/themes/{id}/apply: a built-in
// theme becomes the current settings.
func (h *handlers) applyTheme(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	result, err := h.d.Branding.ApplyTheme(r.Context(), id)
	if err != nil {
		h.log.Error("Apply theme error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_apply_theme", nil))
		return
	}
	switch result {
	case branding.ThemeInvalidID:
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_theme_id", nil))
		return
	case branding.ThemeNotFound:
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.theme_not_found", nil))
		return
	case branding.ThemeInvalidFormat:
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_theme_format", nil))
		return
	}
	_ = h.d.LogAction(r, "theme_apply", "Applied theme: "+id)
	kit.JSON(w, r, http.StatusOK, messageAnswer{Success: true, Message: `Theme "` + id + `" applied`})
}
