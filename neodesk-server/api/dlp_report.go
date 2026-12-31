package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// What the devices say about the Data protection rules (#1464): per type of
// rule (usb, file_transfer, ...) whether the device applies it, else why not,
// and since when. A device reports through the console's POST
// /api/nd/dlp-policies/report, which calls POST /api/devices/{id}/dlp-report,
// and the console reads the reports of all devices with GET /api/dlp-reports.
// The rules themselves are the console's (console/routes/dataguard).

func (s *Server) dlpReportRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/devices/{id}/dlp-report", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleDeviceDLPReport)))
	mux.HandleFunc("GET /api/dlp-reports", s.requirePermission(auth.PermDeviceView, s.handleDLPReports))
}

const (
	maxDLPReportType   = 100
	maxDLPReportReason = 200
)

// dlpReport is one type of a device's report as stored: whether the device
// applies the rules of that type, why not, and since when it says so.
type dlpReport struct {
	Supported bool `json:"supported"`
	// Partial is set when the device applies this type's rules but not out of
	// the person's reach (an app that isn't installed as a service): they hold,
	// but a local administrator could remove them. The page shows it as "part".
	Partial bool   `json:"partial"`
	Reason  string `json:"reason"`
	Since   string `json:"since"`
}

// handleDeviceDLPReport answers POST /api/devices/{id}/dlp-report with the
// body {"types": [{"policy_type", "supported", "reason"}]}. It replaces the
// device's last report; a type keeps its since while supported stays the same.
// A device sends an entry per rule, so a type can come more than once: it
// counts as applied when every rule of it is. 400 for a body that is no such
// report, 404 for an unknown device.
func (s *Server) handleDeviceDLPReport(w http.ResponseWriter, r *http.Request) {
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	raw, ok := readResourceBody(w, r)
	if !ok {
		return
	}
	refuse := func(message string) { writeJSON(w, http.StatusBadRequest, map[string]string{"error": message}) }
	var body struct {
		Types *[]struct {
			PolicyType *string `json:"policy_type"`
			Supported  *bool   `json:"supported"`
			Partial    *bool   `json:"partial"`
			Reason     string  `json:"reason"`
		} `json:"types"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Types == nil {
		refuse("The report needs a JSON object with a list of types")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	reported := map[string]dlpReport{}
	for _, t := range *body.Types {
		if t.PolicyType == nil || len([]rune(*t.PolicyType)) > maxDLPReportType || strings.ContainsFunc(*t.PolicyType, unicode.IsControl) {
			refuse("policy_type is not valid")
			return
		}
		if t.Supported == nil {
			refuse(*t.PolicyType + ": supported must be true or false")
			return
		}
		reason := strings.TrimSpace(t.Reason)
		if len([]rune(reason)) > maxDLPReportReason || strings.ContainsFunc(reason, unicode.IsControl) {
			refuse(*t.PolicyType + ": reason is not valid")
			return
		}
		partial := t.Partial != nil && *t.Partial
		cur, twice := reported[*t.PolicyType]
		if !twice {
			reported[*t.PolicyType] = dlpReport{
				Supported: *t.Supported,
				Partial:   *t.Supported && partial,
				Reason:    reason,
				Since:     now,
			}
			continue
		}
		// A type applies only when every rule of it does (supported is an AND); a
		// downgrade to unsupported takes its reason. It applies only in part when
		// any applied rule is partial (an OR among the supported ones).
		if cur.Supported && !*t.Supported {
			cur.Supported, cur.Partial, cur.Reason = false, false, reason
		} else if cur.Supported && *t.Supported && partial && !cur.Partial {
			cur.Partial, cur.Reason = true, reason
		}
		reported[*t.PolicyType] = cur
	}
	last, err := s.db.ResourcePolicies(db.ResourceScopeDLPReport, p.ID)
	if err != nil {
		writeInternalError(w, err, "load data protection report")
		return
	}
	for _, row := range last {
		var before dlpReport
		if t, ok := reported[row.Kind]; ok && json.Unmarshal([]byte(row.Settings), &before) == nil && before.Supported == t.Supported && before.Partial == t.Partial && before.Since != "" {
			t.Since = before.Since
			reported[row.Kind] = t
		}
	}
	list := make([]*db.ResourcePolicy, 0, len(reported))
	for policyType, t := range reported {
		settings, _ := json.Marshal(t)
		list = append(list, &db.ResourcePolicy{Kind: policyType, Settings: string(settings), UpdatedAt: now})
	}
	if err := s.db.ReplaceResourcePolicies(db.ResourceScopeDLPReport, p.ID, list); err != nil {
		writeInternalError(w, err, "save data protection report")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "device_id": p.ID})
}

// dlpReportType and dlpDeviceReport are a device's report as it is read.
type dlpReportType struct {
	PolicyType string `json:"policy_type"`
	dlpReport
}

type dlpDeviceReport struct {
	DeviceID string          `json:"device_id"`
	Hostname string          `json:"hostname"`
	Types    []dlpReportType `json:"types"`
	// UpdatedAt is when the device last reported
	UpdatedAt string `json:"updated_at"`
}

// handleDLPReports answers GET /api/dlp-reports: {"devices": [...]}, by ID,
// the last report of each device the caller sees. A device without rules, or
// with an app that doesn't report, is not in it.
func (s *Server) handleDLPReports(w http.ResponseWriter, r *http.Request) {
	peers, err := s.db.ListPeers(false)
	if err != nil {
		writeInternalError(w, err, "list devices for data protection reports")
		return
	}
	if peers, err = s.visiblePeers(r, peers); err != nil {
		writeInternalError(w, err, "device scope for data protection reports")
		return
	}
	all, err := s.db.ListResourcePolicies()
	if err != nil {
		writeInternalError(w, err, "list data protection reports")
		return
	}
	types, updated := map[string][]dlpReportType{}, map[string]string{}
	for _, row := range all {
		t := dlpReportType{PolicyType: row.Kind}
		if row.Scope != db.ResourceScopeDLPReport || json.Unmarshal([]byte(row.Settings), &t.dlpReport) != nil {
			continue
		}
		types[row.ScopeID] = append(types[row.ScopeID], t)
		updated[row.ScopeID] = row.UpdatedAt
	}
	devices := []dlpDeviceReport{}
	for _, p := range peers {
		if list := types[p.ID]; len(list) > 0 {
			devices = append(devices, dlpDeviceReport{DeviceID: p.ID, Hostname: p.Hostname, Types: list, UpdatedAt: updated[p.ID]})
		}
	}
	slices.SortFunc(devices, func(a, b dlpDeviceReport) int { return strings.Compare(a.DeviceID, b.DeviceID) })
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}
