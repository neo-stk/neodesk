// Package phase45 holds the routes of routes/phase4_5.routes.js: the
// profile of the signed-in operator and what a consent popup shows about
// them, Companion templates and enrollment with a template, the releases
// of the generic NeoDesk Companion with their downloads, the pairing of a
// Companion, and the installer list of the public portal.
package phase45

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type handlers struct {
	d        *kit.Deps
	log      *kit.Logger
	releases *companionreleases.Service
}

// Register adds the group's routes, in the order of the Node file.
func Register(d *kit.Deps) {
	getenv := d.Config.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	relOpts := companionreleases.OptionsFrom(d.Config.DataDir, getenv)
	if d.Store != nil {
		store := d.Store
		relOpts.ImportSourceFunc = func(ctx context.Context) (companionreleases.ImportSource, error) {
			return companionreleases.LoadImportSource(ctx, store)
		}
	}
	h := &handlers{
		d:        d,
		log:      d.Log.Child("phase4_5"),
		releases: companionreleases.New(relOpts),
	}
	manage, approve := d.RequirePermission("enrollment.manage"), d.RequirePermission("enrollment.approve")
	r := d.Router
	r.Get("/api/users/me/profile", h.profile, d.RequireAuth)
	r.Put("/api/users/me/profile", h.saveProfile, d.RequireAuth)
	r.Get("/api/nd/operator-info", h.operatorInfo)
	r.Get("/api/companion-templates", h.templates, d.RequireAuth, manage)
	r.Post("/api/companion-templates", h.createTemplate, d.RequireAuth, manage)
	r.Delete("/api/companion-templates/{id}", h.deleteTemplate, d.RequireAuth, manage)
	r.Get("/api/companion-releases", h.listReleases, d.RequireAuth, manage)
	r.Get("/api/companion-releases/available", h.availableReleases, d.RequireAuth, manage)
	r.Get("/api/companion-releases/signing-status", h.signingStatus, d.RequireAuth, manage)
	r.Post("/api/companion-releases/sync", h.syncRelease, d.RequireAuth, manage)
	r.Get("/api/companion-releases/auto-import", h.autoImport, d.RequireAuth, manage)
	r.Put("/api/companion-releases/auto-import", h.setAutoImport, d.RequireAuth, manage)
	r.Get("/api/companion-releases/source", h.importSource, d.RequireAuth, d.RequireAdmin, manage)
	r.Put("/api/companion-releases/source", h.setImportSource, d.RequireAuth, d.RequireAdmin, manage)
	r.Get("/api/companion-releases/rollout", h.rollout, d.RequireAuth, d.RequireAdmin, manage)
	r.Put("/api/companion-releases/rollout", h.changeRollout, d.RequireAuth, d.RequireAdmin, manage)
	r.Post("/api/companion-pairing/activate", h.activate, d.RequireAuth, approve)
	r.Get(DownloadPrefix+"{tag}/{name}", h.download, d.Limits.FileAccess.Middleware)
	// The address of the downloads before the rename, which download
	// pages and links people kept still name.
	r.Get(OldDownloadPrefix+"{tag}/{name}", h.download, d.Limits.FileAccess.Middleware)
	r.Post("/api/nd/enroll", h.enroll)
	r.Get("/api/portal/installers", h.installers, d.Limits.FileAccess.Middleware)
}

// The addresses a file of an imported Companion release is served at:
// the one the installer list hands out and the one from before the
// rename, with the release's tag and the file's name behind.
const (
	DownloadPrefix    = "/downloads/companion/"
	OldDownloadPrefix = "/downloads/generic-agent/"
)

// field is req.body?.[key] as JavaScript saw it: Undefined when the body
// has no such member.
func field(r *http.Request, key string) any {
	raw := kit.Body(r).Raw(key)
	if raw == nil {
		return branding.Undefined
	}
	v, err := branding.ParseJSON(raw)
	if err != nil {
		return branding.Undefined
	}
	return v
}

// textOr is String(v || fallback). It fails where JavaScript cannot make
// text of the value.
func textOr(v any, fallback string) (string, error) {
	if !branding.Truthy(v) {
		return fallback, nil
	}
	return branding.ToString(v)
}

// failure is {success: false, error}, with code when the refusal has one.
type failure struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	kit.JSON(w, r, status, failure{Error: message})
}
