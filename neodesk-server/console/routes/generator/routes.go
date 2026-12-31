// Package generator holds the routes of the NeoDesk Companion generator
// (routes/generator.routes.js): the old /generator address, the template
// module and the client builder (/api/generator/module/...), the bundle
// records and their builds (/api/generator/bundles...), the public
// download portal of a bundle (/api/d/{publicId}/...) and the old
// rustdesk.toml generator. The work is done by package console/generator.
//
// The bundle and preview routes take JSON of up to 16 MB (a logo in
// base64): the console's JSON parser leaves their bodies to them
// (middleware.BodyOptions.RouteBodies), and they read them after their
// checks.
package generator

import (
	"context"
	"io/fs"
	"net/http"
	"path/filepath"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	gen "github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/console/webui"
)

type handlers struct {
	gen        *gen.Service
	serverInfo *serverinfo.Service
	branding   *branding.Service
	apiURL     string
	dataDir    string
	artifacts  *httpx.Static
	errors     *webui.Host
	log        *kit.Logger
}

// Register adds the group's routes in the order of the Node file, and
// the build worker unless AGENT_BUILD_WORKER turns it off.
func Register(d *kit.Deps) {
	h := &handlers{
		gen:        d.Generator,
		serverInfo: d.ServerInfo,
		branding:   d.Branding,
		apiURL:     d.Config.APIURL,
		dataDir:    d.Config.DataDir,
		errors:     d.WebUI,
		log:        d.Log.Child("generator"),
	}
	h.artifacts = httpx.NewStatic(d.Config.CompanionArtifactDir, httpx.StaticOptions{
		NoIndex:       true,
		NoFallthrough: true,
		Dotfiles:      "allow",
		SetHeaders:    attachment,
		OnError: func(w http.ResponseWriter, r *http.Request, status int, err error) {
			h.errors.ServerError(w, r, err, status)
		},
	})
	admin := []kit.Middleware{d.RequireAuth, d.RequireAdmin}
	// The bundles and the preview read their JSON after the checks
	large := []kit.Middleware{d.RequireAuth, d.RequireAdmin, middleware.RouteJSON(middleware.BodyOptions{
		Limit: 16 << 20,
		OnError: func(w http.ResponseWriter, r *http.Request, status int, err error) {
			h.errors.ServerError(w, r, err, status)
		},
	})}
	r := d.Router
	r.Get("/generator", h.oldAddress)

	r.Get("/api/generator/module/status", h.moduleStatus, admin...)
	r.Post("/api/generator/module/accept-terms", h.acceptTerms, admin...)
	r.Post("/api/generator/module/install", h.install, d.RequireAuth, d.RequireAdmin, d.RequirePermission("server.config"))
	r.Post("/api/generator/module/install-local", h.installLocal, admin...)

	r.Get("/api/generator/bundles", h.listBundles, admin...)
	r.Get("/api/generator/bundles/{bundleId}", h.getBundle, admin...)
	r.Get("/api/generator/defaults", h.defaults, admin...)
	r.Post("/api/generator/bundles", h.createBundle, large...)
	r.Put("/api/generator/bundles/{bundleId}", h.updateBundle, large...)
	r.Post("/api/generator/bundles/{bundleId}/rebuild", h.rebuild, admin...)
	r.Post("/api/generator/bundles/{bundleId}/rebuild/{platform}/{arch}/{format}", h.rebuildPlatform, admin...)
	r.Get("/api/generator/build-status", h.buildStatus, admin...)
	r.Post("/api/generator/bundles/{bundleId}/revoke", h.revoke, admin...)
	r.Delete("/api/generator/bundles/{bundleId}", h.deleteBundle, admin...)
	r.Post("/api/generator/preview", h.preview, large...)
	r.Get("/api/generator/platforms", h.platforms, admin...)

	r.Get("/api/d/{publicId}/manifest", h.manifest)
	r.Get("/api/d/{publicId}/page", h.page)
	r.Get("/api/d/{publicId}/download/{platform}/{arch}/{format}", h.download)

	// The client configuration, as Manual setup gives it: the accounts that
	// let computers join
	join := d.RequireAnyPermission("enrollment.approve", "enrollment.manage")
	r.Get("/api/generator/config", h.legacyConfig, d.RequireAuth, join)
	r.Post("/api/generator/generate-config", h.generateConfig, d.RequireAuth, join)

	if d.Config.CompanionBuildWorker {
		d.Jobs.Add("client build worker", h.runWorker)
	}
}

// runWorker is the start-up hook of the old console: the build worker,
// and in embedded mode a sync of the client source that queues new
// generations when the commit changed.
func (h *handlers) runWorker(ctx context.Context) {
	if h.gen.Embedded() {
		go func() {
			result, err := h.gen.SyncAndQueueRebuilds(ctx, false)
			if err != nil {
				h.log.Warn("NeoDesk-Client sync/rebuild deferred:", err.Error())
				return
			}
			if result.Get("queued") == true {
				h.log.Info("NeoDesk-Client " + result.Str("sha") + " changed; embedded Support rebuild queued")
			}
		}()
	}
	h.gen.Run(ctx)
}

// oldAddress answers GET /generator: the agents page replaced it.
func (h *handlers) oldAddress(w http.ResponseWriter, r *http.Request) {
	httpx.Redirect(w, r, http.StatusMovedPermanently, "/agents")
}

// attachment is the Content-Disposition res.download set.
func attachment(w http.ResponseWriter, filePath string, _ fs.FileInfo) {
	w.Header().Set("Content-Disposition", contentDisposition(filepath.Base(filePath)))
}
