package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Validation limits and value sets mirror the Node.js RustDesk client API
// (web-nodejs/routes/rustdesk-api.routes.js) for behavioural parity.
const (
	maxIDLen       = 32
	maxHostnameLen = 256
	// maxGUIDLen bounds a GUID in a path: strategy and device GUIDs are
	// 36-character UUIDs, which maxIDLen would cut
	maxGUIDLen = 64
)

var connTypes = map[int]bool{0: true, 1: true, connTypePortForward: true, 3: true, 4: true}

// connTypePortForward is the kind of a TCP or Remote Desktop tunnel.
const connTypePortForward = 2

// truncStr cuts s to at most max characters, never inside a letter.
func truncStr(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// coerceStr converts arbitrary JSON scalars (string or number) to a string,
// matching the Node.js `String(value)` coercion used for host_id/peer_id.
func coerceStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		// JSON numbers decode to float64; render without trailing ".0" for ints.
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// queryLimitOffset parses limit/offset query params with sane defaults.
//
// SECURITY (audit M5, 2026-11-13): both values are clamped. An authenticated
// caller used to be able to ask for an unbounded number of audit rows.
func queryLimitOffset(r *http.Request) (int, int) {
	const (
		defaultLimit = 100
		maxLimit     = 500
		maxOffset    = 10000
	)
	limit := defaultLimit
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			offset = n
		}
	}
	if limit < 1 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if offset < 0 {
		offset = 0
	}
	if offset > maxOffset {
		offset = maxOffset
	}
	return limit, offset
}

// ── Audit: Connections ────────────────────────────────────────────────

// auditFromKnownDevice takes a client's audit record only from a device
// the server has, named by host_id with the uuid it registered with
// (host_uuid or uuid); else it answers 404 "Unknown device".
func (s *Server) auditFromKnownDevice(w http.ResponseWriter, hostID string, body map[string]any) bool {
	known, err := s.knownClientDevice(hostID, body)
	if err != nil {
		writeInternalError(w, err, "GetPeer")
		return false
	}
	if !known {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown device"})
		return false
	}
	return true
}

// clientConnFields fills in the fields of a connection record the way the
// NeoDesk and stock RustDesk clients post it: id, type and peer [id, name]
// stand for host_id, conn_type, peer_id and peer_name (the uuid they send
// is read by knownClientDevice). A field the body names itself is kept.
func clientConnFields(body map[string]any) map[string]any {
	if body == nil {
		body = map[string]any{}
	}
	fill := func(field, from string) {
		if coerceStr(body[field]) == "" && body[from] != nil {
			body[field] = body[from]
		}
	}
	fill("host_id", "id")
	if _, ok := body["conn_type"]; !ok && body["type"] != nil {
		body["conn_type"] = body["type"]
	}
	if peer, ok := body["peer"].([]any); ok {
		if len(peer) > 0 && coerceStr(body["peer_id"]) == "" {
			body["peer_id"] = peer[0]
		}
		if len(peer) > 1 && coerceStr(body["peer_name"]) == "" {
			body["peer_name"] = peer[1]
		}
	}
	return body
}

// reportRecord is the id of a device's report and when it happened. Only a
// report the device sealed can say that it was held back: the others are a
// claim of whoever knows the device's ID and uuid.
func reportRecord(r *http.Request, hostID string, body map[string]any) db.AuditRecord {
	rec := db.AuditRecord{ID: clientaudit.RecordID(coerceStr(body["nonce"]))}
	if held := clientaudit.HeldFor(body); held > 0 && sealedBy(r, hostID) {
		rec.At = time.Now().Add(-held)
	}
	return rec
}

// tunnelReport is where a tunnel leads and how many connections it carried
// (nil when the report doesn't say it), as only the device itself can say
// it, sealed. The close names no kind of connection.
func tunnelReport(sealed bool, connType int, body map[string]any) (target string, connections *int64) {
	if !sealed {
		return "", nil
	}
	if connType == connTypePortForward {
		target = truncStr(coerceStr(body["target"]), 255)
	}
	if n, ok := body["connections"].(float64); ok && n >= 0 && n < 1<<53 && n == math.Trunc(n) {
		count := int64(n)
		connections = &count
	}
	return target, connections
}

// claimReport takes the report's nonce (clientaudit.Nonces). False means
// the answer is written: stored before (200 {}) or still being written by
// another request with the same nonce (503, which the client retries).
func (s *Server) claimReport(w http.ResponseWriter, r *http.Request, path, hostID, nonce string) (clientaudit.Claim, bool) {
	claim, outcome := s.auditNonces.Claim(r.Context(), path, hostID, nonce)
	switch outcome {
	case clientaudit.Stored:
		writeJSON(w, http.StatusOK, map[string]any{})
		return claim, false
	case clientaudit.Busy:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "this report is still being stored; send it again"})
		return claim, false
	}
	return claim, true
}

// handleAuditConnPost records a connection event reported by a RustDesk client.
// Public endpoint (no auth) — matches the Node.js behaviour.
func (s *Server) handleAuditConnPost(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body = clientConnFields(body)
	hostID := truncStr(coerceStr(body["host_id"]), maxIDLen)
	if hostID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "host_id is required"})
		return
	}
	if !s.auditFromKnownDevice(w, hostID, body) {
		return
	}
	connType := 0
	if v, ok := body["conn_type"].(float64); ok {
		connType = int(v)
	}
	if !connTypes[connType] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid conn_type"})
		return
	}
	ip := truncStr(coerceStr(body["ip"]), 64)
	if ip == "" {
		ip = s.remoteIP(r)
	}
	rec := &db.AuditConnection{
		HostID:    hostID,
		HostUUID:  truncStr(coerceStr(body["host_uuid"]), maxIDLen),
		PeerID:    truncStr(coerceStr(body["peer_id"]), maxIDLen),
		PeerName:  truncStr(coerceStr(body["peer_name"]), maxHostnameLen),
		Action:    truncStr(defaultStr(coerceStr(body["action"]), "connect"), 32),
		ConnType:  connType,
		SessionID: truncStr(coerceStr(body["session_id"]), 64),
		IP:        ip,
		// what ties the record to its connection session
		ConnID:      truncStr(coerceStr(body["conn_id"]), 32),
		AuditRef:    truncStr(coerceStr(body["conn_audit_ref"]), 64),
		PrimaryAuth: intOf(body["primary_auth"]),
		Record:      reportRecord(r, hostID, body),
	}
	rec.TunnelTarget, rec.TunnelConnections = tunnelReport(sealedBy(r, hostID), connType, body)
	// A retry of a report this server took already (clientaudit.Nonces)
	nonce := coerceStr(body["nonce"])
	claim, ok := s.claimReport(w, r, "conn", hostID, nonce)
	if !ok {
		return
	}
	defer claim.Release()
	if _, err := s.db.InsertAuditConnection(rec); err != nil {
		writeInternalError(w, err, "InsertAuditConnection")
		return
	}
	claim.Commit()
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleAuditConnGet returns connection audit records. Auth enforced by route wrapper.
func (s *Server) handleAuditConnGet(w http.ResponseWriter, r *http.Request) {
	view, ok := s.auditViewOr(w, r)
	if !ok {
		return
	}
	limit, offset := queryLimitOffset(r)
	f := db.AuditFilter{
		View:   view,
		HostID: r.URL.Query().Get("host_id"),
		PeerID: r.URL.Query().Get("peer_id"),
		Action: r.URL.Query().Get("action"),
		Limit:  limit,
		Offset: offset,
	}
	rows, err := s.db.ListAuditConnections(f)
	if err != nil {
		writeInternalError(w, err, "ListAuditConnections")
		return
	}
	total, err := s.db.CountAuditConnections(f)
	if err != nil {
		writeInternalError(w, err, "CountAuditConnections")
		return
	}
	numberRows(view, total-offset, rows, func(a *db.AuditConnection, id int64) { a.ID = id })
	writeJSON(w, http.StatusOK, map[string]any{"data": emptyIfNilConn(rows), "total": total})
}

// ── Audit: File Transfers ─────────────────────────────────────────────

// handleAuditFilePost records a file-transfer event. Public endpoint. The
// report is read as the console's port reads it (clientaudit.ParseFile).
func (s *Server) handleAuditFilePost(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	f, problem := clientaudit.ParseFile(body)
	if problem == "host_id is required" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
		return
	}
	if !s.auditFromKnownDevice(w, f.HostID, body) {
		return
	}
	if problem != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
		return
	}
	ip := f.IP
	if ip == "" {
		ip = s.remoteIP(r)
	}
	isFile := 0
	if f.IsFile {
		isFile = 1
	}
	rec := &db.AuditFile{
		HostID:    f.HostID,
		HostUUID:  f.HostUUID,
		PeerID:    f.PeerID,
		Direction: f.Direction,
		Path:      f.Path,
		IsFile:    isFile,
		NumFiles:  f.NumFiles,
		FilesJSON: f.FilesJSON(),
		IP:        ip,
		PeerName:  f.PeerName,
		Record:    reportRecord(r, f.HostID, body),
	}
	f.At = rec.Record.At
	nonce := coerceStr(body["nonce"])
	claim, ok := s.claimReport(w, r, "file", f.HostID, nonce)
	if !ok {
		return
	}
	defer claim.Release()
	stored, err := s.db.InsertAuditFile(rec)
	if err != nil {
		writeInternalError(w, err, "InsertAuditFile")
		return
	}
	claim.Commit()
	if stored && s.eventBus != nil {
		s.eventBus.Publish(f.Event())
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleAuditFileGet returns file-transfer audit records. Auth enforced by route wrapper.
func (s *Server) handleAuditFileGet(w http.ResponseWriter, r *http.Request) {
	view, ok := s.auditViewOr(w, r)
	if !ok {
		return
	}
	limit, offset := queryLimitOffset(r)
	f := db.AuditFilter{
		View:   view,
		HostID: r.URL.Query().Get("host_id"),
		PeerID: r.URL.Query().Get("peer_id"),
		Limit:  limit,
		Offset: offset,
	}
	rows, err := s.db.ListAuditFiles(f)
	if err != nil {
		writeInternalError(w, err, "ListAuditFiles")
		return
	}
	total, err := s.db.CountAuditFiles(f)
	if err != nil {
		writeInternalError(w, err, "CountAuditFiles")
		return
	}
	numberRows(view, total-offset, rows, func(a *db.AuditFile, id int64) { a.ID = id })
	writeJSON(w, http.StatusOK, map[string]any{"data": emptyIfNilFile(rows), "total": total})
}

// ── Audit: Security Alarms ────────────────────────────────────────────

// handleAuditAlarmPost records a security alarm. Public endpoint. The
// report is read as the console's port reads it (clientaudit.ParseAlarm).
func (s *Server) handleAuditAlarmPost(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if clientaudit.IsMissing(body) {
		s.auditRecordMissing(w, r, body)
		return
	}
	if clientaudit.IsServerRight(body) {
		s.auditServerRight(w, r, body)
		return
	}
	a, problem := clientaudit.ParseAlarm(body)
	if problem != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
		return
	}
	if !s.auditFromKnownDevice(w, a.HostID, body) {
		return
	}
	ip := a.Address()
	if ip == "" {
		ip = s.remoteIP(r)
	}
	rec := &db.AuditAlarm{
		AlarmType: a.Type,
		AlarmName: truncStr(coerceStr(body["alarm_name"]), 64),
		HostID:    a.HostID,
		PeerID:    a.PeerID,
		IP:        ip,
		Details:   truncStr(a.Details, clientaudit.MaxDetailsLen),
		Record:    reportRecord(r, a.HostID, body),
	}
	a.At = rec.Record.At
	nonce := coerceStr(body["nonce"])
	claim, ok := s.claimReport(w, r, "alarm", a.HostID, nonce)
	if !ok {
		return
	}
	defer claim.Release()
	stored, err := s.db.InsertAuditAlarm(rec)
	if err != nil {
		writeInternalError(w, err, "InsertAuditAlarm")
		return
	}
	claim.Commit()
	if stored && s.eventBus != nil {
		s.eventBus.Publish(a.Event())
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// auditRecordMissing takes a device's word that a record of it was refused
// for its size and is lost (clientaudit.TypeMissing). A refusal for size
// comes before anyone knows who sent the request, so this is the only trace
// of the record, and only the device itself can leave it, sealed. The
// server events get one entry per device and hour that counts the records.
func (s *Server) auditRecordMissing(w http.ResponseWriter, r *http.Request, body map[string]any) {
	m, problem := clientaudit.ParseMissing(body)
	if !sealedBy(r, m.HostID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only the device itself can report this, sealed"})
		return
	}
	if !s.auditFromKnownDevice(w, m.HostID, body) {
		return
	}
	if problem != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
		return
	}
	at := reportRecord(r, m.HostID, body).At
	if at.IsZero() {
		at = time.Now()
	}
	claim, ok := s.claimReport(w, r, "missing", m.HostID, coerceStr(body["nonce"]))
	if !ok {
		return
	}
	defer claim.Release()
	if s.auditLog != nil {
		if err := s.auditLog.LogMissingRecord(m.HostID, m.Kind, m.Size, at); err != nil {
			writeInternalError(w, err, "LogMissingRecord")
			return
		}
	}
	claim.Commit()
	writeJSON(w, http.StatusOK, map[string]any{})
}

// auditServerRight takes a device's word that an administrator there allowed
// its server to use full rights, or took that back
// (clientaudit.TypeServerAllowed). Only the device itself can say it, sealed,
// and the server can't check it, so the server event names the computer as
// the one that reported it. Who was connected then is named as this server
// knows the sessions, unless the report names the account.
func (s *Server) auditServerRight(w http.ResponseWriter, r *http.Request, body map[string]any) {
	report, problem := clientaudit.ParseServerRight(body)
	if !sealedBy(r, report.HostID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only the device itself can report this, sealed"})
		return
	}
	if !s.auditFromKnownDevice(w, report.HostID, body) {
		return
	}
	if problem != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
		return
	}
	// by this server's clock, which the sessions have too
	happened := reportRecord(r, report.HostID, body).At
	if happened.IsZero() {
		happened = time.Now()
	}
	claim, ok := s.claimReport(w, r, "server-right", report.HostID, coerceStr(body["nonce"]))
	if !ok {
		return
	}
	defer claim.Release()
	details, err := s.serverRightDetails(report, happened)
	if err != nil {
		writeInternalError(w, err, "ConnectionSessionWho")
		return
	}
	if s.auditLog != nil {
		if err := s.auditLog.LogServerRight(report.HostID, report.Allowed, details); err != nil {
			writeInternalError(w, err, "LogServerRight")
			return
		}
	}
	claim.Commit()
	writeJSON(w, http.StatusOK, map[string]any{})
}

// serverRightDetails are the details of the report's server event.
func (s *Server) serverRightDetails(report clientaudit.ServerRight, happened time.Time) (map[string]string, error) {
	at := report.At
	if at.IsZero() {
		at = happened
	}
	details := map[string]string{"reported_by": "computer", "computer_time": at.UTC().Format(time.RFC3339)}
	if report.Way != "" {
		details["way"] = report.Way
	}
	if report.Admin != "" {
		details["admin"] = report.Admin
	}
	if len(report.Sessions) == 0 {
		return details, nil
	}
	var accounts, claimed, devices []string
	add := func(list *[]string, name string) {
		if name != "" && !slices.Contains(*list, name) {
			*list = append(*list, name)
		}
	}
	for _, one := range report.Sessions {
		// The server's own record of who was signed in stands; the computer
		// could name anybody. The name the app claims counts only when the
		// server doesn't know the session, and it stays apart (connected_claimed).
		known, from, err := s.db.ConnectionSessionWho(report.HostID, one.AuditRef, one.ConnID, happened)
		if err != nil {
			return nil, err
		}
		switch {
		case known != "":
			add(&accounts, known)
		case from != "":
			add(&devices, from)
		case one.Account != "":
			add(&claimed, one.Account)
		default:
			add(&devices, one.PeerID)
		}
	}
	details["sessions"] = strconv.Itoa(len(report.Sessions))
	if len(accounts) > 0 {
		details["connected_accounts"] = strings.Join(accounts, audit.NameSeparator)
	}
	if len(claimed) > 0 {
		details["connected_claimed"] = strings.Join(claimed, audit.NameSeparator)
	}
	if len(devices) > 0 {
		details["connected_devices"] = strings.Join(devices, audit.NameSeparator)
	}
	return details, nil
}

// handleAuditAlarmGet returns alarm audit records. Auth enforced by route wrapper.
func (s *Server) handleAuditAlarmGet(w http.ResponseWriter, r *http.Request) {
	view, ok := s.auditViewOr(w, r)
	if !ok {
		return
	}
	limit, offset := queryLimitOffset(r)
	f := db.AuditFilter{
		View:   view,
		HostID: r.URL.Query().Get("host_id"),
		Limit:  limit,
		Offset: offset,
	}
	if v := r.URL.Query().Get("alarm_type"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			f.AlarmType = &n
		}
	}
	rows, err := s.db.ListAuditAlarms(f)
	if err != nil {
		writeInternalError(w, err, "ListAuditAlarms")
		return
	}
	total, err := s.db.CountAuditAlarms(f)
	if err != nil {
		writeInternalError(w, err, "CountAuditAlarms")
		return
	}
	numberRows(view, total-offset, rows, func(a *db.AuditAlarm, id int64) { a.ID = id })
	writeJSON(w, http.StatusOK, map[string]any{"data": emptyIfNilAlarm(rows), "total": total})
}

// ── Server / Peer Keys ────────────────────────────────────────────────

// handleServerKey returns the Rendezvous Server Ed25519 public key (base64).
// Public — the key is safe to expose and clients use it to verify peer identity.
func (s *Server) handleServerKey(w http.ResponseWriter, r *http.Request) {
	key := ""
	if s.keyPair != nil && len(s.keyPair.PublicKey) == 32 {
		key = s.keyPair.PublicKeyBase64()
	}
	writeJSON(w, http.StatusOK, map[string]string{"key": key})
}

// handleServerKeyFingerprint returns the SHA-256 fingerprint of the RS public key.
func (s *Server) handleServerKeyFingerprint(w http.ResponseWriter, r *http.Request) {
	resp := map[string]string{"fingerprint": "", "algorithm": "SHA-256"}
	if s.keyPair != nil && len(s.keyPair.PublicKey) == 32 {
		sum := sha256.Sum256(s.keyPair.PublicKey)
		parts := make([]string, len(sum))
		for i, b := range sum {
			parts[i] = fmt.Sprintf("%02X", b)
		}
		resp["fingerprint"] = strings.Join(parts, ":")
	}
	writeJSON(w, http.StatusOK, resp)
}

// handlePeerKey returns a peer's public key (base64). Auth enforced by route wrapper.
func (s *Server) handlePeerKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	resp := map[string]string{"id": id, "pk": ""}
	if auth.IsProRole(getRoleFromCtx(r)) {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	peer, err := s.db.GetPeer(id)
	if err != nil {
		writeInternalError(w, err, "GetPeer")
		return
	}
	if peer != nil && len(peer.PK) > 0 {
		resp["pk"] = base64.StdEncoding.EncodeToString(peer.PK)
	}
	writeJSON(w, http.StatusOK, resp)
}

// ── Helpers for empty-slice JSON ([] instead of null) ─────────────────

func emptyIfNilConn(v []*db.AuditConnection) []*db.AuditConnection {
	if v == nil {
		return []*db.AuditConnection{}
	}
	return v
}

func emptyIfNilFile(v []*db.AuditFile) []*db.AuditFile {
	if v == nil {
		return []*db.AuditFile{}
	}
	return v
}

func emptyIfNilAlarm(v []*db.AuditAlarm) []*db.AuditAlarm {
	if v == nil {
		return []*db.AuditAlarm{}
	}
	return v
}

// defaultStr returns def when s is empty.
func defaultStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// intOf is a JSON number that is a whole number as an int, 0 for anything
// else.
func intOf(v any) int {
	f, ok := v.(float64)
	if !ok || f != float64(int64(f)) || f < -1<<31 || f > 1<<31-1 {
		return 0
	}
	return int(f)
}
