package settings

import (
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/detections"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// detectionsAnswer are the thresholds of the security detections.
type detectionsAnswer struct {
	detections.Settings
	Defaults   detections.Settings `json:"defaults"`
	MaxMinutes int                 `json:"max_minutes"`
	MaxDevices int                 `json:"max_devices"`
}

func detectionsOf(s detections.Settings) detectionsAnswer {
	return detectionsAnswer{Settings: s, Defaults: detections.Defaults, MaxMinutes: detections.MaxMinutes, MaxDevices: detections.MaxDevices}
}

// getDetections answers GET /api/settings/security/detections.
func (g *general) getDetections(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, detectionsOf(detections.SettingsOf(r.Context(), g.d.Store)))
}

// setDetections answers PUT /api/settings/security/detections with the
// thresholds to change; the others stay.
func (g *general) setDetections(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	before := detections.SettingsOf(r.Context(), g.d.Store)
	next := before
	invalid := func(field string) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.detection_threshold_range", i18n.Vars{{Name: "field", Value: field}}), "invalid_threshold")
	}
	for _, f := range []struct {
		name     string
		to       *int
		min, max float64
	}{
		{"raised_role_minutes", &next.RoleMinutes, 0, detections.MaxMinutes},
		{"sweep_device_count", &next.SweepDevices, 0, detections.MaxDevices},
		{"sweep_minutes", &next.SweepMinutes, 1, detections.MaxMinutes},
		{"first_fleet_task_device_count", &next.FleetDevices, 0, detections.MaxDevices},
	} {
		given := jsreq.Prop(body, f.name)
		if given == nil {
			continue
		}
		n, ok := wholeNumber(given)
		if !ok || n < f.min || n > f.max {
			invalid(f.name)
			return
		}
		*f.to = int(n)
	}
	if given := jsreq.Prop(body, "audit_chain"); given != nil {
		on, ok := given.(bool)
		if !ok {
			invalid("audit_chain")
			return
		}
		next.AuditChain = on
	}
	if next != before {
		if err := detections.Save(r.Context(), g.d.Store, next); err != nil {
			g.serverError(w, r, "Set security detections error", err)
			return
		}
		if err := g.d.LogAction(r, "security_detections_changed", "Security detections were "+detectionsText(before)+", now "+detectionsText(next)); err != nil {
			g.serverError(w, r, "Set security detections error", err)
			return
		}
	}
	kit.OK(w, r, detectionsOf(next))
}

// detectionsText are the thresholds for the audit log.
func detectionsText(s detections.Settings) string {
	return "raised role " + strconv.Itoa(s.RoleMinutes) + " min, sweep " + strconv.Itoa(s.SweepDevices) + " devices in " + strconv.Itoa(s.SweepMinutes) +
		" min, first fleet task " + strconv.Itoa(s.FleetDevices) + " devices, audit chain " + map[bool]string{true: "on", false: "off"}[s.AuditChain]
}
