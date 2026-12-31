package activity

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// maxSessions is how many sessions of one report are stored.
const maxSessions = 500

type done struct {
	Success bool `json:"success"`
}

// failReport answers what the route's catch block answered.
func (h *handlers) failReport(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("Upload error:", jsbind.Message(err))
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.internal_server_error", nil))
}

// report answers POST activity with the body {device_id?, sessions?,
// idle_seconds?, timestamp?}: the sessions of the report that are objects
// with a start and an end (500 at most) are stored, and the report's
// summary replaces the one of the same device and time. The summary
// counts the stored sessions and adds their durations, each a number or
// text that is one (anything else counts 0). The report's idle_seconds
// are neither stored nor checked: the apps tell the idle time with the
// heartbeat, in minutes and only while they may share it.
//
// The device guards came first: the report is the token's device's, and
// a device the body, the query or X-Device-Id names is that device. A body
// that is no JSON object is 400.
//
// The values of a session are stored as they came, and a session the
// database cannot take fails the report with no session stored.
func (h *handlers) report(w http.ResponseWriter, r *http.Request) {
	device := kit.Device(r).DeviceID
	if middleware.BodyValue(r).Kind() != middleware.KindObject {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_report", nil))
		return
	}
	body := kit.Body(r)
	var stored []middleware.JSONObject
	sessions, _ := body.Get("sessions").Array()
	for _, s := range sessions {
		session, isObject := s.Object()
		if isObject && session.Truthy("started_at") && session.Truthy("ended_at") && len(stored) < maxSessions {
			stored = append(stored, session)
		}
	}
	if len(stored) > 0 {
		if err := insertActivitySessions(r.Context(), h.db, device, stored); err != nil {
			h.failReport(w, r, err)
			return
		}
	}
	total := 0.0
	for _, session := range stored {
		total += seconds(session.Get("duration_secs"))
	}
	err := upsertActivitySummary(r.Context(), h.db, device, summary{
		IdleSeconds:     jsbind.Number(0),
		SessionCount:    jsbind.Number(float64(len(stored))),
		TotalActiveSecs: jsbind.Number(math.Round(total)),
		ReportedAt:      jsbind.Of(body.Get("timestamp")).Or(jsbind.String(httpx.ISOTime(time.Now()))),
	})
	if err != nil {
		h.failReport(w, r, err)
		return
	}
	h.log.Info(fmt.Sprintf("Received %d sessions from %s", len(stored), device))
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// seconds is a duration as a number: a JSON number, or text that is a
// decimal number. Anything else, and a number that is not finite, is 0.
func seconds(v middleware.Value) float64 {
	n, isNumber := v.Float()
	if text, isText := v.Str(); isText {
		var err error
		n, err = strconv.ParseFloat(strings.TrimSpace(text), 64)
		isNumber = err == nil
	}
	if !isNumber {
		return 0
	}
	if math.IsInf(n, 0) || math.IsNaN(n) {
		return 0
	}
	return n
}

// orZero is v ?? 0.
func orZero(v jsbind.Value) jsbind.Value {
	if v.IsUndefined() || v.IsNull() {
		return jsbind.Number(0)
	}
	return v
}
