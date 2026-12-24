package rustdeskapi

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/reqquery"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The client audit records: connections, file transfers and alarms that
// RustDesk clients report, and the lists of them. A record is taken only
// from the device it names (host_id), with the uuid that device registered
// with (uuid.go); any other is refused as one of an unknown device. Where the console runs
// without its own client API port (API_ENABLED=false) the clients report
// to the server's API, and the lists come from there (AUDIT_SOURCE_IS_GO);
// the console's own tables answer when that call fails.

// The connection types a report may name; the alarm types are
// clientaudit's.
var connTypes = map[float64]bool{0: true, 1: true, 2: true, 3: true, 4: true}

// reportedIP is sanitizeStr(body.ip || req.ip, 64).
func reportedIP(r *http.Request, v any) string {
	if truthy(v) {
		return sanitize(v, 64)
	}
	return sanitize(kit.ClientIP(r), 64)
}

// msgUnknownDevice refuses an audit record of a device the server does not
// know with the uuid the record carries.
const msgUnknownDevice = "Device not found"

// fromKnownDevice checks that an audit record comes from the device id
// names, with its uuid (uuid, else host_uuid), and answers 404 {"error":
// "Device not found"} when not, or 500 when the lookup fails.
func (h *handlers) fromKnownDevice(w http.ResponseWriter, r *http.Request, id, logPrefix string) bool {
	known, err := h.knownDevice(r.Context(), id, kit.Body(r), "host_uuid")
	if err != nil {
		h.log.Error(logPrefix+" Error:", jsbind.Message(err))
		fail(w, r, http.StatusInternalServerError, msgServerError)
		return false
	}
	if !known {
		fail(w, r, http.StatusNotFound, msgUnknownDevice)
		return false
	}
	return true
}

// textOrEmpty is String(v) when v != null, else "".
func textOrEmpty(v any) (string, error) {
	if v == nil || isUndefined(v) {
		return "", nil
	}
	return str(v)
}

// connField is body[name], or, where the body has none, the member the
// NeoDesk and stock RustDesk clients post in its place
// (src/server/connection.rs post_conn_audit): id for host_id and type for
// conn_type. peer [id, name] stands for peer_id and peer_name.
func connField(body middleware.JSONObject, name string) any {
	v := member(body, name)
	if v != nil && !isUndefined(v) && v != "" {
		return v
	}
	if from, ok := map[string]string{"host_id": "id", "conn_type": "type"}[name]; ok {
		if alt := member(body, from); alt != nil && !isUndefined(alt) {
			return alt
		}
	}
	if peer, ok := member(body, "peer").([]any); ok {
		at := map[string]int{"peer_id": 0, "peer_name": 1}
		if i, ok := at[name]; ok && i < len(peer) {
			return peer[i]
		}
	}
	return v
}

// sessionIDText is the session id of a connection record as it is stored:
// the text, or a number as the API server writes it. The NeoDesk and
// RustDesk clients send the controller's session id as a number, and the
// device's close record names its session by it alone.
func sessionIDText(v any) string {
	if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		if f == math.Trunc(f) && math.Abs(f) < 1<<63 {
			return strconv.FormatInt(int64(f), 10)
		}
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return sanitize(or(v, ""), 64)
}

// reportConnection answers POST /api/audit/conn.
func (h *handlers) reportConnection(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	serverError := func(err error) {
		h.log.Error("[API:AUDIT/CONN] Error:", jsbind.Message(err))
		fail(w, r, http.StatusInternalServerError, msgServerError)
	}
	hostID, err := textOrEmpty(connField(body, "host_id"))
	if err != nil {
		serverError(err)
		return
	}
	if hostID == "" {
		fail(w, r, http.StatusBadRequest, "host_id is required")
		return
	}
	connType := 0.0
	if f, ok := number(connField(body, "conn_type")); ok {
		connType = f
	}
	if !connTypes[connType] {
		fail(w, r, http.StatusBadRequest, "Invalid conn_type")
		return
	}
	hostUUID, err := textOrEmpty(member(body, "host_uuid"))
	if err != nil {
		serverError(err)
		return
	}
	peerID, err := textOrEmpty(connField(body, "peer_id"))
	if err != nil {
		serverError(err)
		return
	}
	if !h.fromKnownDevice(w, r, hostID, "[API:AUDIT/CONN]") {
		return
	}
	host := sanitize(hostID, maxIDLen)
	action := sanitize(or(member(body, "action"), "connect"), 32)
	sessionID := sessionIDText(member(body, "session_id"))
	// The report binds the connection session to the device's connection,
	// says how it was let in, or ends it: also a direct one without a relay
	// whose close would end it
	primaryAuth := 0
	if f, ok := number(member(body, "primary_auth")); ok && f == math.Trunc(f) && math.Abs(f) < 1<<31 {
		primaryAuth = int(f)
	}
	report := db.ConnectionReport{HostID: host, PeerID: sanitize(peerID, maxIDLen), Action: action, SessionID: sessionID,
		ConnID: sessionIDText(member(body, "conn_id")), AuditRef: sanitize(or(member(body, "conn_audit_ref"), ""), 64),
		PrimaryAuth: primaryAuth, Kind: db.ReportedKindOf(int(connType))}
	args, err := h.store.args(8,
		jsbind.String(host),
		jsbind.String(sanitize(hostUUID, maxIDLen)),
		jsbind.String(sanitize(peerID, maxIDLen)),
		jsbind.String(sanitize(or(connField(body, "peer_name"), ""), maxHostnameLen)),
		jsbind.String(action),
		jsbind.Number(connType+0),
		jsbind.String(sessionID),
		jsbind.String(reportedIP(r, member(body, "ip"))),
	)
	if err != nil {
		serverError(err)
		return
	}
	// A retry of a report this server took already (clientaudit.Nonces)
	claim, ok := h.claimReport(w, r, "conn", host)
	if !ok {
		return
	}
	defer claim.Release()
	account := `''`
	if ref := report.Ref(); ref != "" {
		account = db.ConnectionAccountSQL
		args = append(args, report.HostID, ref)
	}
	// The record and what it changes in the connection sessions go in
	// together or not at all, so a retry finds nothing half stored (#914)
	err = h.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		res, err := tx.Exec(r.Context(), `
                INSERT INTO audit_connections (host_id, host_uuid, peer_id, peer_name, action, conn_type, session_id, ip, account, record_id)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, `+account+`, ?) ON CONFLICT DO NOTHING
            `, append(args, recordID(r))...)
		if err != nil {
			return err
		}
		// A repeat of a record the table has changes nothing
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		exec := func(q string, args ...any) (int64, error) {
			res, err := tx.Exec(r.Context(), q, args...)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		}
		query := func(q string, args ...any) (int64, error) {
			var n int64
			err := tx.QueryRow(r.Context(), q, args...).Scan(&n)
			return n, err
		}
		return db.ApplyConnectionReport(exec, query, h.d.Store.IsPostgres(), report, time.Now())
	})
	if err != nil {
		serverError(err)
		return
	}
	claim.Commit()
	kit.JSON(w, r, http.StatusOK, struct{}{})
}

// claimReport takes the report's nonce (clientaudit.Nonces). False means
// the answer is written: stored before (200 {}) or still being written by
// another request with the same nonce (503, which the client retries).
func (h *handlers) claimReport(w http.ResponseWriter, r *http.Request, path, hostID string) (clientaudit.Claim, bool) {
	claim, outcome := h.nonces.Claim(r.Context(), path, hostID, reportNonce(r))
	switch outcome {
	case clientaudit.Stored:
		kit.JSON(w, r, http.StatusOK, struct{}{})
		return claim, false
	case clientaudit.Busy:
		fail(w, r, http.StatusServiceUnavailable, "This report is still being stored; send it again.")
		return claim, false
	}
	return claim, true
}

// reportNonce is the nonce a NeoDesk client gives each report, "" for none.
func reportNonce(r *http.Request) string {
	if nonce, ok := member(kit.Body(r), "nonce").(string); ok {
		return nonce
	}
	return ""
}

// recordID is the report's id as the record_id columns take it, nil for none.
// Reports the app held back come sealed, so they never come here: the console's
// port hands them to the server's API (deviceapi.go).
func recordID(r *http.Request) any {
	if id := clientaudit.RecordID(reportNonce(r)); id != "" {
		return id
	}
	return nil
}

// reportBody is a report's body as plain values, for the parser both
// listeners share (clientaudit).
func reportBody(r *http.Request) map[string]any {
	body := kit.Body(r)
	raw := make(map[string]json.RawMessage, body.Len())
	for _, k := range body.Keys() {
		raw[k] = body.Raw(k)
	}
	return clientaudit.Values(raw)
}

// reportFile answers POST /api/audit/file. The report is read as the
// server's API reads it (clientaudit.ParseFile).
func (h *handlers) reportFile(w http.ResponseWriter, r *http.Request) {
	values := reportBody(r)
	f, problem := clientaudit.ParseFile(values)
	if problem == "host_id is required" {
		fail(w, r, http.StatusBadRequest, problem)
		return
	}
	if !h.fromKnownDevice(w, r, f.HostID, "[API:AUDIT/FILE]") {
		return
	}
	if problem != "" {
		fail(w, r, http.StatusBadRequest, problem)
		return
	}
	// is_file is a boolean in the console's own PostgreSQL table and an
	// integer in the API server's and on SQLite: the flag is written as the
	// table the store found takes it (DECISIONS D2)
	var fileFlag jsbind.Value
	switch {
	case h.d.Store.Shape().Table("audit_files").Type("is_file") == store.TypeBoolean:
		fileFlag = jsbind.Bool(f.IsFile)
	case f.IsFile:
		fileFlag = jsbind.Number(1)
	default:
		fileFlag = jsbind.Number(0)
	}
	ip := f.IP
	if ip == "" {
		ip = sanitize(kit.ClientIP(r), 64)
	}
	claim, ok := h.claimReport(w, r, "file", f.HostID)
	if !ok {
		return
	}
	defer claim.Release()
	stored, err := h.store.insertRecord(r.Context(), recordID(r), `
                INSERT INTO audit_files (host_id, host_uuid, peer_id, direction, path, is_file, num_files, files_json, ip, peer_name, record_id)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING
            `, 10,
		jsbind.String(f.HostID),
		jsbind.String(f.HostUUID),
		jsbind.String(f.PeerID),
		jsbind.Number(float64(f.Direction)),
		jsbind.String(f.Path),
		fileFlag,
		jsbind.Number(float64(f.NumFiles)),
		jsbind.String(f.FilesJSON()),
		jsbind.String(ip),
		jsbind.String(f.PeerName),
	)
	if err != nil {
		h.log.Error("[API:AUDIT/FILE] Error:", jsbind.Message(err))
		fail(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	claim.Commit()
	if stored {
		h.d.Integrations.FromBus(r.Context(), f.Event())
	}
	kit.JSON(w, r, http.StatusOK, struct{}{})
}

// reportAlarm answers POST /api/audit/alarm. The report is read as the
// server's API reads it (clientaudit.ParseAlarm).
func (h *handlers) reportAlarm(w http.ResponseWriter, r *http.Request) {
	values := reportBody(r)
	a, problem := clientaudit.ParseAlarm(values)
	if problem != "" {
		fail(w, r, http.StatusBadRequest, problem)
		return
	}
	if !h.fromKnownDevice(w, r, a.HostID, "[API:AUDIT/ALARM]") {
		return
	}
	// Details longer than the limit are stored as {}, as the features of
	// the system information are: a text cut short would no longer be the
	// JSON the PostgreSQL column takes
	details := a.Details
	if utf16Len(details) > clientaudit.MaxDetailsLen {
		details = "{}"
	}
	ip := a.Address()
	if ip == "" {
		ip = sanitize(kit.ClientIP(r), 64)
	}
	claim, ok := h.claimReport(w, r, "alarm", a.HostID)
	if !ok {
		return
	}
	defer claim.Release()
	stored, err := h.store.insertRecord(r.Context(), recordID(r), `
                INSERT INTO audit_alarms (alarm_type, alarm_name, host_id, peer_id, ip, details, record_id)
                VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING
            `, 6,
		jsbind.Number(float64(a.Type)),
		jsbind.String(sanitize(or(member(kit.Body(r), "alarm_name"), ""), maxStringLen)),
		jsbind.String(a.HostID),
		jsbind.String(a.PeerID),
		jsbind.String(ip),
		jsbind.String(details),
	)
	if err != nil {
		h.log.Error("[API:AUDIT/ALARM] Error:", jsbind.Message(err))
		fail(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	claim.Commit()
	if stored {
		h.d.Integrations.FromBus(r.Context(), a.Event())
	}
	kit.JSON(w, r, http.StatusOK, struct{}{})
}

// auditList is one of the three lists, read from the server's API first
// when it holds the records.
type auditList struct {
	table   string
	fromAPI func(ctx context.Context, filters any) *goapi.Object
}

// pageNumbers are limit and offset of a list query:
// Math.min(200, Math.max(1, parseInt(limit) || 100)) and
// Math.max(0, parseInt(offset) || 0). ok is false where parseInt threw.
func pageNumbers(q *reqquery.Query) (limit, offset float64, ok bool) {
	limitText, ok1 := q.Get("limit").Text()
	offsetText, ok2 := q.Get("offset").Text()
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return math.Min(200, math.Max(1, orNaN(parseIntText(limitText), 100))), math.Max(0, orNaN(parseIntText(offsetText), 0)), true
}

type auditListAnswer struct {
	Data  any `json:"data"`
	Total any `json:"total"`
}

// list answers a list with the filters: {data, total}, or empty when a
// filter cannot be read or the query fails.
func (h *handlers) list(w http.ResponseWriter, r *http.Request, user *session.User, l auditList, keys []string, alarm bool) {
	view, ok := h.auditView(w, r, user)
	if !ok {
		return
	}
	ctx := view.Context(r.Context())
	q := reqquery.Of(r)
	empty := auditListAnswer{Data: []any{}, Total: float64(0)}
	limit, offset, ok := pageNumbers(q)
	if !ok {
		kit.JSON(w, r, http.StatusOK, empty)
		return
	}
	params := goapi.NewObject()
	var filters []auditFilter
	if alarm {
		value := q.Get("alarm_type")
		if value.Defined() {
			text, ok := value.Text()
			if !ok {
				kit.JSON(w, r, http.StatusOK, empty)
				return
			}
			n := parseIntText(text)
			params.Set("alarm_type", n)
			filters = append(filters, auditFilter{column: "alarm_type", value: jsbind.Number(n), always: true})
		} else {
			params.Set("alarm_type", nil)
		}
	}
	for _, key := range keys {
		value := q.Get(key)
		var param any = ""
		if value.Truthy() {
			param = value.JSON()
		}
		params.Set(key, param)
		filters = append(filters, auditFilter{column: key, value: jsbind.Query(r.URL.RawQuery, key)})
	}
	params.Set("limit", limit)
	params.Set("offset", offset)
	if h.auditFromGo {
		if remote := l.fromAPI(ctx, params); remote != nil {
			kit.JSON(w, r, http.StatusOK, remote)
			return
		}
	}
	rows, err := h.store.auditRows(ctx, l.table, view, filters, limit, offset)
	var total float64
	if err == nil {
		total, err = h.store.auditCount(ctx, l.table, view, filters)
	}
	if err != nil {
		h.log.Error("[API:AUDIT] Query error:", jsbind.Message(err))
		kit.JSON(w, r, http.StatusOK, empty)
		return
	}
	numbered(view, rows, total-offset)
	kit.JSON(w, r, http.StatusOK, auditListAnswer{Data: rows, Total: total})
}

// auditView is what the account may read of the reports: those of its
// devices, and of the connections it made itself. False when its devices
// can't be read and the refusal is written.
func (h *handlers) auditView(w http.ResponseWriter, r *http.Request, user *session.User) (auditlog.View, bool) {
	view, err := h.d.AuditViewOf(r.Context(), user)
	if err != nil {
		h.log.Error("[API:AUDIT] Which reports the account may read:", err)
		fail(w, r, http.StatusInternalServerError, "The devices of this account could not be read, so no entries are shown")
		return view, false
	}
	return view, true
}

// numbered gives the rows of a limited view numbers of their own, from
// first for the newest down: the tables' ids would tell how many others
// there are.
func numbered(view auditlog.View, rows []*goapi.Object, first float64) {
	if !view.Limited() {
		return
	}
	for i, row := range rows {
		row.Set("id", first-float64(i))
	}
}

// mayReadAudit checks that the account of a token may read the audit
// log: audit.view, with the overrides of its role, as the console asks of
// a session. It answers 403 {"error":"Permission denied: audit.view"}
// when not, and 500 when the permissions cannot be read.
func (h *handlers) mayReadAudit(w http.ResponseWriter, r *http.Request, user *tokenUser) bool {
	allowed, err := h.d.Access.RoleHasEffectivePermission(r.Context(), user.role(), auditView)
	if err != nil {
		h.serverFailure(w, r, "Permission lookup failed:", err)
		return false
	}
	if !allowed {
		fail(w, r, http.StatusForbidden, access.MsgPermissionDenied(auditView))
		return false
	}
	return true
}

// auditView is the permission the audit lists ask for.
const auditView = "audit.view"

// connections answers GET /api/audit/conn: with a bearer token or for
// someone signed in to the console, when the account's role may read the
// audit log (audit.view; the console's refusal for a session).
func (h *handlers) connections(w http.ResponseWriter, r *http.Request) {
	reader := kit.User(r)
	if token := bearerToken(r); token != "" {
		user, ok := h.validate(w, r, token)
		if !ok {
			return
		}
		if user == nil {
			fail(w, r, http.StatusUnauthorized, msgInvalidToken)
			return
		}
		if !h.mayReadAudit(w, r, user) {
			return
		}
		reader = user.sessionUser()
	} else if kit.UserID(r) == 0 {
		fail(w, r, http.StatusUnauthorized, msgAuthRequired)
		return
	} else if decision := kit.Access(r).RequirePermission("audit.view", httpx.OriginalURL(r)); !decision.Passed() {
		h.d.Refuse(w, r, decision)
		return
	}
	h.list(w, r, reader, auditList{table: "audit_connections", fromAPI: h.d.GoAPI.GetClientAuditConnections}, []string{"host_id", "peer_id", "action"}, false)
}

// files answers GET /api/audit/file.
func (h *handlers) files(w http.ResponseWriter, r *http.Request) {
	if !h.mayReadAudit(w, r, authUser(r)) {
		return
	}
	h.list(w, r, authUser(r).sessionUser(), auditList{table: "audit_files", fromAPI: h.d.GoAPI.GetClientAuditFiles}, []string{"host_id", "peer_id"}, false)
}

// alarms answers GET /api/audit/alarm.
func (h *handlers) alarms(w http.ResponseWriter, r *http.Request) {
	if !h.mayReadAudit(w, r, authUser(r)) {
		return
	}
	h.list(w, r, authUser(r).sessionUser(), auditList{table: "audit_alarms", fromAPI: h.d.GoAPI.GetClientAuditAlarms}, []string{"host_id"}, true)
}

type auditSummary struct {
	Connections any `json:"connections"`
	Files       any `json:"files"`
	Alarms      any `json:"alarms"`
}

// summary answers GET /api/audit: the newest 50 of each kind.
func (h *handlers) summary(w http.ResponseWriter, r *http.Request) {
	var user *tokenUser
	if token := bearerToken(r); token != "" {
		var ok bool
		if user, ok = h.validate(w, r, token); !ok {
			return
		}
	}
	if user == nil {
		fail(w, r, http.StatusUnauthorized, msgAuthRequired)
		return
	}
	if !h.mayReadAudit(w, r, user) {
		return
	}
	view, ok := h.auditView(w, r, user.sessionUser())
	if !ok {
		return
	}
	ctx := view.Context(r.Context())
	answer := func(s auditSummary) {
		kit.JSON(w, r, http.StatusOK, map[string]any{"data": s})
	}
	if h.auditFromGo {
		filters := goapi.NewObject("limit", float64(50))
		c, f, a := h.d.GoAPI.GetClientAuditConnections(ctx, filters), h.d.GoAPI.GetClientAuditFiles(ctx, filters), h.d.GoAPI.GetClientAuditAlarms(ctx, filters)
		if c != nil || f != nil || a != nil {
			rowsOf := func(o *goapi.Object) any {
				if o != nil && truthy(o.Get("data")) {
					return o.Get("data")
				}
				return []any{}
			}
			answer(auditSummary{Connections: rowsOf(c), Files: rowsOf(f), Alarms: rowsOf(a)})
			return
		}
	}
	var s auditSummary
	var err error
	for _, part := range []struct {
		table string
		into  *any
	}{{"audit_connections", &s.Connections}, {"audit_files", &s.Files}, {"audit_alarms", &s.Alarms}} {
		var rows []*goapi.Object
		if rows, err = h.store.auditRows(ctx, part.table, view, nil, 50, 0); err != nil {
			break
		}
		numbered(view, rows, float64(len(rows)))
		*part.into = rows
	}
	if err != nil {
		h.log.Error("[API:AUDIT] Error:", jsbind.Message(err))
		answer(auditSummary{Connections: []any{}, Files: []any{}, Alarms: []any{}})
		return
	}
	answer(s)
}
