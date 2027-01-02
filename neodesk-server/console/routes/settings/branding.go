package settings

import (
	"cmp"
	"errors"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/qs"
	"github.com/neo-stk/neodesk/neodesk-server/gate"
)

// brandingAnswer is GET /api/settings/branding: the flat settings, the
// nested appearance model made from them, the readability checks, the
// revision, the branding mode and whether this server may hide the
// "Powered by NeoDesk" badge (gate.HidePoweredBy), which decides whether
// the settings page shows the two switches of the badge.
type brandingAnswer struct {
	Success          bool             `json:"success"`
	Data             *branding.Object `json:"data"`
	Appearance       *branding.Object `json:"appearance"`
	Readability      *branding.Object `json:"readability"`
	Revision         string           `json:"revision"`
	Mode             string           `json:"mode"`
	CanHidePoweredBy bool             `json:"can_hide_powered_by"`
}

// appearanceAnswer is GET /api/settings/appearance: the same with the model
// first.
type appearanceAnswer struct {
	Success          bool             `json:"success"`
	Data             *branding.Object `json:"data"`
	Flat             *branding.Object `json:"flat"`
	Readability      *branding.Object `json:"readability"`
	Revision         string           `json:"revision"`
	Mode             string           `json:"mode"`
	CanHidePoweredBy bool             `json:"can_hide_powered_by"`
}

// serverError is the answer of a read that failed: 500 with the
// translated "server error".
func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	kit.ServerError(w, r, h.log, what+" error:", err)
}

// model returns the stored settings with their appearance model and
// readability: what the settings page edits, whatever the branding mode.
func (h *handlers) model(r *http.Request) (flat, model, readability *branding.Object, err error) {
	flat = h.d.Branding.StoredBranding()
	if model, err = h.d.Branding.GetAppearanceModel(flat); err != nil {
		return nil, nil, nil, err
	}
	if readability, err = h.d.Branding.SettingsReadability(flat); err != nil {
		return nil, nil, nil, err
	}
	return flat, model, readability, nil
}

// getBranding answers GET /api/settings/branding.
func (h *handlers) getBranding(w http.ResponseWriter, r *http.Request) {
	flat, model, readability, err := h.model(r)
	if err != nil {
		h.serverError(w, r, "Get branding", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, brandingAnswer{Success: true, Data: flat, Appearance: model, Readability: readability, Revision: h.d.Branding.Revision(),
		Mode: h.d.Branding.Mode(), CanHidePoweredBy: gate.HidePoweredBy()})
}

// getAppearance answers GET /api/settings/appearance, the versioned
// appearance model of the settings page.
func (h *handlers) getAppearance(w http.ResponseWriter, r *http.Request) {
	flat, model, readability, err := h.model(r)
	if err != nil {
		h.serverError(w, r, "Get appearance", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, appearanceAnswer{Success: true, Data: model, Flat: flat, Readability: readability, Revision: h.d.Branding.Revision(),
		Mode: h.d.Branding.Mode(), CanHidePoweredBy: gate.HidePoweredBy()})
}

// listBackgrounds answers GET /api/settings/branding/backgrounds: the
// uploaded background pictures, newest first, each with in_use: whether
// the stored settings or a saved profile use it (such a picture cannot be
// deleted).
func (h *handlers) listBackgrounds(w http.ResponseWriter, r *http.Request) {
	list, err := h.d.Branding.ListBackgrounds()
	if err != nil {
		h.serverError(w, r, "List branding backgrounds", err)
		return
	}
	used, err := h.d.Branding.PicturesInUse(r.Context())
	if err != nil {
		h.serverError(w, r, "List branding backgrounds", err)
		return
	}
	for _, item := range list {
		if o, ok := item.(*branding.Object); ok {
			o.Set("in_use", used[o.Text("name")])
		}
	}
	kit.OK(w, r, list)
}

// deleteBackground answers DELETE /api/settings/branding/backgrounds/{name}:
// the uploaded background picture goes when nothing uses it
// (branding.DeleteBackground). 404 for a name that is no such picture,
// 409 for one the settings or a saved profile use.
func (h *handlers) deleteBackground(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := h.d.Branding.DeleteBackground(r.Context(), name)
	switch {
	case errors.Is(err, branding.ErrPictureNotFound):
		kit.Fail(w, r, http.StatusNotFound, inCallersLanguage(r, branding.ErrPictureNotFound.Error()))
		return
	case errors.Is(err, branding.ErrPictureInUse):
		kit.Fail(w, r, http.StatusConflict, inCallersLanguage(r, branding.ErrPictureInUse.Error()))
		return
	case err != nil:
		h.serverError(w, r, "Delete branding background", err)
		return
	}
	_ = h.d.LogAction(r, "branding_bg_delete", "Deleted background: "+name)
	kit.JSON(w, r, http.StatusOK, messageAnswer{Success: true, Message: "Background deleted"})
}

// listProfiles answers GET /api/settings/branding/profiles: the saved
// appearance profiles by name, without their settings.
func (h *handlers) listProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := h.d.Branding.ListProfiles(r.Context())
	if err != nil {
		h.serverError(w, r, "List branding profiles", err)
		return
	}
	kit.OK(w, r, profiles)
}

// listThemes answers GET /api/settings/themes: the built-in theme presets.
func (h *handlers) listThemes(w http.ResponseWriter, r *http.Request) {
	themes, err := h.d.Branding.ListThemes()
	if err != nil {
		h.log.Error("List themes error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_themes", nil))
		return
	}
	kit.OK(w, r, themes)
}

// searchFonts answers GET /api/settings/fonts?q=&category=&source=: the
// curated fonts, or with source=google the longer list, that match the
// search text (cut at 100 characters) and the category (default "all",
// cut at 20).
func (h *handlers) searchFonts(w http.ResponseWriter, r *http.Request) {
	query, err1 := queryText(r, "q", "", 100)
	category, err2 := queryText(r, "category", "all", 20)
	source, err3 := queryText(r, "source", "curated", 20)
	var fonts []any
	err := cmp.Or(err1, err2, err3)
	if err == nil {
		if source == "google" {
			fonts, err = h.d.Branding.SearchGoogleFonts(query, category)
		} else {
			fonts, err = h.d.Branding.SearchFonts(query, category)
		}
	}
	if err != nil {
		h.log.Error("Font search error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_search_fonts", nil))
		return
	}
	kit.OK(w, r, fonts)
}

// queryText is String(req.query[name] || fallback).substring(0, limit).
// It fails where JavaScript cannot make text of the value.
func queryText(r *http.Request, name, fallback string, limit int) (string, error) {
	value := qs.Of(r).Get(name)
	text := fallback
	if value.Truthy() {
		var err error
		if text, err = value.Text(); err != nil {
			return "", err
		}
	}
	return httpx.JSFirst(text, limit), nil
}

// localFonts answers GET /api/settings/fonts/local: the fonts installed on
// this server.
func (h *handlers) localFonts(w http.ResponseWriter, r *http.Request) {
	fonts, err := h.d.Branding.ListLocalFonts()
	if err != nil {
		h.log.Error("List local fonts error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_fonts", nil))
		return
	}
	kit.OK(w, r, fonts)
}

// brandingCSS answers GET /css/branding.css: the stylesheet made from the
// settings, for everyone. The browser asks again at every page load
// (no-cache) and gets 304 while the settings are the same, so a saved
// change shows at the next reload; with a minute's cache it showed up to
// a minute later, also to the admin who saved it (BUGS L373). X-Branding-Revision names
// the settings it was made from. When it cannot be made the answer is
// still 200, with a comment as the body. With ?custom=0 it leaves out the
// administrator's own CSS: the pages of quick support and invite links ask
// for it so (webui.isCodePage).
func (h *handlers) brandingCSS(w http.ResponseWriter, r *http.Request) {
	generate := h.d.Branding.GenerateThemeCSS
	if r.URL.Query().Get("custom") == "0" {
		generate = h.d.Branding.GenerateThemeCSSWithoutCustom
	}
	css, err := generate()
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if err != nil {
		h.log.Error("Branding stylesheet not made:", err)
		httpx.WriteBody(w, r, http.StatusOK, "", []byte("/* branding error */"))
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Branding-Revision", h.d.Branding.Revision())
	httpx.WriteBody(w, r, http.StatusOK, "", []byte(css))
}

// themeCSS answers GET /css/theme.css, the older address of the same
// stylesheet, without the revision.
func (h *handlers) themeCSS(w http.ResponseWriter, r *http.Request) {
	css, err := h.d.Branding.GenerateThemeCSS()
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if err != nil {
		h.log.Error("Theme stylesheet not made:", err)
		httpx.WriteBody(w, r, http.StatusOK, "", []byte("/* theme error */"))
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	httpx.WriteBody(w, r, http.StatusOK, "", []byte(css))
}

// favicon answers GET /branding/favicon.svg: the square icon of a custom
// branding (icon_url, a PNG or SVG upload) with its own content type, else
// the administrator's own favicon SVG, else the NeoDesk mark, cached for
// five minutes. The console's policy gets the directive sandbox: nothing
// in an SVG document runs, even when someone opens the address itself.
func (h *handlers) favicon(w http.ResponseWriter, r *http.Request) {
	policy := w.Header().Get("Content-Security-Policy")
	if policy != "" {
		policy += ";"
	}
	w.Header().Set("Content-Security-Policy", policy+"sandbox")
	w.Header().Set("Cache-Control", "public, max-age=300")
	if icon, contentType, ok := h.d.Branding.Icon(); ok {
		if contentType == "image/svg+xml" {
			contentType += "; charset=utf-8"
		}
		httpx.WriteBody(w, r, http.StatusOK, contentType, icon)
		return
	}
	httpx.WriteBody(w, r, http.StatusOK, "image/svg+xml; charset=utf-8", []byte(h.d.Branding.GenerateFavicon()))
}
