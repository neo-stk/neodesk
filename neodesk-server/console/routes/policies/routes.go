// Package policies holds the console's routes for the policies of an
// organization (connection, features, security, network, update) and for
// the attestation records of devices, with the two routes devices call:
// GET /api/nd/device-policy and POST /api/nd/attestation. The routes pass
// their calls on to the API server.
package policies

import (
	"context"
	"math"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

type handlers struct {
	api  *goapi.Client
	log  *kit.Logger
	info *serverinfo.Service
	// https reports whether the apps can reach this server over HTTPS
	https func() bool
}

// withHTTPS is the request's context with whether this server has HTTPS, for
// the devices that prove their chip only over it. An administrator who came
// over HTTPS shows that it has, also behind a proxy nobody set up here.
func (h *handlers) withHTTPS(r *http.Request) context.Context {
	if h.https == nil {
		return r.Context()
	}
	return api.WithServerHTTPS(r.Context(), kit.Secure(r) || h.https())
}

// categories are the policies an organization has, each with its own
// write route.
var categories = []string{"connection", "features", "security", "network", "update"}

// Register adds the group's routes. Reads and writes are for the admin
// roles and need a session; a write of an organization's policies also
// needs org.edit, as the API server asks for the same write. Clearing a
// group (DELETE) is that write with an empty group.
func Register(d *kit.Deps) {
	h := &handlers{api: d.GoAPI, log: d.Log.Child("Policies"), info: d.ServerInfo, https: d.ServesHTTPS}
	r := d.Router

	r.Get("/api/panel/policies/{orgId}", h.read(""), d.RequireAuth, d.RequireAdmin)
	for _, category := range categories {
		r.Put("/api/panel/policies/{orgId}/"+category, h.write("/"+category), d.RequireAuth, d.RequireAdmin, d.RequirePermission("org.edit"))
		r.Delete("/api/panel/policies/{orgId}/"+category, h.clear("/"+category), d.RequireAuth, d.RequireAdmin, d.RequirePermission("org.edit"))
	}
	r.Get("/api/panel/policies/{orgId}/resolved", h.resolved, d.RequireAuth, d.RequireAdmin)
	r.Get("/api/panel/policies/{orgId}/effective/{deviceId}", h.effective, d.RequireAuth, d.RequireAdmin)
	r.Get("/api/panel/policies/{orgId}/audit", h.read("/audit"), d.RequireAuth, d.RequireAdmin)

	r.Get("/api/nd/device-policy", h.devicePolicy, d.RequireDeviceToken, d.RequireTokenDeviceMatch, d.SignedAnswer("device-policy"))

	r.Get("/api/panel/attestation", h.attestations, d.RequireAuth, d.RequireAdmin)
	r.Get("/api/panel/attestation/{deviceId}", h.attestation, d.RequireAuth, d.RequireAdmin)
	r.Put("/api/panel/attestation/{deviceId}", h.setAttestation, d.RequireAuth, d.RequireAdmin, d.RequirePermission("enrollment.approve"))
	r.Post("/api/panel/attestation/{deviceId}/recheck", h.recheckAttestation, d.RequireAuth, d.RequireAdmin, d.RequirePermission("enrollment.approve"))

	// The device's attestation, device-token routes beside the resource
	// rules: fetch a signed challenge, post its chip-signed answer, post the
	// binding report.
	r.Get("/api/nd/attestation-challenge", h.challenge, d.RequireDeviceToken, d.RequireTokenDeviceMatch, d.SignedAnswer("attestation-challenge"))
	r.Post("/api/nd/attestation-challenge", h.challengeAnswer, d.RequireDeviceToken, d.RequireTokenDeviceMatch)
	r.Post("/api/nd/attestation", h.report, d.RequireDeviceToken, d.RequireTokenDeviceMatch)
}

// policyPath is the API path of an organization's policies with a suffix.
// An organization id that cannot go into a path is an error.
func policyPath(r *http.Request, suffix string) (string, error) {
	org, err := goapipath.AssertSafeAPIID(r.PathValue("orgId"), "orgId")
	if err != nil {
		return "", err
	}
	return "/org/" + goapi.EncodeURIComponent(org) + "/policy" + suffix, nil
}

// read answers GET /api/panel/policies/{orgId} (suffix "") and
// /api/panel/policies/{orgId}/audit. The first is 200 {} when the API
// server has no policy routes.
func (h *handlers) read(suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path, err := policyPath(r, suffix)
		if err != nil {
			refuse(w, r, err)
			return
		}
		h.proxy(w, r, http.MethodGet, path, suffix == "")
	}
}

// write answers PUT /api/panel/policies/{orgId}/{category} with the
// policy as the body.
func (h *handlers) write(suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path, err := policyPath(r, suffix)
		if err != nil {
			refuse(w, r, err)
			return
		}
		h.proxy(w, r, http.MethodPut, path, false, goapipath.Body(goapipath.RequestBody(r)))
	}
}

// effective answers GET /api/panel/policies/{orgId}/effective/{deviceId}:
// the policies that hold for one device. The device id is checked before
// the organization id.
func (h *handlers) effective(w http.ResponseWriter, r *http.Request) {
	device, err := goapipath.AssertSafeAPIID(r.PathValue("deviceId"), "deviceId")
	if err != nil {
		refuse(w, r, err)
		return
	}
	path, err := policyPath(r, "")
	if err != nil {
		refuse(w, r, err)
		return
	}
	h.proxy(w, r, http.MethodGet, path+"/effective/"+goapi.EncodeURIComponent(device), false)
}

// refuse answers an id that cannot go into a path with 400 and the
// check's text ("Invalid orgId", "Invalid deviceId").
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
}

// proxy calls the API server and answers with its status and body.
// defaults marks the call for an organization's own policies.
//
//	no answer                              500 {"error":"Go server unreachable"}
//	404 for the organization's policies    200 {}, so the page shows its defaults
//	(defaults)                             with an API server that has no policies
//	any other failure                      its status and body; {"error":"Go server unreachable"}
//	                                       for a body that is empty, false, 0 or null
func (h *handlers) proxy(w http.ResponseWriter, r *http.Request, method, path string, defaults bool, opts ...goapi.CallOption) {
	resp, err := h.api.Request(r.Context(), method, path, opts...)
	if err == nil {
		goapipath.WriteJSON(w, r, resp.Status, resp.Data())
		return
	}
	status, data := goapipath.FailureOf(err, "Go server unreachable")
	if status == http.StatusNotFound && defaults {
		h.log.Warn("The API server answered 404 for " + path + ": answering empty defaults. Its build has no policy routes.")
		kit.JSON(w, r, http.StatusOK, struct{}{})
		return
	}
	goapipath.WriteJSON(w, r, status, data)
}

const (
	defaultLimit = 50
	maxLimit     = 200
	// maxOffset is the largest whole number a JSON number holds exactly.
	maxOffset = 1<<53 - 1
)

type noRecords struct {
	Records []any `json:"records"`
	Total   int   `json:"total"`
}

// attestations answers GET /api/panel/attestation?limit=&offset=: the
// attestation records. limit is the whole number the query starts with,
// 50 when it gives none or 0, and held to 1 to 200; offset is 0 when it
// gives none and held to 0 to 2^53-1. Both go on as plain digits. Each is
// read from one text: a list or an object (limit[]=1, limit[toString]=1)
// is answered with 400 "Invalid limit" or "Invalid offset" before any
// call. An API server without attestation answers 404, which is the empty
// list here.
func (h *handlers) attestations(w http.ResponseWriter, r *http.Request) {
	limit, ok := queryInt(r, "limit", defaultLimit)
	if !ok {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: "Invalid limit"})
		return
	}
	limit = math.Max(1, math.Min(limit, maxLimit))
	offset, ok := queryInt(r, "offset", 0)
	if !ok {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: "Invalid offset"})
		return
	}
	offset = math.Max(0, math.Min(offset, maxOffset))
	path := "/attestation?limit=" + httpx.JSNumberString(limit) + "&offset=" + httpx.JSNumberString(offset)
	resp, err := h.api.Get(h.withHTTPS(r), path)
	if err == nil {
		goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
		return
	}
	if missing(err) {
		kit.JSON(w, r, http.StatusOK, noRecords{Records: []any{}})
		return
	}
	status, data := goapipath.FailureOf(err, "Attestation fetch failed")
	goapipath.WriteJSON(w, r, status, data)
}

// queryInt is parseInt(req.query[name]) || fallback: the whole number the
// value starts with, and the fallback when the query has none, or the
// value starts with none or with 0. ok is false for a value that is no
// single text.
func queryInt(r *http.Request, name string, fallback float64) (n float64, ok bool) {
	text, given, err := qs.Text(qs.Of(r), name)
	if !given {
		return fallback, true
	}
	if err != nil {
		return 0, false
	}
	n = goapipath.ParseInt(text)
	if n == 0 || math.IsNaN(n) {
		return fallback, true
	}
	return n, true
}

// missing reports a call the API server has no route for, or that found
// nobody listening.
func missing(err error) bool {
	failed := goapi.AsError(err)
	return failed.Status() == http.StatusNotFound || (failed != nil && failed.Code == "ECONNREFUSED")
}

type unknownDevice struct {
	Status   string `json:"status"`
	DeviceID string `json:"device_id"`
}

// attestation answers GET /api/panel/attestation/{deviceId}: the record
// of one device, and {"status":"unknown","device_id":...} when the API
// server has none or no attestation at all.
func (h *handlers) attestation(w http.ResponseWriter, r *http.Request) {
	device, err := goapipath.AssertSafeAPIID(r.PathValue("deviceId"), "deviceId")
	if err != nil {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
		return
	}
	resp, err := h.api.Get(h.withHTTPS(r), "/attestation/"+goapi.EncodeURIComponent(device))
	if err == nil {
		goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
		return
	}
	if missing(err) {
		kit.JSON(w, r, http.StatusOK, unknownDevice{Status: "unknown", DeviceID: r.PathValue("deviceId")})
		return
	}
	status, data := goapipath.FailureOf(err, "Attestation fetch failed")
	goapipath.WriteJSON(w, r, status, data)
}

// setAttestation answers PUT /api/panel/attestation/{deviceId} with
// {action, chip_hash?}: an administrator accepts a device's new chip, chooses
// the real one of two computers or revokes the device. It passes the body on
// to the API server's PUT /attestation.
func (h *handlers) setAttestation(w http.ResponseWriter, r *http.Request) {
	device, err := goapipath.AssertSafeAPIID(r.PathValue("deviceId"), "deviceId")
	if err != nil {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
		return
	}
	resp, err := h.api.Request(r.Context(), http.MethodPut, "/attestation/"+goapi.EncodeURIComponent(device), goapipath.Body(goapipath.RequestBody(r)))
	if err != nil {
		status, data := goapipath.FailureOf(err, "Attestation update failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, resp.Status, resp.Data())
}

// recheckAttestation answers POST /api/panel/attestation/{deviceId}/recheck:
// an administrator's "Check now". It asks the API server for a fresh proof
// before the device's next daily one.
func (h *handlers) recheckAttestation(w http.ResponseWriter, r *http.Request) {
	device, err := goapipath.AssertSafeAPIID(r.PathValue("deviceId"), "deviceId")
	if err != nil {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
		return
	}
	resp, err := h.api.Request(r.Context(), http.MethodPost, "/attestation/"+goapi.EncodeURIComponent(device)+"/recheck")
	if err != nil {
		status, data := goapipath.FailureOf(err, "Attestation recheck failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, resp.Status, resp.Data())
}
