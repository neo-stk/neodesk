package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/neo-stk/neodesk/neodesk-server/billing"
	"github.com/neo-stk/neodesk/neodesk-server/clientaudit"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/exportfile"
	"github.com/neo-stk/neodesk/neodesk-server/money"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// SetBillingService attaches the billing engine.
func (s *Server) SetBillingService(b *billing.Service) {
	s.billing = b
}

// GET /api/billing/packages
func (s *Server) handleListBillingPackages(w http.ResponseWriter, r *http.Request) {
	pkgs, err := s.db.ListBillingPackages()
	if err != nil {
		writeInternalError(w, err, "ListBillingPackages")
		return
	}
	pkgs = nonNil(pkgs)
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

// billingBodyLimit is the longest body the billing routes read: 1,048,576
// bytes, a cap no text names (a longer body is refused as invalid JSON).
const billingBodyLimit = 1 << 20

// POST /api/billing/packages
func (s *Server) handleCreateBillingPackage(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, billingBodyLimit))
	var body db.BillingPackage
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !moneyFieldsValid(w, raw) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	if body.ID == "" {
		body.ID = uuid.New().String()
	}
	if body.Currency == "" {
		body.Currency = s.defaultCurrency()
	}
	if !packageMoneyValid(w, &body) {
		return
	}
	if body.RoundingMinutes <= 0 {
		body.RoundingMinutes = s.defaultRounding()
	}
	if !s.packageRulesValid(w, body.Rules) {
		return
	}
	if err := s.db.CreateBillingPackage(&body); err != nil {
		writeInternalError(w, err, "CreateBillingPackage")
		return
	}
	writeJSON(w, http.StatusCreated, body)
}

// PUT /api/billing/packages/{id}
func (s *Server) handleUpdateBillingPackage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw, err := io.ReadAll(io.LimitReader(r.Body, billingBodyLimit))
	var body db.BillingPackage
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.ID = id
	if !moneyFieldsValid(w, raw) {
		return
	}
	old, _ := s.db.GetBillingPackage(id)
	// A body without "rules" keeps the package's rules
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) == nil && old != nil {
		if _, named := keys["rules"]; !named {
			body.Rules = old.Rules
		}
	}
	// A body without a currency keeps the package's
	if body.Currency == "" && old != nil {
		body.Currency = old.Currency
	}
	if body.Currency == "" {
		body.Currency = s.defaultCurrency()
	}
	if !packageMoneyValid(w, &body) {
		return
	}
	// The rates of the package's contracts and the amounts of their
	// sessions are in its currency
	if old != nil && body.Currency != old.Currency {
		if n, err := s.db.CountBillingContractsByPackage(id); err == nil && n > 0 {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "package has assignments: its currency cannot change"})
			return
		}
	}
	if !s.packageRulesValid(w, body.Rules) {
		return
	}
	if err := s.db.UpdateBillingPackage(&body); err != nil {
		writeInternalError(w, err, "UpdateBillingPackage")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// DELETE /api/billing/packages/{id}
func (s *Server) handleDeleteBillingPackage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if n, err := s.db.CountBillingContractsByPackage(id); err == nil && n > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "package has active assignments"})
		return
	}
	if err := s.db.DeleteBillingPackage(id); err != nil {
		writeInternalError(w, err, "DeleteBillingPackage")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// GET /api/billing/contracts?target_type=&target_key=&org_id=&status=
func (s *Server) handleListBillingContracts(w http.ResponseWriter, r *http.Request) {
	filter := db.BillingContractFilter{
		TargetType: r.URL.Query().Get("target_type"),
		TargetKey:  r.URL.Query().Get("target_key"),
		OrgID:      r.URL.Query().Get("org_id"),
		Status:     r.URL.Query().Get("status"),
	}
	contracts, err := s.db.ListBillingContracts(filter)
	if err != nil {
		writeInternalError(w, err, "ListBillingContracts")
		return
	}
	if contracts, err = s.visibleContracts(r, contracts); err != nil {
		writeInternalError(w, err, "contract scope")
		return
	}
	contracts = nonNil(contracts)
	for _, c := range contracts {
		c.FillLegacyOrgFields()
	}
	writeJSON(w, http.StatusOK, map[string]any{"contracts": contracts})
}

// POST /api/billing/contracts
func (s *Server) handleCreateBillingContract(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, billingBodyLimit))
	var body db.BillingContract
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !moneyFieldsValid(w, raw) {
		return
	}
	if err := billing.NormalizeContractTarget(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.PackageID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "package_id required"})
		return
	}
	if body.ID == "" {
		body.ID = uuid.New().String()
	}
	if body.Status == "" {
		body.Status = billing.ContractActive
	}
	pkg, err := s.db.GetBillingPackage(body.PackageID)
	if err != nil || pkg == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "package not found"})
		return
	}
	// A contract bills in its package's currency
	if code, _ := money.Normalize(body.Currency); code != "" && code != pkg.Currency {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "currency comes from the package: " + pkg.Currency})
		return
	}
	body.Currency = pkg.Currency
	if !contractRatesValid(w, body.HourlyRateMinor, body.OverageRateMinor) {
		return
	}
	if body.RemainingMinutes == 0 {
		body.RemainingMinutes = pkg.IncludedMinutes
	}
	if existing, _ := s.db.GetActiveBillingContract(body.TargetType, body.TargetKey); existing != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "assignment already exists for this target"})
		return
	}
	if err := s.db.CreateBillingContract(&body); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "assignment already exists for this target"})
			return
		}
		writeInternalError(w, err, "CreateBillingContract")
		return
	}
	body.FillLegacyOrgFields()
	writeJSON(w, http.StatusCreated, body)
}

// PUT /api/billing/contracts/{id}
func (s *Server) handleUpdateBillingContract(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.db.GetBillingContract(id)
	if err != nil {
		writeInternalError(w, err, "GetBillingContract")
		return
	}
	if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "contract not found"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, billingBodyLimit))
	var patch map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(raw, &patch)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !moneyFieldsValid(w, raw) {
		return
	}
	if raw, ok := patch["status"]; ok {
		var status string
		if err := json.Unmarshal(raw, &status); err == nil && status != "" {
			existing.Status = status
		}
	}
	pool := false
	if raw, ok := patch["remaining_minutes"]; ok {
		var mins int
		if err := json.Unmarshal(raw, &mins); err == nil {
			existing.RemainingMinutes, pool = mins, true
		}
	}
	if raw, ok := patch["overage_rate_minor"]; ok {
		var rate *int64
		if err := json.Unmarshal(raw, &rate); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "overage_rate_minor must be an integer or null"})
			return
		}
		existing.OverageRateMinor = rate
	}
	if raw, ok := patch["hourly_rate_minor"]; ok {
		var rate int64
		if err := json.Unmarshal(raw, &rate); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hourly_rate_minor must be an integer"})
			return
		}
		existing.HourlyRateMinor = rate
	}
	if !contractRatesValid(w, existing.HourlyRateMinor, existing.OverageRateMinor) {
		return
	}
	// A contract bills in its package's currency
	if raw, ok := patch["currency"]; ok {
		var cur string
		if err := json.Unmarshal(raw, &cur); err != nil || strings.ToUpper(strings.TrimSpace(cur)) != existing.Currency {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "currency comes from the package: " + existing.Currency})
			return
		}
	}
	if raw, ok := patch["valid_from"]; ok {
		var t *time.Time
		if err := json.Unmarshal(raw, &t); err == nil {
			existing.ValidFrom = httpx.TimePtr(t)
		}
	}
	if raw, ok := patch["valid_until"]; ok {
		var t *time.Time
		if err := json.Unmarshal(raw, &t); err == nil {
			existing.ValidUntil = httpx.TimePtr(t)
		}
	}
	if err := s.db.UpdateBillingContract(existing, pool); err != nil {
		writeInternalError(w, err, "UpdateBillingContract")
		return
	}
	existing.FillLegacyOrgFields()
	writeJSON(w, http.StatusOK, existing)
}

// DELETE /api/billing/contracts/{id}
func (s *Server) handleDeleteBillingContract(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.db.DeleteBillingContract(id); err != nil {
		writeInternalError(w, err, "DeleteBillingContract")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// GET /api/billing/stats
func (s *Server) handleBillingStats(w http.ResponseWriter, r *http.Request) {
	expiring, _ := s.db.CountBillingContractsExpiringWithin(30)
	active := 0
	if s.billing != nil {
		active = s.billing.ActiveSessionCount()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_sessions":        active,
		"contracts_expiring_30d": expiring,
	})
}

// billingSessionFilter reads what narrows the sessions of a list or an
// export: an organization, a status, and a text in the device's ID or name.
func billingSessionFilter(r *http.Request) db.BillingSessionFilter {
	q := r.URL.Query()
	return db.BillingSessionFilter{OrgID: q.Get("org_id"), Status: q.Get("status"), Device: strings.TrimSpace(q.Get("device"))}
}

// GET /api/billing/sessions?org_id=&status=&device=&limit=
func (s *Server) handleListBillingSessions(w http.ResponseWriter, r *http.Request) {
	filter := billingSessionFilter(r)
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			filter.Limit = n
		}
	}
	devices, err := s.billingDevices(r, nil)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	filter.DeviceIDs = devices
	sessions, err := s.db.ListBillingSessions(filter)
	if err != nil {
		writeInternalError(w, err, "ListBillingSessions")
		return
	}
	sessions = nonNil(sessions)
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// handleGetBillingSession answers one billing session with the device it
// belongs to: {"session": ..., "device": ...}. device is null when the
// device has no row. A session of a device outside the caller's device
// scope answers 403.
// GET /api/billing/sessions/{id}
func (s *Server) handleGetBillingSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.db.GetBillingSession(strings.TrimSpace(r.PathValue("id")))
	if err != nil && strings.Contains(err.Error(), "no rows in result set") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "billing session not found"})
		return
	}
	if err != nil {
		writeInternalError(w, err, "GetBillingSession")
		return
	}
	if !s.billingDeviceOpen(w, r, sess.DeviceID) {
		return
	}
	var device *db.Peer
	if sess.DeviceID != "" {
		if device, err = s.db.GetPeer(sess.DeviceID); err != nil {
			writeInternalError(w, err, "GetPeer")
			return
		}
	}
	out := map[string]any{"session": sess, "device": device}
	if s.billing != nil {
		out["breakdown"] = s.billing.Breakdown(sess)
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/billing/reports
func (s *Server) handleListBillingReports(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	devices, err := s.billingDevices(r, nil)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	reports, err := s.db.ListBillingWorkReports(db.BillingReportFilter{OrgID: r.URL.Query().Get("org_id"), DeviceIDs: devices, Limit: limit})
	if err != nil {
		writeInternalError(w, err, "ListBillingWorkReports")
		return
	}
	reports = nonNil(reports)
	writeJSON(w, http.StatusOK, map[string]any{"reports": reports})
}

// handleSubmitBillingReport files the work report of a session of a device
// the caller sees. Without user.edit it is a session of the caller's own.
// POST /api/billing/sessions/{id}/report
func (s *Server) handleSubmitBillingReport(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "billing not configured"})
		return
	}
	sessionID := r.PathValue("id")
	var body struct {
		Summary   string `json:"summary"`
		Category  string `json:"category"`
		TicketRef string `json:"ticket_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// An unknown session is SubmitWorkReport's to refuse
	sess, err := s.db.GetBillingSession(sessionID)
	if err != nil && !strings.Contains(err.Error(), "no rows in result set") {
		writeInternalError(w, err, "GetBillingSession")
		return
	}
	if err == nil && !s.mayReportSession(w, r, sess) {
		return
	}
	operatorID := actorFromCtx(r)
	if operatorID == "" {
		operatorID = r.Header.Get("X-Operator-Id")
	}
	if operatorID == "" {
		operatorID = "operator"
	}
	if err := s.billing.SubmitWorkReport(sessionID, operatorID, body.Summary, body.Category, body.TicketRef); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// GET /api/billing/check?device_id=
func (s *Server) handleBillingConnectionCheck(w http.ResponseWriter, r *http.Request) {
	deviceID := r.URL.Query().Get("device_id")
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device_id required"})
		return
	}
	if !s.billingDeviceOpen(w, r, deviceID) {
		return
	}
	if s.billing == nil {
		writeJSON(w, http.StatusOK, billing.ConnectionCheckResult{Allowed: true})
		return
	}
	writeJSON(w, http.StatusOK, s.billing.CheckConnection(deviceID))
}

// GET /api/billing/sessions/pending?device_id=
func (s *Server) handleGetPendingBillingSession(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device_id required"})
		return
	}
	if !s.billingDeviceOpen(w, r, deviceID) {
		return
	}
	sessions, err := s.db.ListBillingSessions(db.BillingSessionFilter{
		DeviceID: deviceID,
		Status:   billing.StatusPendingReport,
		Limit:    1,
	})
	if err != nil {
		writeInternalError(w, err, "ListBillingSessions")
		return
	}
	if len(sessions) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"session": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sessions[0]})
}

// An export holds up to exportRows rows, read exportPage at a time, the
// most a billing list returns at once.
const (
	exportRows = 5000
	exportPage = 500
)

// exportPages reads the rows of an export page by page; more says that
// there are older ones. A row that a new one moved onto the next page while
// it read is taken once, by its id.
func exportPages[T any](read func(limit, offset int) ([]T, error), id func(T) string) (out []T, more bool, err error) {
	seen := map[string]bool{}
	for offset := 0; offset < exportRows; offset += exportPage {
		page, err := read(exportPage, offset)
		if err != nil {
			return nil, false, err
		}
		for _, row := range page {
			if key := id(row); !seen[key] {
				seen[key] = true
				out = append(out, row)
			}
		}
		if len(page) < exportPage {
			return out, false, nil
		}
	}
	older, err := read(1, exportRows)
	return out, len(older) > 0, err
}

// GET /api/billing/reports/export?format=csv&org_id=&device_ids=
//
// The API writes the CSV alone. The PDF is the console's
// (/api/panel/billing/reports/export?format=pdf): it is in its reader's
// language and formats, which the console knows.
func (s *Server) handleExportBillingReports(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = "csv"
	}
	if format != "csv" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be csv"})
		return
	}
	orgID := r.URL.Query().Get("org_id")
	// device_ids cuts the export to the devices it names
	devices, err := s.billingDevices(r, idsInQuery(r, "device_ids"))
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	reports, more, err := exportPages(func(limit, offset int) ([]*db.BillingWorkReport, error) {
		return s.db.ListBillingWorkReports(db.BillingReportFilter{OrgID: orgID, DeviceIDs: devices, Limit: limit, Offset: offset})
	}, func(report *db.BillingWorkReport) string { return strconv.FormatInt(report.ID, 10) })
	if err != nil {
		writeInternalError(w, err, "ListBillingWorkReports")
		return
	}
	// Each report's own session: it can be older than the newest ones
	sessMap := make(map[string]*db.BillingSession, len(reports))
	for _, report := range reports {
		sess, err := s.db.GetBillingSession(report.SessionID)
		if err != nil && !strings.Contains(err.Error(), "no rows in result set") {
			writeInternalError(w, err, "GetBillingSession")
			return
		}
		if err == nil {
			sessMap[sess.ID] = sess
		}
	}
	rows := billing.BuildReportExportRows(reports, sessMap)
	data, err := billing.WriteReportsCSV(rows, more)
	if err != nil {
		writeInternalError(w, err, "WriteReportsCSV")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+exportfile.Name("billing-reports", "csv", s.now())+`"`)
	w.Write(data)
}

// GET /api/billing/sessions/export?format=csv&org_id=&status=&device=&device_ids=
func (s *Server) handleExportBillingSessions(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format != "csv" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "only csv supported"})
		return
	}
	filter := billingSessionFilter(r)
	devices, err := s.billingDevices(r, idsInQuery(r, "device_ids"))
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	filter.DeviceIDs = devices
	sessions, more, err := exportPages(func(limit, offset int) ([]*db.BillingSession, error) {
		filter.Limit, filter.Offset = limit, offset
		return s.db.ListBillingSessions(filter)
	}, func(sess *db.BillingSession) string { return sess.ID })
	if err != nil {
		writeInternalError(w, err, "ListBillingSessions")
		return
	}
	rows := make([]billing.SessionExportRow, 0, len(sessions))
	for _, sess := range sessions {
		rows = append(rows, billing.SessionExportRow{
			ID:                 sess.ID,
			OrgID:              sess.OrgID,
			DeviceID:           sess.DeviceID,
			OperatorID:         sess.OperatorID,
			Status:             sess.Status,
			BillingPhase:       sess.BillingPhase,
			BilledMinutes:      sess.BilledMinutes,
			AmountOverageMinor: sess.AmountOverageMinor,
			Currency:           sess.Currency,
			StartedAt:          sess.StartedAt.Time,
			EndedAt:            sess.EndedAt.Std(),
		})
	}
	data, err := billing.WriteSessionsCSV(rows, more)
	if err != nil {
		writeInternalError(w, err, "WriteSessionsCSV")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+exportfile.Name("billing-sessions", "csv", s.now())+`"`)
	w.Write(data)
}

// GET /api/billing/packages/{id}/preview?period=YYYY-MM&contract_ids=
// Package month preview for commercialization PPM (company, devices, used/remaining/overage),
// over the contracts the caller sees and, with contract_ids, only the ones it names.
func (s *Server) handleBillingPackagePreview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	pkg, err := s.db.GetBillingPackage(id)
	if err != nil || pkg == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "package not found"})
		return
	}

	period := strings.TrimSpace(r.URL.Query().Get("period"))
	// The server's time zone is always one that loads (SERVER_TIMEZONE is
	// checked at start and on every save)
	loc := serverzone.Location()
	tzName := loc.String()
	current := string(billing.PeriodYMAt(s.now(), loc))
	if period == "" {
		period = current
	}

	contracts, err := s.db.ListBillingContracts(db.BillingContractFilter{})
	if err != nil {
		writeInternalError(w, err, "ListBillingContracts")
		return
	}
	if contracts, err = s.visibleContracts(r, contracts); err != nil {
		writeInternalError(w, err, "contract scope")
		return
	}
	named := idsInQuery(r, "contract_ids")

	type groupInfo struct {
		GUID        string `json:"guid"`
		Name        string `json:"name"`
		OrgID       string `json:"org_id,omitempty"`
		OrgName     string `json:"org_name,omitempty"`
		DeviceCount int    `json:"device_count"`
		ContractID  string `json:"contract_id"`
		Remaining   int    `json:"remaining_minutes"`
		Status      string `json:"status"`
	}

	var groups []groupInfo
	var companyNames []string
	deviceSet := map[string]struct{}{}
	includedUsed := 0
	overageMin := 0
	var overage money.Totals
	limit, remaining, counted := 0, 0, 0
	isCurrent := period == current

	for _, c := range contracts {
		if c.PackageID != id || named != nil && !named[c.ID] {
			continue
		}
		// The minutes belong to the contract: each has the month's limit for
		// itself, and the package's month is their sum
		own, used := pkg.IncludedMinutes, 0
		pt, _ := s.db.GetBillingPeriodTotal(c.ID, period)
		if pt != nil {
			used = pt.IncludedMinutesUsed
			overageMin += pt.OverageMinutes
			overage.Add(pt.Currency, pt.AmountOverageMinor)
			if pt.IncludedLimitSnapshot > 0 {
				own = pt.IncludedLimitSnapshot
			}
		}
		left := own - used
		// A contract still in an earlier month gets its minutes anew with its
		// next session
		if isCurrent && (c.CurrentPeriodYM == "" || c.CurrentPeriodYM == period) {
			left = c.RemainingMinutes
			if pt == nil {
				used = max(own-left, 0)
			}
		}
		includedUsed += used
		if pt != nil || isCurrent || string(billing.PeriodYMAt(c.CreatedAt.Time, loc)) <= period {
			limit += own
			remaining += max(left, 0)
			counted++
		}

		gi := groupInfo{
			GUID:       c.TargetKey,
			Name:       c.TargetName,
			ContractID: c.ID,
			Remaining:  c.RemainingMinutes,
			Status:     c.Status,
		}
		if c.TargetType == db.BillingTargetDeviceGroup {
			if g, _ := s.db.GetDeviceGroup(c.TargetKey); g != nil {
				gi.Name = g.Name
				gi.OrgID = g.TeamID
				if g.TeamID != "" {
					if org, _ := s.db.GetOrganization(g.TeamID); org != nil {
						gi.OrgName = org.Name
						companyNames = append(companyNames, org.Name)
					}
				}
				if lister, ok := s.db.(interface {
					ListDeviceGroupMemberPeerIDs(deviceGroupID int64) ([]string, error)
				}); ok {
					if members, err := lister.ListDeviceGroupMemberPeerIDs(g.ID); err == nil {
						gi.DeviceCount = len(members)
						for _, peer := range members {
							deviceSet[peer] = struct{}{}
						}
					}
				}
			}
		} else if c.TargetType == db.BillingTargetOrg {
			gi.OrgID = c.TargetKey
			gi.OrgName = c.TargetName
			if gi.OrgName != "" {
				companyNames = append(companyNames, gi.OrgName)
			}
		}
		groups = append(groups, gi)
	}

	periods, _ := s.db.ListBillingPeriodTotalsByPackage(id)
	periodList := make([]string, 0, len(periods)+1)
	seen := map[string]struct{}{}
	periodList = append(periodList, current)
	seen[current] = struct{}{}
	for _, p := range periods {
		if _, ok := seen[p.PeriodYM]; ok {
			continue
		}
		seen[p.PeriodYM] = struct{}{}
		periodList = append(periodList, p.PeriodYM)
	}

	// A month without a contract shows what the package includes
	if counted == 0 {
		limit, remaining = pkg.IncludedMinutes, pkg.IncludedMinutes
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"package":               pkg,
		"period_ym":             period,
		"timezone":              tzName,
		"companies":             uniqueStrings(companyNames),
		"groups":                groups,
		"device_count":          len(deviceSet),
		"included_limit":        limit,
		"included_minutes_used": includedUsed,
		"remaining_minutes":     remaining,
		"overage_minutes":       overageMin,
		"overage_totals":        overage.List(),
		"available_periods":     periodList,
	})
}

func uniqueStrings(in []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// defaultCurrency is the currency a package gets when it names none: the
// one of the billing settings.
func (s *Server) defaultCurrency() string {
	if s.billing == nil {
		return money.DefaultCurrency
	}
	return s.billing.ServerRules().DefaultCurrency
}

// moneyFieldsValid answers 400 for a body that names money as a float:
// amounts and rates are integer minor units in fields ending in _minor.
func moneyFieldsValid(w http.ResponseWriter, raw []byte) bool {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return true
	}
	for _, name := range []string{"overage_rate", "hourly_rate"} {
		if _, named := keys[name]; named {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": name + " is gone: send " + name + "_minor, an integer in minor units of the currency"})
			return false
		}
	}
	return true
}

// packageMoneyValid answers 400 for a package whose currency the ISO 4217
// table lacks or whose rate is negative; it writes the code in upper case.
func packageMoneyValid(w http.ResponseWriter, p *db.BillingPackage) bool {
	code, ok := money.Normalize(p.Currency)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unknown currency %q: use an ISO 4217 code", p.Currency)})
		return false
	}
	p.Currency = code
	if p.OverageRateMinor < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "overage_rate_minor must not be negative"})
		return false
	}
	return true
}

// contractRatesValid answers 400 for a negative rate.
func contractRatesValid(w http.ResponseWriter, hourly int64, overage *int64) bool {
	if hourly < 0 || (overage != nil && *overage < 0) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "rates must not be negative"})
		return false
	}
	return true
}

// defaultRounding is the rounding a package gets when it names none.
func (s *Server) defaultRounding() int {
	if s.billing == nil {
		return money.DefaultRoundingMinutes
	}
	return s.billing.ServerRules().DefaultRoundingMinutes
}

// packageRulesValid answers 400 when the rules a package sets are out of
// bounds.
func (s *Server) packageRulesValid(w http.ResponseWriter, o *db.BillingRuleOverrides) bool {
	server := billing.DefaultRules(money.DefaultRoundingMinutes, false)
	if s.billing != nil {
		server = s.billing.ServerRules()
	}
	if err := billing.ValidateOverrides(server, o); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

// GET /api/billing/rules
func (s *Server) handleGetBillingRules(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "billing not enabled"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": s.billing.ServerRules()})
}

// PUT /api/billing/rules
func (s *Server) handleSetBillingRules(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "billing not enabled"})
		return
	}
	// Rules the body leaves out keep their stored value
	rules := s.billing.ServerRules()
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&rules); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	rules.DefaultCurrency, _ = money.Normalize(rules.DefaultCurrency)
	if err := s.billing.SaveServerRules(rules); err != nil {
		if errors.Is(err, billing.ErrInvalidRules) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeInternalError(w, err, "SaveServerRules")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// POST /api/billing/activity: the client on a controlled device reports a
// stretch without remote input ("idle", after idle_seconds without it)
// or its end ("active", the stretch was idle_seconds long) on the
// connection of relay_uuid, the relay of its billable session. Public, like
// the audit posts: the device id and uuid have to match a known device.
func (s *Server) handleBillingActivity(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	hostID := clientaudit.Cut(coerceStr(body["id"]), maxIDLen)
	if hostID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}
	state := coerceStr(body["state"])
	if state != "idle" && state != "active" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be idle or active"})
		return
	}
	secs, ok := body["idle_seconds"].(float64)
	if !ok || secs < 0 || secs > 7*24*3600 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "idle_seconds is required"})
		return
	}
	if !s.auditFromKnownDevice(w, hostID, body) {
		return
	}
	if s.billing == nil {
		writeJSON(w, http.StatusOK, map[string]any{"billed": false})
		return
	}
	billed, err := s.billing.RecordActivity(hostID, clientaudit.Cut(coerceStr(body["peer_id"]), maxIDLen),
		clientaudit.Cut(coerceStr(body["relay_uuid"]), 64), state, int(secs))
	if err != nil {
		writeInternalError(w, err, "RecordActivity")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"billed": billed})
}
