package rustdeskapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// POST /api/devices/{guid}/assign is the server API's route of the same
// address (api/strategy_assign_handlers.go, handleProDeviceAssign), for a
// console whose client API answers from its own routes
// (RUSTDESK_API_PROXY=false). The app's --assign and RustDesk Pro scripts
// post {"type": ..., "value": ...} to it with the device's ID or GUID.

// maxAssignNote is the server API's limit for a note set this way, in
// characters.
const maxAssignNote = 1024

// requirePanelAdmin is the server API's requirePanelAdmin: super admins,
// the legacy admin and global admins; a server admin is refused, as on
// the server API.
func requirePanelAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := authUser(r); u != nil {
			switch u.role() {
			case "super_admin", "admin", "global_admin":
				next.ServeHTTP(w, r)
				return
			}
		}
		kit.FailText(w, r, http.StatusForbidden, "Insufficient permissions")
	})
}

// assignDevice sets a device's strategy (type strategy_name: a strategy's
// GUID or name, empty to take it away) or its note (type note). The
// answers and their texts are the server API's.
func (h *handlers) assignDevice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ref := pathGUID(r)
	if ref == "" {
		kit.FailText(w, r, http.StatusBadRequest, "guid is required")
		return
	}
	body := kit.Body(r)
	kind, _ := member(body, "type").(string)
	value, _ := member(body, "value").(string)
	kind, value = strings.TrimSpace(kind), strings.TrimSpace(value)

	peerKey, err := h.store.resolvePeerAssignmentKey(ctx, ref)
	if err != nil {
		var own assignError
		if !errors.As(err, &own) {
			h.log.Error("[API:DEVICES] Assign error:", jsbind.Message(err))
		}
		kit.FailText(w, r, http.StatusNotFound, "device not found")
		return
	}

	switch kind {
	case "strategy_name":
		strategyGUID := ""
		if value != "" {
			var ok bool
			if strategyGUID, ok = h.strategyNamed(w, r, value); !ok {
				return
			}
		}
		if err := h.store.assignStrategy(ctx, strategyGUID, strategyTargets{peers: []string{peerKey}}); err != nil {
			h.log.Error("[API:DEVICES] Assign error:", jsbind.Message(err))
			kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
			return
		}
		h.logAssignment(r, value, []string{ref}, nil)
	case "note":
		ids, err := h.store.assignedPeerIDs(ctx, []string{peerKey})
		if err != nil {
			h.log.Error("[API:DEVICES] Assign error:", err.Error())
			kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
			return
		}
		id, found := ids[peerKey]
		if !found {
			kit.FailText(w, r, http.StatusNotFound, "device not found")
			return
		}
		if runes := []rune(value); len(runes) > maxAssignNote {
			value = string(runes[:maxAssignNote])
		}
		result := h.d.Backend.UpdateDevice(ctx, id, goapi.NewObject("note", value))
		if changes, _ := result.Get("changes").(float64); changes == 0 {
			h.log.Error("[API:DEVICES] Assign error:", jsbind.Message(errors.New(strOr(or(result.Get("error"), "")))))
			kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
			return
		}
	default:
		kit.FailText(w, r, http.StatusBadRequest, "unsupported assign type")
		return
	}
	kit.JSON(w, r, http.StatusOK, statusAnswer{Status: "ok"})
}

// strategyNamed finds the strategy a value names: its GUID when the value
// has the form of one and a strategy has it, else the first strategy of
// that name. It answers 400 "strategy not found" when none matches.
func (h *handlers) strategyNamed(w http.ResponseWriter, r *http.Request, value string) (string, bool) {
	ctx := r.Context()
	if len(value) == 36 && strings.Count(value, "-") == 4 {
		row, err := h.store.strategyByGUID(ctx, value)
		if err != nil {
			h.log.Error("[API:DEVICES] Assign error:", jsbind.Message(err))
			kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
			return "", false
		}
		if row != nil {
			return strOr(or(col(row, "guid"), "")), true
		}
	}
	rows, err := h.store.allStrategies(ctx)
	if err != nil {
		h.log.Error("[API:DEVICES] Assign error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
		return "", false
	}
	for _, row := range rows {
		if name, _ := col(row, "name").(string); name == value {
			return strOr(or(col(row, "guid"), "")), true
		}
	}
	kit.FailText(w, r, http.StatusBadRequest, "strategy not found")
	return "", false
}
