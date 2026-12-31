// Package companionupdate serves the files installed Companions update
// from, on the client API port (and /client-api on the console's port):
// the signed manifest, its signature and the packages of the newest
// Companion release, and of each embedded profile's newest build
// (package console/companionupdates). NeoDesk Headless gets its update from
// here in the same way.
package companionupdate

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// ClientAPI adds the routes to the client API port, in both modes.
func ClientAPI(d *kit.Deps) {
	updates := d.CompanionUpdates
	if updates == nil {
		return
	}
	r := d.Early
	r.Get(companionupdates.GenericPath+"{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		updates.ServeGeneric(w, r, r.PathValue("tag"), r.PathValue("name"))
	})
	r.Get(companionupdates.EmbeddedPath+"{bundle}/{name}", func(w http.ResponseWriter, r *http.Request) {
		updates.ServeEmbedded(w, r, r.PathValue("bundle"), r.PathValue("name"))
	})
	r.Get(companionupdates.HeadlessPath+"{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		updates.ServeHeadless(w, r, r.PathValue("tag"), r.PathValue("name"))
	})
}
