package onboard

import (
	"errors"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The key of a Mac's background service (docs/root-channel.md): root's work
// waits until somebody who may admit computers approves it.

// serviceKeysAtOnce is how many keys one request approves.
const serviceKeysAtOnce = 1000

// serviceKeyResult is what became of one key of a request for several.
type serviceKeyResult struct {
	DeviceID string `json:"device_id"`
	Error    string `json:"error,omitempty"`
}

func actorOf(r *http.Request) string {
	if u := kit.User(r); u != nil {
		return u.Username
	}
	return ""
}

// listServiceKeys answers GET /api/onboard/service-keys.
func (h *handlers) listServiceKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := h.codes.ServiceKeys(r.Context())
	if err != nil {
		h.serverError(w, r, "List the services' keys:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": true, "keys": keys})
}

// approveServiceKeys answers POST /api/onboard/service-keys/approve with
// {"keys": ["<device ID>=<fingerprint>"]}: the keys that were shown, one or
// many. One that isn't the waiting key any more stays unapproved, and the
// answer says so; the others count.
func (h *handlers) approveServiceKeys(w http.ResponseWriter, r *http.Request) {
	keys, _ := jsreq.Prop(jsreq.Body(r), "keys").([]any)
	if len(keys) == 0 || len(keys) > serviceKeysAtOnce {
		fail(w, r, http.StatusBadRequest, "keys_required")
		return
	}
	results, approved := make([]serviceKeyResult, 0, len(keys)), 0
	for _, key := range keys {
		entry, _ := key.(string)
		id, fingerprint, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || !authn.IsDeviceID(id) {
			fail(w, r, http.StatusBadRequest, "keys_required")
			return
		}
		result := serviceKeyResult{DeviceID: id}
		switch err := h.codes.DecideServiceKey(r.Context(), id, "approve", fingerprint, actorOf(r)); {
		case err == nil:
			approved++
			h.audit(r, "device_service_key_approved", "Approved the background service's key "+fingerprint+" of device "+id)
		case errors.Is(err, onboard.ErrNoServiceKey), errors.Is(err, onboard.ErrServiceKeyChanged):
			result.Error = err.Error()
		default:
			h.log.Error("Approve the service's key of", id+":", err)
			result.Error = "server_error"
		}
		results = append(results, result)
	}
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": approved == len(results), "results": results})
}

// decideServiceKey answers POST /api/onboard/devices/{id}/service-key/refuse
// and /withdraw with {"fingerprint": "..."}.
func (h *handlers) decideServiceKey(verb string) http.HandlerFunc {
	action := map[string]string{"refuse": "refused", "withdraw": "withdrawn"}[verb]
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		shown, _ := jsreq.Prop(jsreq.Body(r), "fingerprint").(string)
		if !authn.IsDeviceID(id) {
			fail(w, r, http.StatusNotFound, onboard.ErrNoServiceKey.Error())
			return
		}
		fingerprint := strings.TrimSpace(shown)
		switch err := h.codes.DecideServiceKey(r.Context(), id, verb, fingerprint, actorOf(r)); {
		case errors.Is(err, onboard.ErrNoServiceKey):
			fail(w, r, http.StatusNotFound, err.Error())
		case errors.Is(err, onboard.ErrServiceKeyChanged):
			fail(w, r, http.StatusConflict, err.Error())
		case err != nil:
			h.serverError(w, r, "Decide about the service's key:", err)
		default:
			h.audit(r, "device_service_key_"+action, "The background service's key "+fingerprint+" of device "+id+" was "+action)
			kit.JSON(w, r, http.StatusOK, map[string]bool{"success": true})
		}
	}
}
