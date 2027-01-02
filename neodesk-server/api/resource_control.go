package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// Resource control (issue #384): what a device may use. Each device can
// have rules of five kinds (USB storage, optical drives, monitors, disks
// and usage limits), and the server has a default for each kind that a
// device follows where it has no rule of its own. The console's Resource
// control page reads and saves them through these routes, and a device
// fetches its rules through the console's GET /api/nd/resource-policy,
// which calls GET /api/devices/{id}/resources, and reports per kind
// whether it follows them through POST /api/nd/resource-policy/report,
// which calls POST /api/devices/{id}/resources/report.

// resourceKinds are the kinds of rule, in the order they are shown.
var resourceKinds = []string{"usb", "optical", "monitors", "disks", "quotas"}

func (s *Server) resourceControlRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/devices/{id}/resources", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleGetDeviceResources)))
	mux.HandleFunc("POST /api/devices/{id}/resources/{kind}", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleSetDeviceResource)))
	mux.HandleFunc("POST /api/devices/{id}/resources/report", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleDeviceResourceReport)))
	mux.HandleFunc("POST /api/devices/{id}/resources/events", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleDeviceResourceEvents)))
	mux.HandleFunc("DELETE /api/devices/{id}/resources/{kind}", s.requirePermission(auth.PermServerConfig, s.scopedDevice(s.handleDeleteDeviceResource)))
	mux.HandleFunc("GET /api/org/default/resource-policy", s.requirePermission(auth.PermServerConfig, s.handleGetDefaultResources))
	mux.HandleFunc("PUT /api/org/default/resource-policy", s.requirePermission(auth.PermServerConfig, s.handleSetDefaultResources))
	mux.HandleFunc("GET /api/org/default/resource-policy/compliance", s.requirePermission(auth.PermServerConfig, s.handleResourceCompliance))
}

// The rules of each kind, with the values a missing field takes: those
// allow everything. A limit of 0 is no limit.
type usbRule struct {
	StoragePolicy string   `json:"storage_policy"`
	Whitelist     []string `json:"whitelist"`
	AuditLog      bool     `json:"audit_log"`
}

type opticalRule struct {
	Policy   string `json:"policy"`
	AuditLog bool   `json:"audit_log"`
}

type monitorsRule struct {
	MaxCount          int    `json:"max_count"`
	Resolution        string `json:"resolution"`
	BrightnessPercent int    `json:"brightness_percent"`
	PowerSchedule     string `json:"power_schedule"`
}

type disksRule struct {
	Readonly           bool     `json:"readonly"`
	EncryptionRequired bool     `json:"encryption_required"`
	SmartMonitoring    bool     `json:"smart_monitoring"`
	HiddenPartitions   []string `json:"hidden_partitions"`
}

type quotasRule struct {
	CPULimitPercent   int      `json:"cpu_limit_percent"`
	RAMLimitPercent   int      `json:"ram_limit_percent"`
	BandwidthLimitBps int64    `json:"bandwidth_limit_bps"`
	DiskQuotaBytes    int64    `json:"disk_quota_bytes"`
	ProcessWhitelist  []string `json:"process_whitelist"`
}

// The highest usage limits: 100 Gbit/s and 1 PB.
const (
	maxBandwidthLimitBps = 100_000_000_000
	maxDiskQuotaBytes    = 1_000_000_000_000_000
)

// defaultResourceRule is the rule of a kind that allows everything.
func defaultResourceRule(kind string) any {
	switch kind {
	case "usb":
		return &usbRule{StoragePolicy: "allowed", Whitelist: []string{}, AuditLog: true}
	case "optical":
		return &opticalRule{Policy: "allowed", AuditLog: true}
	case "monitors":
		return &monitorsRule{Resolution: "any", BrightnessPercent: 100}
	case "disks":
		return &disksRule{HiddenPartitions: []string{}}
	case "quotas":
		return &quotasRule{CPULimitPercent: 100, RAMLimitPercent: 100, ProcessWhitelist: []string{}}
	}
	return nil
}

const (
	maxResourceBody      = 64 * 1024
	maxResourceListItems = 256
)

var (
	usbDeviceID      = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{4}$`)
	powerScheduleRun = regexp.MustCompile(`^off:([01]\d|2[0-3]):[0-5]\d-([01]\d|2[0-3]):[0-5]\d$`)
	monitorSizes     = []string{"any", "1920x1080", "2560x1440", "3840x2160"}
)

// resourceList trims each entry, drops empty ones and repeats, and
// refuses entries that are too long or hold control characters.
func resourceList(field string, list []string, maxLen int, check func(string) bool) ([]string, error) {
	out := []string{}
	for _, entry := range list {
		entry = strings.TrimSpace(entry)
		if entry == "" || slices.Contains(out, entry) {
			continue
		}
		if len(entry) > maxLen || strings.ContainsFunc(entry, unicode.IsControl) || (check != nil && !check(entry)) {
			return nil, fmt.Errorf("%s: %q is not a valid entry", field, entry)
		}
		out = append(out, entry)
	}
	if len(out) > maxResourceListItems {
		return nil, fmt.Errorf("%s: at most %d entries", field, maxResourceListItems)
	}
	return out, nil
}

func inRange[N int | int64](field string, n, lo, hi N) error {
	if n < lo || n > hi {
		return fmt.Errorf("%s must be from %d to %d", field, lo, hi)
	}
	return nil
}

// checkResourceRule validates a rule and brings it into its stored form.
func checkResourceRule(rule any) error {
	var err error
	switch r := rule.(type) {
	case *usbRule:
		if !slices.Contains([]string{"allowed", "blocked", "whitelist"}, r.StoragePolicy) {
			return errors.New("storage_policy must be allowed, blocked or whitelist")
		}
		for i := range r.Whitelist {
			r.Whitelist[i] = strings.ToLower(r.Whitelist[i])
		}
		r.Whitelist, err = resourceList("whitelist", r.Whitelist, 9, usbDeviceID.MatchString)
	case *opticalRule:
		if !slices.Contains([]string{"allowed", "blocked"}, r.Policy) {
			return errors.New("policy must be allowed or blocked")
		}
	case *monitorsRule:
		if !slices.Contains(monitorSizes, r.Resolution) {
			return errors.New("resolution must be one of " + strings.Join(monitorSizes, ", "))
		}
		// 0 is no limit, as the console shows it
		if r.BrightnessPercent == 0 {
			r.BrightnessPercent = 100
		}
		r.PowerSchedule = strings.TrimSpace(r.PowerSchedule)
		if err := inRange("max_count", r.MaxCount, 0, 16); err != nil {
			return err
		}
		if err := inRange("brightness_percent", r.BrightnessPercent, 1, 100); err != nil {
			return err
		}
		if r.PowerSchedule != "" && !powerScheduleRun.MatchString(r.PowerSchedule) {
			return errors.New("power_schedule must be empty or off:HH:MM-HH:MM")
		}
	case *disksRule:
		r.HiddenPartitions, err = resourceList("hidden_partitions", r.HiddenPartitions, 255, nil)
	case *quotasRule:
		for _, limit := range []*int{&r.CPULimitPercent, &r.RAMLimitPercent} {
			if *limit == 0 {
				*limit = 100
			}
		}
		for _, c := range []struct {
			field  string
			n, max int
		}{
			{"cpu_limit_percent", r.CPULimitPercent, 100}, {"ram_limit_percent", r.RAMLimitPercent, 100},
		} {
			if err := inRange(c.field, c.n, 1, c.max); err != nil {
				return err
			}
		}
		if err := inRange[int64]("bandwidth_limit_bps", r.BandwidthLimitBps, 0, maxBandwidthLimitBps); err != nil {
			return err
		}
		if err := inRange[int64]("disk_quota_bytes", r.DiskQuotaBytes, 0, maxDiskQuotaBytes); err != nil {
			return err
		}
		r.ProcessWhitelist, err = resourceList("process_whitelist", r.ProcessWhitelist, 260, nil)
	}
	return err
}

// parseResourceRule reads a rule of kind from raw JSON: an object with
// only the kind's fields, each of its type. Fields left out take the
// value that allows everything.
func parseResourceRule(kind string, raw []byte) (any, error) {
	rule := defaultResourceRule(kind)
	if rule == nil {
		return nil, fmt.Errorf("unknown kind of rule %q", kind)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s: the rule needs a JSON object", kind)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(rule); err != nil {
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &typeErr):
			return nil, fmt.Errorf("%s: %s has the wrong type", kind, typeErr.Field)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return nil, fmt.Errorf("%s: unknown field %s", kind, strings.TrimPrefix(err.Error(), "json: unknown field "))
		}
		return nil, fmt.Errorf("%s: the rule is not valid JSON", kind)
	}
	if dec.More() {
		return nil, fmt.Errorf("%s: the rule is not valid JSON", kind)
	}
	// The check also makes a list sent as null an empty one
	if err := checkResourceRule(rule); err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	return rule, nil
}

// resourceRuleJSON is the stored form of a checked rule.
func resourceRuleJSON(rule any) string {
	data, _ := json.Marshal(rule)
	return string(data)
}

// restricts reports whether a stored rule limits anything, that is,
// whether it differs from the rule that allows everything.
func restricts(p *db.ResourcePolicy) bool {
	rule, err := parseResourceRule(p.Kind, []byte(p.Settings))
	if err != nil {
		// A rule the server can't read is not one it lets go
		return true
	}
	// The log of what is used limits nothing
	switch r := rule.(type) {
	case *usbRule:
		r.AuditLog = true
	case *opticalRule:
		r.AuditLog = true
	}
	allowAll := defaultResourceRule(p.Kind)
	_ = checkResourceRule(allowAll)
	return resourceRuleJSON(rule) != resourceRuleJSON(allowAll)
}

// samePolicyVersion reports whether the updated_at a device echoed in
// its report names the rules as stored: the same text, or the same
// instant, since the answer gives the stored time as an API time and
// older clients echo the whole-second form they got before.
func samePolicyVersion(echoed, stored string) bool {
	if echoed == stored {
		return true
	}
	a, okA := httpx.ParseStoredTime(echoed)
	b, okB := httpx.ParseStoredTime(stored)
	return okA && okB && a.Equal(b)
}

// resourceRules turns stored rules into kind -> rule object, and the
// latest change among them.
func resourceRules(list []*db.ResourcePolicy) (map[string]json.RawMessage, string) {
	out := map[string]json.RawMessage{}
	latest := ""
	for _, p := range list {
		if !slices.Contains(resourceKinds, p.Kind) || !json.Valid([]byte(p.Settings)) {
			continue
		}
		out[p.Kind] = json.RawMessage(p.Settings)
		if p.UpdatedAt > latest {
			latest = p.UpdatedAt
		}
	}
	return out, latest
}

// effectiveResources are the rules a device follows: its own, and the
// default's for each kind it has none of. sources says which for each
// kind.
func (s *Server) effectiveResources(deviceID string) (rules map[string]json.RawMessage, sources map[string]string, updated string, err error) {
	defaults, err := s.db.ResourcePolicies(db.ResourceScopeDefault, "")
	if err != nil {
		return nil, nil, "", err
	}
	own, err := s.db.ResourcePolicies(db.ResourceScopeDevice, deviceID)
	if err != nil {
		return nil, nil, "", err
	}
	rules, updated = resourceRules(defaults)
	sources = map[string]string{}
	for kind := range rules {
		sources[kind] = "default"
	}
	ownRules, ownUpdated := resourceRules(own)
	for kind, rule := range ownRules {
		rules[kind] = rule
		sources[kind] = "device"
	}
	if ownUpdated > updated {
		updated = ownUpdated
	}
	return rules, sources, updated, nil
}

// resourceDevice is the device of the path, or nil after a 404 for one
// the server doesn't know or deleted.
func (s *Server) resourceDevice(w http.ResponseWriter, r *http.Request) *db.Peer {
	id := strings.TrimSpace(r.PathValue("id"))
	p, err := s.db.GetPeer(id)
	if err != nil {
		writeInternalError(w, err, "load device for resource rules")
		return nil
	}
	if p == nil || p.SoftDeleted {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Device not found"})
		return nil
	}
	return p
}

// policyOrNull is the rules object, or null when there are none.
func policyOrNull(rules map[string]json.RawMessage) any {
	if len(rules) == 0 {
		return nil
	}
	return rules
}

// handleGetDeviceResources answers GET /api/devices/{id}/resources: the
// rules the device follows, {"device_id", "policy", "sources",
// "updated_at"}, with policy null when neither the device nor the
// default has any. 404 for a device the server doesn't know.
func (s *Server) handleGetDeviceResources(w http.ResponseWriter, r *http.Request) {
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	rules, sources, updated, err := s.effectiveResources(p.ID)
	if err != nil {
		writeInternalError(w, err, "load resource rules")
		return
	}
	reports, err := s.currentReports(p.ID, rules, updated)
	if err != nil {
		writeInternalError(w, err, "load resource reports")
		return
	}
	answer := map[string]any{
		"device_id":  p.ID,
		"policy":     policyOrNull(rules),
		"sources":    sources,
		"updated_at": httpx.StoredTime(updated),
	}
	if len(reports) > 0 {
		answer["reports"] = reports
	}
	writeJSON(w, http.StatusOK, answer)
}

// deviceReport is what a device last said about one kind of its rules:
// its state and, where it gave one, why (a rule this system can't
// follow, or one the device refuses because it would lock people out).
type deviceReport struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// currentReports gives the device's reports on the kinds of rules it
// follows now, those it sent for the rules of updated, plus any current
// non-compliant report for an absent kind (e.g. a failed rule removal);
// a report on older rules says nothing about these, as in the compliance
// summary.
func (s *Server) currentReports(deviceID string, rules map[string]json.RawMessage, updated string) (map[string]deviceReport, error) {
	list, err := s.db.ResourcePolicies(db.ResourceScopeReport, deviceID)
	if err != nil {
		return nil, err
	}
	out := map[string]deviceReport{}
	for _, row := range list {
		var rep resourceReport
		if json.Unmarshal([]byte(row.Settings), &rep) != nil {
			continue
		}
		if _, ok := rules[row.Kind]; !ok && rep.State == "compliant" {
			continue
		}
		if samePolicyVersion(rep.PolicyUpdatedAt, updated) {
			out[row.Kind] = deviceReport{State: rep.State, Detail: rep.Detail}
		}
	}
	return out, nil
}

// readResourceBody reads a request body of at most maxResourceBody bytes.
func readResourceBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResourceBody))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "The request body is too large"})
		return nil, false
	}
	return raw, true
}

// handleSetDeviceResource answers POST /api/devices/{id}/resources/{kind}:
// the body is the device's rule of that kind, which replaces the one it
// had. 400 for a body that is no valid rule, 404 for an unknown kind or
// device.
func (s *Server) handleSetDeviceResource(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !slices.Contains(resourceKinds, kind) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown kind of rule"})
		return
	}
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	raw, ok := readResourceBody(w, r)
	if !ok {
		return
	}
	rule, err := parseResourceRule(kind, raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	settings := resourceRuleJSON(rule)
	if err := s.db.SaveResourcePolicy(&db.ResourcePolicy{
		Scope: db.ResourceScopeDevice, ScopeID: p.ID, Kind: kind, Settings: settings,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339), UpdatedBy: actorFromCtx(r),
	}); err != nil {
		writeInternalError(w, err, "save resource rule")
		return
	}
	if _, err := s.db.DeleteResourcePolicy(db.ResourceScopeReport, p.ID, kind); err != nil {
		writeInternalError(w, err, "clear resource report")
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionPeerUpdated, s.eventActor(r), p.ID, map[string]string{
			"action": "resource_policy_updated",
			"kind":   kind,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "device_id": p.ID, "kind": kind, "rule": json.RawMessage(settings)})
}

// handleDeleteDeviceResource answers DELETE
// /api/devices/{id}/resources/{kind}: the device's own rule of that kind
// goes, so the device follows the default's again. Answers the rules the
// device follows afterwards, as the GET does; a device without its own
// rule of the kind is answered the same, with nothing written to the
// audit log.
func (s *Server) handleDeleteDeviceResource(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !slices.Contains(resourceKinds, kind) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown kind of rule"})
		return
	}
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	removed, err := s.db.DeleteResourcePolicy(db.ResourceScopeDevice, p.ID, kind)
	if err != nil {
		writeInternalError(w, err, "remove resource rule")
		return
	}
	if removed {
		if _, err := s.db.DeleteResourcePolicy(db.ResourceScopeReport, p.ID, kind); err != nil {
			writeInternalError(w, err, "clear resource report")
			return
		}
		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionPeerUpdated, s.eventActor(r), p.ID, map[string]string{
				"action": "resource_policy_removed",
				"kind":   kind,
			})
		}
	}
	s.handleGetDeviceResources(w, r)
}

// handleGetDefaultResources answers GET /api/org/default/resource-policy:
// the default rules, {"policy", "updated_at"}, policy null when there are
// none.
func (s *Server) handleGetDefaultResources(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.ResourcePolicies(db.ResourceScopeDefault, "")
	if err != nil {
		writeInternalError(w, err, "load default resource rules")
		return
	}
	rules, updated := resourceRules(list)
	writeJSON(w, http.StatusOK, map[string]any{"policy": policyOrNull(rules), "updated_at": httpx.StoredTime(updated)})
}

// handleSetDefaultResources answers PUT /api/org/default/resource-policy:
// the body is the whole default, an object with a rule per kind; a kind
// left out or null has no default rule afterwards.
func (s *Server) handleSetDefaultResources(w http.ResponseWriter, r *http.Request) {
	raw, ok := readResourceBody(w, r)
	if !ok {
		return
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The request needs a JSON object with a rule per kind"})
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	by := actorFromCtx(r)
	var list []*db.ResourcePolicy
	var kinds []string
	for _, kind := range resourceKinds {
		value, ok := body[kind]
		if !ok || string(bytes.TrimSpace(value)) == "null" {
			continue
		}
		rule, err := parseResourceRule(kind, value)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		list = append(list, &db.ResourcePolicy{Kind: kind, Settings: resourceRuleJSON(rule), UpdatedAt: now, UpdatedBy: by})
		kinds = append(kinds, kind)
	}
	for key := range body {
		if !slices.Contains(resourceKinds, key) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown kind of rule " + key})
			return
		}
	}
	if err := s.db.ReplaceResourcePolicies(db.ResourceScopeDefault, "", list); err != nil {
		writeInternalError(w, err, "save default resource rules")
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionConfigChanged, s.eventActor(r), "resource_policy", map[string]string{
			"action": "default_resource_policy_updated",
			"kinds":  strings.Join(kinds, ","),
		})
	}
	stored, err := s.db.ResourcePolicies(db.ResourceScopeDefault, "")
	if err != nil {
		writeInternalError(w, err, "read default resource rules")
		return
	}
	rules, updated := resourceRules(stored)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "policy": policyOrNull(rules), "updated_at": httpx.StoredTime(updated)})
}

// What a device reports per kind about the rule it follows: it follows
// it, follows part of it, doesn't follow it, or can't on its system.
var resourceReportStates = []string{"compliant", "partial", "noncompliant", "unsupported"}

const maxResourceReportDetail = 200

// resourceReport is one kind of a device's report as stored: the state,
// the device's word on it, and the updated_at of the rules it applied.
type resourceReport struct {
	State           string `json:"state"`
	Detail          string `json:"detail"`
	PolicyUpdatedAt string `json:"policy_updated_at"`
}

// handleDeviceResourceReport answers POST
// /api/devices/{id}/resources/report: what the device says about the
// rules it fetched, {"updated_at": <the answer's updated_at>, "kinds":
// {<kind>: {"state", "detail"}}}. It replaces the device's last report.
// 400 for a body that is no such report, 404 for an unknown device.
func (s *Server) handleDeviceResourceReport(w http.ResponseWriter, r *http.Request) {
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	raw, ok := readResourceBody(w, r)
	if !ok {
		return
	}
	var body struct {
		UpdatedAt string `json:"updated_at"`
		Kinds     map[string]struct {
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The report needs a JSON object with updated_at and kinds"})
		return
	}
	if len(body.UpdatedAt) > 64 || strings.ContainsFunc(body.UpdatedAt, unicode.IsControl) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "updated_at is not valid"})
		return
	}
	for kind := range body.Kinds {
		if !slices.Contains(resourceKinds, kind) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown kind of rule " + kind})
			return
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var list []*db.ResourcePolicy
	for _, kind := range resourceKinds {
		k, ok := body.Kinds[kind]
		if !ok {
			continue
		}
		if !slices.Contains(resourceReportStates, k.State) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": kind + ": state must be one of " + strings.Join(resourceReportStates, ", ")})
			return
		}
		detail := strings.TrimSpace(k.Detail)
		if len([]rune(detail)) > maxResourceReportDetail || strings.ContainsFunc(detail, unicode.IsControl) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": kind + ": detail is not valid"})
			return
		}
		settings, _ := json.Marshal(resourceReport{State: k.State, Detail: detail, PolicyUpdatedAt: body.UpdatedAt})
		list = append(list, &db.ResourcePolicy{Kind: kind, Settings: string(settings), UpdatedAt: now})
	}
	if err := s.db.ReplaceResourcePolicies(db.ResourceScopeReport, p.ID, list); err != nil {
		writeInternalError(w, err, "save resource report")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "device_id": p.ID})
}

// The drives a device logs (#710): at most this many in one request, with
// a label of at most this many characters.
const (
	maxResourceEvents     = 50
	maxResourceEventLabel = 100
)

var resourceEventID = regexp.MustCompile(`^([0-9a-f]{4})?$`)

// resourceEvent is a drive a device reports: a USB drive plugged in
// (kind usb) or a disc put into a disc drive (kind optical), and whether
// its rule let it be used.
type resourceEvent struct {
	Kind      string `json:"kind"`
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
	Label     string `json:"label"`
	Result    string `json:"result"`
	SeenAt    string `json:"seen_at"`
}

// resourceEventLogged reports whether the device's rule of kind logs
// drives: the rule the device follows has its audit_log switch on. A
// device without a rule of the kind logs nothing.
func resourceEventLogged(rules map[string]json.RawMessage, kind string) bool {
	raw, ok := rules[kind]
	if !ok {
		return false
	}
	rule, err := parseResourceRule(kind, raw)
	if err != nil {
		return false
	}
	switch r := rule.(type) {
	case *usbRule:
		return r.AuditLog
	case *opticalRule:
		return r.AuditLog
	}
	return false
}

// handleDeviceResourceEvents answers POST /api/devices/{id}/resources/events:
// {"events": [...]}, the USB drives plugged in and discs put in that the
// device logs, each written to the activity log as usb_storage_plugged_in
// or disc_drive_used. Events of a kind whose rule doesn't log them now
// (the switch went off since) are left out; logged says how many were
// written.
func (s *Server) handleDeviceResourceEvents(w http.ResponseWriter, r *http.Request) {
	p := s.resourceDevice(w, r)
	if p == nil {
		return
	}
	raw, ok := readResourceBody(w, r)
	if !ok {
		return
	}
	var body struct {
		Events []resourceEvent `json:"events"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The body needs a JSON object with events"})
		return
	}
	if len(body.Events) > maxResourceEvents {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("At most %d events at once", maxResourceEvents)})
		return
	}
	for i, e := range body.Events {
		e.Label = strings.TrimSpace(e.Label)
		switch {
		case e.Kind != "usb" && e.Kind != "optical":
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kind must be usb or optical"})
			return
		case e.Result != "allowed" && e.Result != "blocked":
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "result must be allowed or blocked"})
			return
		case !resourceEventID.MatchString(e.VendorID) || !resourceEventID.MatchString(e.ProductID):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "vendor_id and product_id must be 4 hex digits or empty"})
			return
		case len([]rune(e.Label)) > maxResourceEventLabel || strings.ContainsFunc(e.Label, unicode.IsControl):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "label is not valid"})
			return
		}
		if _, ok := httpx.ParseStoredTime(e.SeenAt); !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "seen_at must be a time"})
			return
		}
		body.Events[i] = e
	}
	rules, _, _, err := s.effectiveResources(p.ID)
	if err != nil {
		writeInternalError(w, err, "load resource rules")
		return
	}
	logged := 0
	for _, e := range body.Events {
		if !resourceEventLogged(rules, e.Kind) {
			continue
		}
		details := map[string]string{"result": e.Result, "seen_at": e.SeenAt}
		for key, value := range map[string]string{"vendor_id": e.VendorID, "product_id": e.ProductID, "label": e.Label} {
			if value != "" {
				details[key] = value
			}
		}
		action := audit.ActionUSBStoragePluggedIn
		if e.Kind == "optical" {
			action = audit.ActionDiscDriveUsed
		}
		if s.auditLog != nil {
			s.auditLog.Log(action, p.ID, p.ID, details)
		}
		logged++
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "device_id": p.ID, "logged": logged})
}

type resourceCategory struct {
	Enforced int `json:"enforced"`
	Total    int `json:"total"`
}

// handleResourceCompliance answers GET
// /api/org/default/resource-policy/compliance: of the devices the caller
// sees, how many have a rule that limits something (with_policy) and how
// many none (no_policy), and per kind how many have such a rule
// (enforced) of how many (total). Of the devices with such rules,
// compliant follow every one of them by their last report, non_compliant
// break at least one (they follow it in part, not at all, or can't on
// their system), and unreported have not reported on the rules they
// follow now; compliance_percent is compliant in percent of with_policy.
// devices holds, per device with a report on the rules it follows now,
// the state of each kind that limits something.
func (s *Server) handleResourceCompliance(w http.ResponseWriter, r *http.Request) {
	peers, err := s.db.ListPeers(false)
	if err != nil {
		writeInternalError(w, err, "list devices for resource compliance")
		return
	}
	peers, err = s.visiblePeers(r, peers)
	if err != nil {
		writeInternalError(w, err, "device scope for resource compliance")
		return
	}
	all, err := s.db.ListResourcePolicies()
	if err != nil {
		writeInternalError(w, err, "list resource rules")
		return
	}
	defaults := map[string]bool{}
	var defaultRows []*db.ResourcePolicy
	own := map[string]map[string]bool{}
	ownRows := map[string][]*db.ResourcePolicy{}
	reports := map[string]map[string]resourceReport{}
	for _, p := range all {
		switch p.Scope {
		case db.ResourceScopeDefault:
			defaults[p.Kind] = restricts(p)
			defaultRows = append(defaultRows, p)
		case db.ResourceScopeDevice:
			if own[p.ScopeID] == nil {
				own[p.ScopeID] = map[string]bool{}
			}
			own[p.ScopeID][p.Kind] = restricts(p)
			ownRows[p.ScopeID] = append(ownRows[p.ScopeID], p)
		case db.ResourceScopeReport:
			var rep resourceReport
			if json.Unmarshal([]byte(p.Settings), &rep) != nil {
				continue
			}
			if reports[p.ScopeID] == nil {
				reports[p.ScopeID] = map[string]resourceReport{}
			}
			reports[p.ScopeID][p.Kind] = rep
		}
	}
	_, defaultsUpdated := resourceRules(defaultRows)
	categories := map[string]*resourceCategory{}
	for _, kind := range resourceKinds {
		categories[kind] = &resourceCategory{Total: len(peers)}
	}
	withPolicy, compliant, nonCompliant := 0, 0, 0
	devices := map[string]map[string]string{}
	for _, p := range peers {
		// The updated_at the device got with its rules
		// (effectiveResources): a report on older rules says nothing
		// about the ones it follows now
		updated := defaultsUpdated
		if _, ownUpdated := resourceRules(ownRows[p.ID]); ownUpdated > updated {
			updated = ownUpdated
		}
		limited, unreported, broken := false, false, false
		states := map[string]string{}
		for _, kind := range resourceKinds {
			on, ok := own[p.ID][kind]
			hasRule := ok
			if !ok {
				on, hasRule = defaults[kind]
			}
			if !on {
				if !hasRule {
					if rep, hasRep := reports[p.ID][kind]; hasRep && rep.State != "compliant" && samePolicyVersion(rep.PolicyUpdatedAt, updated) {
						states[kind] = rep.State
						broken = true
					}
				}
				continue
			}
			categories[kind].Enforced++
			limited = true
			rep, ok := reports[p.ID][kind]
			if !ok || !samePolicyVersion(rep.PolicyUpdatedAt, updated) {
				unreported = true
				continue
			}
			states[kind] = rep.State
			if rep.State != "compliant" {
				broken = true
			}
		}
		if !limited && !broken {
			continue
		}
		withPolicy++
		if len(states) > 0 {
			devices[p.ID] = states
		}
		switch {
		case broken:
			nonCompliant++
		case !unreported:
			compliant++
		}
	}
	rate := 0
	if withPolicy > 0 {
		rate = (compliant*100 + withPolicy/2) / withPolicy
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total_devices":      len(peers),
		"with_policy":        withPolicy,
		"no_policy":          len(peers) - withPolicy,
		"compliant":          compliant,
		"non_compliant":      nonCompliant,
		"unreported":         withPolicy - compliant - nonCompliant,
		"compliance_percent": rate,
		"categories":         categories,
		"devices":            devices,
	})
}
