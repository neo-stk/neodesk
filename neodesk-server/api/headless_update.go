package api

import (
	"bytes"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"unicode"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The update of a device without a desktop (#1340). NeoDesk Headless says in
// its heartbeat how its own update stands (the client's
// updater/headless/trial.rs, State). It counts only inside the signed
// envelope and only from NeoDesk Headless, and it only informs: the console
// shows it, the server decides nothing by it.

// headlessUpdateKind is the snapshot that holds the last report. Only the
// server writes it (saveDeviceSnapshot).
const headlessUpdateKind = "headless_update"

const (
	headlessUpdateIdle = "idle"
	// headlessReasonMax is how much of a reason is kept, in characters.
	headlessReasonMax = 300
	// headlessVersionMax is the longest version kept.
	headlessVersionMax = 64
)

// headlessUpdateStates are the states the client reports. Another one isn't
// stored: the console would have no words for it.
var headlessUpdateStates = []string{headlessUpdateIdle, "waiting", "updating", "rolled_back", "failed", "cannot_update"}

type headlessUpdateReport struct {
	State string `json:"state"`
	// Version is the one the update is about, "" when the device names none.
	Version string `json:"version"`
	// Reason is the device's own explanation, in English.
	Reason string `json:"reason"`
}

// headlessUpdateView is the report with the time it was first heard.
type headlessUpdateView struct {
	headlessUpdateReport
	Since httpx.Time `json:"since"`
}

// headlessUpdateOf reads a report as it is kept, false for one that isn't one.
func headlessUpdateOf(raw json.RawMessage) (headlessUpdateReport, bool) {
	var report headlessUpdateReport
	if len(raw) == 0 || json.Unmarshal(raw, &report) != nil || !slices.Contains(headlessUpdateStates, report.State) {
		return headlessUpdateReport{}, false
	}
	report.Version = plainLine(report.Version, headlessVersionMax)
	report.Reason = plainLine(report.Reason, headlessReasonMax)
	return report, true
}

// plainLine is text on one line without control characters, cut to limit
// characters.
func plainLine(text string, limit int) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit])
	}
	return text
}

// noteHeadlessUpdate keeps the report of a verified heartbeat. The same
// report again changes nothing, so its time stays that of the first one.
func (s *Server) noteHeadlessUpdate(deviceID, productSKU string, raw json.RawMessage) {
	if productSKU != headlessSKU {
		return
	}
	report, ok := headlessUpdateOf(raw)
	if !ok {
		return
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return
	}
	kept, err := s.db.GetTelemetrySnapshot(deviceID, headlessUpdateKind)
	if err != nil {
		log.Printf("[api] update state of %s: %v", deviceID, err)
		return
	}
	if kept != nil && bytes.Equal([]byte(kept.Payload), payload) {
		return
	}
	s.saveTelemetrySnapshot(deviceID, headlessUpdateKind, "", "ok", "", payload)
}

// headlessUpdateStateOf is what the console shows of a device's update, nil
// for a device that isn't NeoDesk Headless or never reported one.
func (s *Server) headlessUpdateStateOf(deviceID string) (*headlessUpdateView, error) {
	if s.verifiedIdentity(deviceID).ProductSKU != headlessSKU {
		return nil, nil
	}
	kept, err := s.db.GetTelemetrySnapshot(deviceID, headlessUpdateKind)
	if err != nil || kept == nil {
		return nil, err
	}
	report, ok := headlessUpdateOf(json.RawMessage(kept.Payload))
	if !ok {
		return nil, nil
	}
	return &headlessUpdateView{headlessUpdateReport: report, Since: kept.CollectedAt}, nil
}
