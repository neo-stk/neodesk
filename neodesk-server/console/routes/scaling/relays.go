package scaling

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

var (
	addressPattern = regexp.MustCompile(`^[A-Za-z0-9._\-:[\]]+:[0-9]{1,5}$`)
	// Letters and digits of any script, white space and . _ - # / ( )
	namePattern = regexp.MustCompile(`^[\p{L}\p{N}\s\x0B\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}._\-#/()]{1,80}$`)
)

const (
	maxRelays = 100
	maxRules  = 200
)

// validateRelay returns what is wrong with the body of a relay, "" when
// it can be stored.
func validateRelay(body middleware.JSONObject) string {
	if refused := renamed.Refusal(renamed.ScalingRelay, body.Has); refused != "" {
		return refused
	}
	name := text(body.Get("name"), "")
	address := text(body.Get("address"), "")
	if n := httpx.JSLength(name); n < 1 || n > 80 {
		return "name must be 1-80 characters"
	}
	if !namePattern.MatchString(name) {
		return "name contains invalid characters"
	}
	if !addressPattern.MatchString(address) {
		return "address must be host:port (e.g. relay.example.com:21117)"
	}
	port, _ := parseIntText(address[strings.LastIndexByte(address, ':')+1:])
	if port < 1 || port > 65535 {
		return "invalid port"
	}
	if location := text(body.Get("location"), ""); httpx.JSLength(location) > 80 {
		return "location too long"
	}
	if n, ok := parseInt(body.Get("max_sessions")); ok && (n < 1 || n > 100000) {
		return "max_sessions out of range"
	}
	if n, ok := parseInt(body.Get("max_bandwidth_bps")); ok && (n < 1000000 || n > 1000000000000) {
		return "max_bandwidth_bps out of range"
	}
	return ""
}

// relayFrom builds the stored relay from a body: a new one with an id and
// its time of creation, or the existing one with its members replaced.
// The live numbers are not known to the console and are stored as 0.
func (h *handlers) relayFrom(body middleware.JSONObject, existing *object) (*object, error) {
	out, err := h.fresh(existing)
	if err != nil {
		return nil, err
	}
	out.set("name", text(body.Get("name"), ""))
	out.set("address", text(body.Get("address"), ""))
	out.set("location", text(body.Get("location"), ""))
	out.set("max_sessions", numberOr(body.Get("max_sessions"), 50))
	out.set("max_bandwidth_bps", numberOr(body.Get("max_bandwidth_bps"), 100000000))
	out.set("updated_at", httpx.ISOTime(h.now()))
	for _, key := range []string{"connected_devices", "active_sessions", "bandwidth_bps", "cpu_percent", "memory_percent"} {
		out.set(key, float64(0))
	}
	out.set("status", "unknown")
	return out, nil
}

// fresh is a copy of an existing entry, or a new entry with an id and its
// time of creation.
func (h *handlers) fresh(existing *object) (*object, error) {
	if existing != nil {
		return existing.clone(), nil
	}
	id, err := h.newID()
	if err != nil {
		return nil, err
	}
	out := newObject()
	out.set("id", id)
	out.set("created_at", httpx.ISOTime(h.now()))
	return out, nil
}

// numberOr is the whole number at the start of a body member, or the
// fallback when there is none.
func numberOr(v middleware.Value, fallback float64) float64 {
	if n, ok := parseInt(v); ok {
		return n
	}
	return fallback
}

// find returns the index of the element whose "id" is the text id, -1
// when there is none. Elements that are no objects are skipped.
func find(items []any, id string) int {
	for i, item := range items {
		if member(item, "id") == id {
			return i
		}
	}
	return -1
}

// addressTaken reports whether an element other than skip has the
// address.
func addressTaken(items []any, address string, skip int) bool {
	for i, item := range items {
		if i != skip && member(item, "address") == address {
			return true
		}
	}
	return false
}

// listRelays answers GET /api/panel/scaling/relays: {"data":[...]}.
func (h *handlers) listRelays(w http.ResponseWriter, r *http.Request) {
	relays, err := h.load(r.Context(), keyRelays)
	if err != nil {
		h.log.Error("[Scaling] list relays:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "failed to load relay nodes")
		return
	}
	kit.JSON(w, r, http.StatusOK, dataAnswer{list(relays)})
}

// getRelay answers GET /api/panel/scaling/relays/{nodeId}.
func (h *handlers) getRelay(w http.ResponseWriter, r *http.Request) {
	relays, err := h.load(r.Context(), keyRelays)
	if err != nil {
		h.log.Error("[Scaling] read relay:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "failed to load relay node")
		return
	}
	i := find(relays, r.PathValue("nodeId"))
	if i < 0 {
		kit.FailText(w, r, http.StatusNotFound, "not found")
		return
	}
	kit.JSON(w, r, http.StatusOK, dataAnswer{relays[i]})
}

// createRelay answers POST /api/panel/scaling/relays with the body
// {"name","address","location","max_sessions","max_bandwidth_bps"}:
// 201 and the stored relay. An address can be in the list once, and the
// list holds 100 relays.
func (h *handlers) createRelay(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if problem := validateRelay(body); problem != "" {
		kit.FailText(w, r, http.StatusBadRequest, problem)
		return
	}
	var relay *object
	err := h.change(r.Context(), keyRelays, func(relays []any) (_ []any, err error) {
		if addressTaken(relays, text(body.Get("address"), ""), -1) {
			return nil, refused{http.StatusConflict, "a relay with this address already exists"}
		}
		if len(relays) >= maxRelays {
			return nil, refused{http.StatusBadRequest, "too many relay entries (max 100)"}
		}
		relay, err = h.relayFrom(body, nil)
		return append(relays, relay), err
	})
	if err != nil {
		h.failWrite(w, r, err, "create relay", "failed to save relay node")
		return
	}
	kit.JSON(w, r, http.StatusCreated, dataAnswer{relay})
}

// updateRelay answers PUT /api/panel/scaling/relays/{nodeId} with the
// body of createRelay: the relay with its members replaced. Members the
// stored relay has beyond those stay.
func (h *handlers) updateRelay(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if problem := validateRelay(body); problem != "" {
		kit.FailText(w, r, http.StatusBadRequest, problem)
		return
	}
	var relay *object
	err := h.change(r.Context(), keyRelays, func(relays []any) (_ []any, err error) {
		i := find(relays, r.PathValue("nodeId"))
		if i < 0 {
			return nil, refused{http.StatusNotFound, "not found"}
		}
		if addressTaken(relays, text(body.Get("address"), ""), i) {
			return nil, refused{http.StatusConflict, "another relay already uses this address"}
		}
		existing, _ := relays[i].(*object)
		relay, err = h.relayFrom(body, existing)
		relays[i] = relay
		return relays, err
	})
	if err != nil {
		h.failWrite(w, r, err, "update relay", "failed to update relay node")
		return
	}
	kit.JSON(w, r, http.StatusOK, dataAnswer{relay})
}

// remove answers a DELETE for an entry of a stored list: {"ok":true}, or
// 404 when no entry has the id.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request, key, id, failure string) {
	err := h.change(r.Context(), key, func(items []any) ([]any, error) {
		if find(items, id) < 0 {
			return nil, refused{http.StatusNotFound, "not found"}
		}
		// Every entry with the id goes
		return slices.DeleteFunc(items, func(item any) bool { return member(item, "id") == id }), nil
	})
	if err != nil {
		h.failWrite(w, r, err, "delete from "+key, failure)
		return
	}
	kit.JSON(w, r, http.StatusOK, okAnswer{true})
}

// deleteRelay answers DELETE /api/panel/scaling/relays/{nodeId}.
func (h *handlers) deleteRelay(w http.ResponseWriter, r *http.Request) {
	h.remove(w, r, keyRelays, r.PathValue("nodeId"), "failed to delete relay node")
}

const noTelemetry = "live relay telemetry not yet available"

// knownRelay answers 404 for an id no relay has, and 500 when the relays
// cannot be read; it reports whether the id is a relay's.
func (h *handlers) knownRelay(w http.ResponseWriter, r *http.Request) bool {
	relays, err := h.load(r.Context(), keyRelays)
	if err != nil {
		h.log.Error("[Scaling] read relay:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "failed to load relay node")
		return false
	}
	if find(relays, r.PathValue("nodeId")) < 0 {
		kit.FailText(w, r, http.StatusNotFound, "not found")
		return false
	}
	return true
}

// relayHealth answers GET /api/panel/scaling/relays/{nodeId}/health. The
// console has no live data of relays: the answer is the same for every
// relay.
func (h *handlers) relayHealth(w http.ResponseWriter, r *http.Request) {
	if h.knownRelay(w, r) {
		kit.JSON(w, r, http.StatusOK, noteAnswer{Data: nil, Note: noTelemetry})
	}
}

// relayMetrics answers GET /api/panel/scaling/relays/{nodeId}/metrics
// with an empty list, for every relay.
func (h *handlers) relayMetrics(w http.ResponseWriter, r *http.Request) {
	if h.knownRelay(w, r) {
		kit.JSON(w, r, http.StatusOK, noteAnswer{Data: []any{}, Note: noTelemetry})
	}
}

type capacityData struct {
	RelayCount      int     `json:"relay_count"`
	MaxDevices      int     `json:"max_devices"`
	MaxSessions     float64 `json:"max_sessions"`
	MaxBandwidthBps float64 `json:"max_bandwidth_bps"`
}

// capacity answers GET /api/panel/scaling/capacity: the sums of what the
// relays are configured for, 50 sessions and 100 Mbit/s (in bits per
// second) when they sum to
// nothing, and 500 devices plus 200 for each relay. Entries of the list
// that are no objects are no relays.
func (h *handlers) capacity(w http.ResponseWriter, r *http.Request) {
	relays, err := h.load(r.Context(), keyRelays)
	if err != nil {
		h.log.Error("[Scaling] capacity:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "failed to compute capacity")
		return
	}
	var data capacityData
	for _, relay := range relays {
		if _, isObject := relay.(*object); !isObject {
			continue
		}
		data.RelayCount++
		data.MaxSessions += number(member(relay, "max_sessions"))
		data.MaxBandwidthBps += number(member(relay, "max_bandwidth_bps"))
	}
	data.MaxDevices = 500 + data.RelayCount*200
	if data.MaxSessions == 0 {
		data.MaxSessions = 50
	}
	if data.MaxBandwidthBps == 0 {
		data.MaxBandwidthBps = 100000000
	}
	kit.JSON(w, r, http.StatusOK, dataAnswer{data})
}

// number is a stored number, 0 for anything else.
func number(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}
