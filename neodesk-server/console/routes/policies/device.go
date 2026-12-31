package policies

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// devicePolicy answers GET /api/nd/device-policy: the policy of the
// token's device as the API server has it. A device the request names
// besides the token (the body's or the query's device_id, X-Device-Id)
// only has to be that device, which the match guard in front checks.
//
//	no answer from the API server            500 {"error":"Policy fetch failed"}
//	any other failure                        its status and body
func (h *handlers) devicePolicy(w http.ResponseWriter, r *http.Request) {
	path := "/peers/" + goapi.EncodeURIComponent(kit.Device(r).DeviceID) + "/policy"
	resp, err := h.api.Get(r.Context(), path)
	if err != nil {
		status, data := goapipath.FailureOf(err, "Policy fetch failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
}

// report answers POST /api/nd/attestation with {device_id, platform_data?}:
// the device's security-chip binding goes to the API server as
// {platform_data}. The match guard in front made the text of device_id the
// token's device id, which is always an id the API path takes. A device
// with no chip reports too, with no attestation block (#5). The device's own
// address goes along, for the chip's record.
//
//	device_id missing or empty      400 {"error":"device_id required"}
//	no answer from the API server   500 {"error":"Attestation report failed"}
//	any other failure               its status and body
func (h *handlers) report(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if !body.Get("device_id").Truthy() {
		kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: "device_id required"})
		return
	}
	data := goapi.NewObject()
	if body.Has("platform_data") {
		data.Set("platform_data", parsed(body.Raw("platform_data")))
	}
	path := "/peers/" + goapi.EncodeURIComponent(kit.Device(r).DeviceID) + "/attestation"
	resp, err := h.api.Request(r.Context(), http.MethodPost, path, goapipath.Body(data), goapi.From(kit.ClientIP(r)))
	if err != nil {
		status, data := goapipath.FailureOf(err, "Attestation report failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
}

// challenge answers GET /api/nd/attestation-challenge: a fresh nonce for the
// token's device to chip-sign. The answer is signed by the server
// (SignedAnswer), so the device trusts it is its server's.
// With ?check=1 the answer has no nonce, only whether a fresh proof is
// wanted, and an open challenge stays as it is.
//
//	no answer from the API server   500 {"error":"Attestation challenge failed"}
//	any other failure               its status and body
func (h *handlers) challenge(w http.ResponseWriter, r *http.Request) {
	path := "/peers/" + goapi.EncodeURIComponent(kit.Device(r).DeviceID) + "/attestation/challenge"
	if r.URL.Query().Get("check") == "1" {
		path += "?check=1"
	}
	resp, err := h.api.Get(r.Context(), path)
	if err != nil {
		status, data := goapipath.FailureOf(err, "Attestation challenge failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
}

// challengeAnswer answers POST /api/nd/attestation-challenge with
// {nonce, signature}: the token's device's chip signature over the
// challenge, passed on to the API server with the device's own address.
//
//	no answer from the API server   500 {"error":"Attestation challenge failed"}
//	any other failure               its status and body
func (h *handlers) challengeAnswer(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	data := goapi.NewObject(
		"nonce", parsed(body.Raw("nonce")),
		"signature", parsed(body.Raw("signature")),
	)
	path := "/peers/" + goapi.EncodeURIComponent(kit.Device(r).DeviceID) + "/attestation/challenge"
	resp, err := h.api.Request(r.Context(), http.MethodPost, path, goapipath.Body(data), goapi.From(kit.ClientIP(r)))
	if err != nil {
		status, data := goapipath.FailureOf(err, "Attestation challenge failed")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, resp.Data())
}

// parsed is a member of the body as JSON.parse gave it.
func parsed(raw []byte) any {
	value, err := goapi.Parse(raw)
	if err != nil {
		return nil
	}
	return value
}
