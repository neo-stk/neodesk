package rustdeskapi

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapipath"
)

// billingActivity passes a controlled device's report of a stretch
// without input (POST /api/billing/activity) on to the API server, whose
// billing leaves the stretch out. The API checks the device's id and
// uuid; the console keeps nothing of it.
func (h *handlers) billingActivity(w http.ResponseWriter, r *http.Request) {
	goapipath.ProxyToGo(h.d.GoAPI, w, r, http.MethodPost, goapipath.PathOf(r, "/billing/activity"), goapipath.Body(goapipath.RequestBody(r)))
}
