package dataguard

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// RegisterReports adds the routes for what the devices say about the rules
// (#1464), each at one address: the device's report beside its other routes at
// /api/nd, and the read for people at /api/dataguard. The API server keeps the
// reports (api/dlp_report.go), as those on the resource rules.
func RegisterReports(d *kit.Deps) {
	h := newHandlers(d)
	d.Router.Get("/api/dataguard/reports", h.deviceReports, d.RequireAuth, d.RequirePermission("device.view"))
	d.Router.Post("/api/nd/dlp-policies/report", h.reportApplied, d.RequireDeviceToken, d.RequireTokenDeviceMatch)
}

const unreachable = "Failed to reach Go server"

// reportApplied answers POST /api/nd/dlp-policies/report: the token's device
// says per type of rule whether it applies it. The answer is the API server's
// status and body.
func (h *handlers) reportApplied(w http.ResponseWriter, r *http.Request) {
	path := "/devices/" + goapi.EncodeURIComponent(kit.Device(r).DeviceID) + "/dlp-report"
	resp, err := h.api.Request(r.Context(), http.MethodPost, path, goapipath.Body(goapipath.RequestBody(r)))
	if err != nil {
		status, data := goapipath.FailureOf(err, unreachable)
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, resp.Status, resp.Data())
}

// deviceReport is a device's last report: per type of rule whether the device
// applies it, else why not, and since when.
type deviceReport struct {
	DeviceID   string `json:"device_id"`
	Hostname   string `json:"hostname"`
	DeviceType string `json:"device_type"`
	Types      []struct {
		PolicyType string `json:"policy_type"`
		Supported  bool   `json:"supported"`
		// Partial: applied, but from a place the person could change (an app not
		// installed as a service) — shown as "part".
		Partial bool `json:"partial"`
		// ReasonCode: the console says it in the reader's language; Reason is the
		// app's English fallback.
		ReasonCode string `json:"reason_code"`
		Reason     string `json:"reason"`
		Since      string `json:"since"`
	} `json:"types"`
	UpdatedAt string `json:"updated_at"`
}

type reportList struct {
	Devices []deviceReport `json:"devices"`
}

// deviceReports answers GET /api/dataguard/reports: the last report of every
// device that sent one. An account with a device scope gets its devices'.
func (h *handlers) deviceReports(w http.ResponseWriter, r *http.Request) {
	failed := func(err error) {
		h.log.Error("GET /reports error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to fetch reports")
	}
	scope, err := h.scope(r)
	if err != nil {
		failed(err)
		return
	}
	resp, err := h.api.Get(r.Context(), "/dlp-reports")
	if err != nil {
		failed(err)
		return
	}
	var all reportList
	if err := resp.Decode(&all); err != nil {
		failed(err)
		return
	}
	mine := reportList{Devices: []deviceReport{}}
	for _, device := range all.Devices {
		if scope.Has(device.DeviceID) {
			mine.Devices = append(mine.Devices, device)
		}
	}
	kit.JSON(w, r, http.StatusOK, mine)
}
