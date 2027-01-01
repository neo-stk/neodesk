package ndapi

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// What a client may read of the panel without signing in: who it is, as
// the branding was saved last.

type serverInfoAnswer struct {
	OK        bool   `json:"ok"`
	Product   string `json:"product"`
	Version   string `json:"version"`
	PanelName any    `json:"panel_name"`
}

// serverInfo answers GET /api/nd/server-info: the panel's identity, which
// the remote viewer checks a panel address with.
func (h *handlers) serverInfo(w http.ResponseWriter, r *http.Request) {
	name, _ := h.d.Branding.GetBranding().Get("app_name")
	kit.JSON(w, r, http.StatusOK, serverInfoAnswer{
		OK: true, Product: "neodesk-panel", Version: h.version,
		PanelName: goapi.Or(name, branding.ConsoleName),
	})
}
