package wazuh

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

func (h *handlers) eventTarget(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	target, err := s.EventTarget(r.Context(), c.ID)
	if !h.refused(w, r, err) {
		kit.OK(w, r, target)
	}
}

func (h *handlers) updateEvents(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in core.EventInput
	if !h.body(w, r, &in) {
		return
	}
	if in.Mode != nil && *in.Mode == core.ModeAPI && core.OneGroup(c) {
		x, ok := h.reach(w, r)
		if !ok {
			return
		}
		if !x.ServerWide() {
			kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_event_mode_server_only", nil), "event_mode_server_only")
			return
		}
	}
	target, changed, err := s.UpdateEventTarget(r.Context(), c, in)
	if h.refused(w, r, err) {
		return
	}
	if changed {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_events_changed", core.Label(c)+" ("+target.Mode+", enabled="+strconv.FormatBool(target.Enabled)+")")
	}
	kit.OK(w, r, target)
}

func (h *handlers) eventDeliveries(w http.ResponseWriter, r *http.Request) {
	_, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := h.d.Integrations.Deliveries(r.Context(), c.ID, limit)
	if !h.refused(w, r, err) {
		kit.OK(w, r, map[string]any{"deliveries": ds})
	}
}

func (h *handlers) eventDelivery(w http.ResponseWriter, r *http.Request) {
	_, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	d, ev, err := h.d.Integrations.Delivery(r.Context(), r.PathValue("deliveryId"))
	if errors.Is(err, integrations.ErrNotFound) || (err == nil && (d.Sink != core.EventSinkName || d.TargetID != c.ID)) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.delivery_not_found", nil))
		return
	}
	if !h.refused(w, r, err) {
		if c.Scope == core.ScopeOrganization {
			ev = ev.ForOrganization(c.OrgID)
		}
		kit.OK(w, r, map[string]any{"delivery": d, "event": ev})
	}
}

func (h *handlers) testEvents(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	result, err := s.StartEventTest(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_events_tested", core.Label(c)+" ("+result.State+", "+result.Stage+")")
	kit.OK(w, r, result)
}
