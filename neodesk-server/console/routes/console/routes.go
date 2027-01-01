// Package console holds the endpoints the web app itself needs before it
// renders: the boot script that runs in the page's head, the bootstrap of
// a signed-in account and the strings of a language.
package console

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type handlers struct {
	d *kit.Deps
	// appName is the console's configured name, the bootstrap's app_name
	// when the branding has none.
	appName string
	// appVersion is the product version, read once at start.
	appVersion string
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, appName: branding.ConsoleName, appVersion: d.Config.Version}
	r := d.Router
	r.Get("/console-boot.js", h.bootScript)
	r.Get("/api/console/strings/{code}", d.I18n.Strings)
	r.Get("/api/console/bootstrap", h.bootstrap, d.RequireAuth)
}
