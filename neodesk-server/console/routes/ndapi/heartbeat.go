package ndapi

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type heartbeatAnswer struct {
	Success    bool       `json:"success"`
	ServerTime httpx.Time `json:"server_time"`
	// PendingConnections is always empty: agents read the list
	PendingConnections []struct{} `json:"pending_connections"`
}

// heartbeat answers POST /api/nd/heartbeat {device_id}: the device is
// online. The device is the body's device_id when that is truthy, which the
// match guard compared by its text (so 900100001 and ["900100001"] pass for
// that device), else the token's; a value that is no text marks the device
// the database finds for it.
func (h *handlers) heartbeat(w http.ResponseWriter, r *http.Request) {
	// device_id is required: never answered, the token names a device
	id := jsbind.String(kit.Device(r).DeviceID)
	if raw := kit.Body(r).Get("device_id"); raw.Truthy() {
		id = jsbind.Of(raw)
	}
	_ = updateOnlineStatus(r.Context(), h.d.Store, id)
	kit.JSON(w, r, http.StatusOK, heartbeatAnswer{Success: true, ServerTime: httpx.TimeOf(h.now()), PendingConnections: []struct{}{}})
}
