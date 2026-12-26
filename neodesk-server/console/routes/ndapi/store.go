package ndapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The queries of the group on the console's tables, as the old adapters
// of both databases ran them. The device table peer and the signal
// server's peers live in the same database; the signal server's table may
// be missing until the server has run, and its rows have their own types
// (the key as bytes).

// regState is getPeerRegistrationState: what a registration needs to know
// of a device id before it writes, deleted rows included.
type regState struct {
	uuid    jsbind.Value
	pk      any
	banned  bool
	deleted bool
}

// registrationState returns the device's row, nil when there is none.
func registrationState(ctx context.Context, db *store.DB, id string) (*regState, error) {
	if trim(id) == "" {
		return nil, nil
	}
	var rowID, uuid, banned, deleted, reason jsbind.Cell
	var pk any
	err := db.QueryRow(ctx, "SELECT id, uuid, pk, is_banned, is_deleted, banned_reason FROM peer WHERE id = ?", trim(id)).
		Scan(&rowID, &uuid, &pk, &banned, &deleted, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the registration state of %s: %w", id, err)
	}
	state := &regState{uuid: uuid.Value().Or(jsbind.String("")), banned: oneOrTrue(banned.Value()), deleted: oneOrTrue(deleted.Value())}
	// row.pk || null: text, or bytes (a Buffer, also when empty)
	switch v := pk.(type) {
	case string:
		if v != "" {
			state.pk = v
		}
	case []byte:
		state.pk = v
	case int64:
		if v != 0 {
			state.pk = float64(v)
		}
	case float64:
		if v != 0 {
			state.pk = v
		}
	}
	return state, nil
}

// oneOrTrue is v === 1 || v === true.
func oneOrTrue(v jsbind.Value) bool {
	return v.IsNumber() && v.ToNumber() == 1 || v.JSON() == "true"
}

// upsertPeer is upsertPeer({id, uuid, pk, info, ip}) of both adapters:
// a new row online, or the row of the id with what the registration says
// and no longer deleted. A registration without a uuid keeps the stored
// one on both databases. The values go to the database as the drivers
// bound them.
func upsertPeer(ctx context.Context, db *store.DB, id string, uuid, pk jsbind.Value, info, ip string) error {
	if !uuid.Truthy() {
		uuid = jsbind.String("")
	}
	if !pk.Truthy() {
		pk = jsbind.Null
	}
	var query string
	if db.IsPostgres() {
		if info == "" {
			info = "{}"
		}
		query = `INSERT INTO peer (id, uuid, pk, info, ip, status_online, created_at)
                VALUES (?, ?, ?, ?::jsonb, ?, TRUE, NOW())
                ON CONFLICT(id) DO UPDATE SET
                    uuid = COALESCE(NULLIF(EXCLUDED.uuid, ''), peer.uuid),
                    pk = COALESCE(EXCLUDED.pk, peer.pk),
                    info = COALESCE(NULLIF(EXCLUDED.info, '{}'::jsonb), peer.info),
                    ip = COALESCE(NULLIF(EXCLUDED.ip, ''), peer.ip),
                    status_online = TRUE,
                    last_online = NOW(),
                    is_deleted = FALSE`
	} else {
		query = `INSERT INTO peer (id, uuid, pk, info, ip, status_online, created_at)
                VALUES (?, ?, ?, ?, ?, 1, datetime('now'))
                ON CONFLICT(id) DO UPDATE SET
                    uuid = COALESCE(NULLIF(excluded.uuid, ''), uuid),
                    pk = COALESCE(excluded.pk, pk),
                    info = COALESCE(excluded.info, info),
                    ip = COALESCE(excluded.ip, ip),
                    status_online = 1,
                    last_online = datetime('now'),
                    is_deleted = 0`
	}
	args, err := jsbind.Args(db.Dialect(), 5, jsbind.String(id), uuid, pk, jsbind.String(info), jsbind.String(ip))
	if err != nil {
		return fmt.Errorf("register device %s: %w", id, err)
	}
	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("register device %s: %w", id, err)
	}
	return nil
}

// updateOnlineStatus is updatePeerOnlineStatus(id): the device is online
// and was seen now. The id goes to the database as the driver bound it.
func updateOnlineStatus(ctx context.Context, db *store.DB, id jsbind.Value) error {
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, "UPDATE peer SET "+db.Pick("status_online = 1, last_online = datetime('now')", "status_online = TRUE, last_online = NOW()")+" WHERE id = ?", args...)
	return err
}

// tableExists reports whether the database has the table: in
// sqlite_master, or in the current schema of PostgreSQL.
func tableExists(ctx context.Context, db *store.DB, name string) (bool, error) {
	var found string
	err := db.QueryRow(ctx, db.Pick(
		"SELECT name FROM sqlite_master WHERE type='table' AND name=?",
		"SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = ?"), name).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// enrolledKey returns the key a device in the signal server's table was
// enrolled with (api storeNdMgmtPublicKey), nil without one, and whether the
// signal server knows the device at all. The key it registers with there
// (peers.pk) is not read.
func enrolledKey(ctx context.Context, db *store.DB, id string) (known bool, key any, err error) {
	if ok, err := tableExists(ctx, db, "peers"); err != nil || !ok {
		return false, nil, err
	}
	var enrolled sql.NullString
	err = db.QueryRow(ctx, "SELECT (SELECT value FROM server_config WHERE key = ?) FROM peers WHERE id = ?", "device_public_key_"+id, id).Scan(&enrolled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("read the key %s was enrolled with: %w", id, err)
	}
	if !enrolled.Valid {
		return true, nil, nil
	}
	return true, enrolled.String, nil
}

// letIn reports whether a device the console has with this key was admitted:
// its registration was approved with the key, an agent template admitted it,
// the signal server or its enrollment holds the key, or it has a live token of
// its registration (authn.EndRegistrationTokens).
func letIn(ctx context.Context, db *store.DB, id, key string) (bool, error) {
	var reviewed, enrolled sql.NullString
	var pk any
	err := db.QueryRow(ctx, "SELECT public_key FROM pending_registrations WHERE device_id = ? AND status = 'approved'", id).Scan(&reviewed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read the approval of %s: %w", id, err)
	}
	if approved, ok := canonicalKey(reviewed.String); ok && approved == key {
		return true, nil
	}
	if in, err := db.Exists(ctx, "SELECT 1 FROM agent_templates WHERE enrolled_device_id = ?", id); err != nil || in {
		return in, err
	}
	if ok, err := tableExists(ctx, db, "peers"); err != nil || !ok {
		return false, err
	}
	err = db.QueryRow(ctx, "SELECT pk, (SELECT value FROM server_config WHERE key = ?) FROM peers WHERE id = ?", "device_public_key_"+id, id).Scan(&pk, &enrolled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read the server's keys of %s: %w", id, err)
	}
	for _, held := range []any{pk, enrolled.String} {
		if has, ok := canonicalKey(held); ok && has == key {
			return true, nil
		}
	}
	in, err := db.Exists(ctx, "SELECT 1 FROM device_tokens WHERE peer_id = ? AND created_by = ? AND note = ? AND status = 'active'",
		id, authn.ServerDeviceTokenCreator, authn.NoteRegistrationToken)
	if err != nil {
		return false, fmt.Errorf("read the token of %s: %w", id, err)
	}
	return in, nil
}

// waitsOrRejected reports whether the API server has a join request that
// waits under the id or a rejection of it.
func waitsOrRejected(ctx context.Context, db *store.DB, id string) (bool, error) {
	if ok, err := tableExists(ctx, db, "server_config"); err != nil || !ok {
		return false, err
	}
	var n int
	if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM server_config WHERE key IN (?, ?) AND value <> ''", "pending_device_"+id, "rejected_device_"+id).Scan(&n); err != nil {
		return false, fmt.Errorf("read the join request of %s: %w", id, err)
	}
	return n > 0, nil
}

// successor is the row of the id a device was renamed to.
type successor struct {
	pk, uuid any
	ip       jsbind.Value
}

// renameCheck is shouldRejectRenamedPeerRegistration(oldId, {uuid, pk,
// ip}): an id the signal server renamed is refused with the new id,
// unless the device proves to be the renamed one by its key, its uuid, or
// (with neither) its address; then it registers under the new id.
type renameCheck struct {
	reject     bool
	newID      string
	redirectID string
}

// checkRename runs the same rules on both databases: the newest entry of
// the signal server's id_change_history for the old id names the new one,
// whose row in peers (not soft deleted), else in peer (not deleted), the
// device must match.
func checkRename(ctx context.Context, db *store.DB, oldID string, uuid, pk any, ip string) (renameCheck, error) {
	if isCurrentID(ctx, db, oldID) {
		return renameCheck{}, nil
	}
	newID := ""
	if ok, err := tableExists(ctx, db, "id_change_history"); err == nil && ok {
		var v sql.NullString
		newest := db.Pick("ORDER BY rowid DESC", "ORDER BY id DESC")
		if err := db.QueryRow(ctx, "SELECT new_id FROM id_change_history WHERE old_id = ? "+newest+" LIMIT 1", oldID).Scan(&v); err == nil {
			newID = v.String
		}
	}
	if newID == "" {
		return renameCheck{}, nil
	}
	var next *successor
	if ok, err := tableExists(ctx, db, "peers"); err == nil && ok {
		next = readSuccessor(ctx, db, "SELECT pk, uuid, ip FROM peers WHERE id = ? AND NOT soft_deleted", newID)
	}
	if next == nil {
		next = readSuccessor(ctx, db, "SELECT pk, uuid, ip FROM peer WHERE id = ? AND "+db.Pick("is_deleted = 0", "NOT is_deleted"), newID)
	}
	return decideRename(next, newID, uuid, pk, ip)
}

// isCurrentID reports whether a device has the id now: in the signal
// server's table when there is one, else in the console's.
func isCurrentID(ctx context.Context, db *store.DB, id string) bool {
	if ok, err := tableExists(ctx, db, "peers"); err == nil && ok {
		return rowExists(ctx, db, "SELECT 1 FROM peers WHERE id = ? LIMIT 1", id) == nil
	}
	return rowExists(ctx, db, "SELECT 1 FROM peer WHERE id = ? LIMIT 1", id) == nil
}

// rowExists returns nil when the query found a row.
func rowExists(ctx context.Context, db *store.DB, query string, args ...any) error {
	var one any
	return db.QueryRow(ctx, query, args...).Scan(&one)
}

// readSuccessor reads the key, uuid and address of the new id; nil when
// there is no row or the query fails.
func readSuccessor(ctx context.Context, db *store.DB, query, id string) *successor {
	var pk, uuid any
	var ip jsbind.Cell
	if err := db.QueryRow(ctx, query, id).Scan(&pk, &uuid, &ip); err != nil {
		return nil
	}
	return &successor{pk: pk, uuid: uuid, ip: ip.Value()}
}

func decideRename(next *successor, newID string, uuid, pk any, ip string) (renameCheck, error) {
	if next == nil {
		return renameCheck{}, nil
	}
	pkValue := orValue(pk, "")
	uuidValue := orValue(uuid, "")
	if truthyColumn(pkValue) && truthyColumn(next.pk) && keysEqual(pkValue, next.pk) {
		return renameCheck{redirectID: newID}, nil
	}
	if truthyColumn(uuidValue) && truthyColumn(next.uuid) {
		same, err := uuidsEqual(uuidValue, next.uuid)
		if err != nil {
			return renameCheck{}, err
		}
		if same {
			return renameCheck{redirectID: newID}, nil
		}
	}
	if !truthyColumn(pkValue) && !truthyColumn(uuidValue) && ip != "" {
		stored := ""
		if next.ip.Truthy() {
			stored = next.ip.ToString()
		}
		if ipMatches(ip, stored) {
			return renameCheck{redirectID: newID}, nil
		}
	}
	return renameCheck{reject: true, newID: newID}, nil
}

// truthyColumn is the truth of a value of the request or of a column:
// bytes are a Buffer, which is always truthy.
func truthyColumn(v any) bool {
	switch t := v.(type) {
	case []byte:
		return true
	case int64:
		return t != 0
	}
	return truthyValue(v)
}

// columnText is String(v) of a column value: bytes as UTF-8 text.
func columnText(v any) (string, error) {
	switch t := v.(type) {
	case []byte:
		return strings.ToValidUTF8(string(t), "�"), nil
	case int64:
		return fmt.Sprint(t), nil
	}
	return text(v)
}

// keysEqual is pkEqual: two keys as bytes, text of hex digits read as hex
// and other text as UTF-8. Anything that throws is not equal.
func keysEqual(a, b any) bool {
	bytesOf := func(v any) ([]byte, bool) {
		if raw, ok := v.([]byte); ok {
			return raw, true
		}
		s, err := columnText(v)
		if err != nil {
			return nil, false
		}
		if s != "" && strings.Trim(strings.ToLower(s), "0123456789abcdef") == "" {
			return nodeHex(s), true
		}
		return []byte(s), true
	}
	x, okA := bytesOf(a)
	y, okB := bytesOf(b)
	return okA && okB && string(x) == string(y)
}

// nodeHex is Buffer.from(s, 'hex'): pairs of hex digits up to the first
// pair that is not one; an odd digit at the end is dropped.
func nodeHex(s string) []byte {
	out := make([]byte, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		hi, lo := hexDigit(s[i]), hexDigit(s[i+1])
		if hi < 0 || lo < 0 {
			break
		}
		out = append(out, byte(hi<<4|lo))
	}
	return out
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// uuidsEqual is uuidEqual: both as text, without dashes, in lower case.
func uuidsEqual(a, b any) (bool, error) {
	x, err := columnText(a)
	if err != nil {
		return false, err
	}
	y, err := columnText(b)
	if err != nil {
		return false, err
	}
	norm := func(s string) string { return jsbind.ToLower(strings.ReplaceAll(s, "-", "")) }
	return norm(x) == norm(y), nil
}

// ipMatches is peerIPMatches: the client's address against a stored
// address that may carry a port.
func ipMatches(client, stored string) bool {
	if client == "" || stored == "" {
		return false
	}
	host := stored
	if i := strings.LastIndex(stored, ":"); i > 0 && dottedQuad(stored[:i]) {
		host = stored[:i]
	}
	return client == host || strings.HasPrefix(stored, client+":")
}

// dottedQuad is /^\d+\.\d+\.\d+\.\d+$/.
func dottedQuad(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}

// enrollmentTemplate is getAgentTemplateByToken: whether there is a
// template with the token, and the device it was redeemed for. Any
// failure reads as no template, as the old lookup caught everything; a
// SQLite table from before the binding columns is read without them.
func enrollmentTemplate(ctx context.Context, db *store.DB, token string) (found bool, boundTo jsbind.Value) {
	var bound jsbind.Cell
	err := db.QueryRow(ctx, "SELECT enrolled_device_id FROM agent_templates WHERE enrollment_token = ?", token).Scan(&bound)
	if err == nil {
		return true, bound.Value()
	}
	if errors.Is(err, sql.ErrNoRows) || db.IsPostgres() || !strings.Contains(jsbind.Message(err), "no such column") {
		return false, jsbind.Null
	}
	if rowExists(ctx, db, "SELECT id, name, config_json, enrollment_token FROM agent_templates WHERE enrollment_token = ?", token) == nil {
		return true, jsbind.Null
	}
	return false, jsbind.Null
}

// bindTemplate is bindAgentTemplateDevice: the template of the token is
// redeemed for the device unless it was before. It reports whether the
// token admits the device: the binding changed the template's row, or the
// row is bound to this device already. A device that finds the row bound
// to another one, as when two redeem a fresh token at once, is refused,
// and so is every device when the table has no binding columns or the
// write fails.
func bindTemplate(ctx context.Context, db *store.DB, token, deviceID string) bool {
	result, err := db.Exec(ctx, `UPDATE agent_templates SET enrolled_device_id = ?, enrolled_at = `+db.Pick("datetime('now')", "NOW()")+`
                    WHERE enrollment_token = ? AND (enrolled_device_id IS NULL OR enrolled_device_id = '')`, deviceID, token)
	if err != nil {
		return false
	}
	if changed, err := result.RowsAffected(); err == nil && changed == 1 {
		return true
	}
	found, bound := enrollmentTemplate(ctx, db, token)
	return found && bound.Truthy() && trim(bound.ToString()) == deviceID
}

// readNotificationIDs is getReadNotificationIds: the ids the account
// marked read.
func readNotificationIDs(ctx context.Context, db *store.DB, userID int64) (map[string]bool, error) {
	rows, err := db.Query(ctx, "SELECT notification_id FROM notification_reads WHERE user_id = ?", userID)
	if err != nil {
		return nil, fmt.Errorf("load the read notifications of user %d: %w", userID, err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id jsbind.Cell
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("load the read notifications of user %d: %w", userID, err)
		}
		ids[id.Value().ToString()] = true
	}
	return ids, rows.Err()
}

// markRead is markNotificationRead and markAllNotificationsRead: the ids
// are marked read for the account (on SQLite in one transaction), and
// when the account has more than 500 marks, the 400 newest stay.
func markRead(ctx context.Context, db *store.DB, userID int64, ids []string) error {
	insert := db.Pick(
		`INSERT OR IGNORE INTO notification_reads (user_id, notification_id, read_at) VALUES (?, ?, datetime('now'))`,
		`INSERT INTO notification_reads (user_id, notification_id, read_at) VALUES (?, ?, NOW()) ON CONFLICT (user_id, notification_id) DO NOTHING`)
	if db.IsPostgres() {
		for _, id := range ids {
			if _, err := db.Exec(ctx, insert, userID, id); err != nil {
				return fmt.Errorf("mark notification read: %w", err)
			}
		}
	} else if err := db.InTx(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			if _, err := tx.Exec(ctx, insert, userID, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("mark notifications read: %w", err)
	}
	var count int64
	if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM notification_reads WHERE user_id = ?", userID).Scan(&count); err != nil {
		return fmt.Errorf("count read notifications: %w", err)
	}
	if count <= 500 {
		return nil
	}
	prune := db.Pick(
		`DELETE FROM notification_reads
                    WHERE user_id = ? AND rowid NOT IN (
                        SELECT rowid FROM notification_reads
                        WHERE user_id = ?
                        ORDER BY read_at DESC
                        LIMIT 400
                    )`,
		`DELETE FROM notification_reads
                     WHERE user_id = ?
                       AND (user_id, notification_id) NOT IN (
                           SELECT user_id, notification_id
                           FROM notification_reads
                           WHERE user_id = ?
                           ORDER BY read_at DESC
                           LIMIT 400
                       )`)
	if _, err := db.Exec(ctx, prune, userID, userID); err != nil {
		return fmt.Errorf("prune read notifications: %w", err)
	}
	return nil
}

// connection is insertAuditConnection's data.
type connection struct {
	hostID, hostUUID, peerID, peerName, action, sessionID, ip string
	connType                                                  int
}

func insertConnection(ctx context.Context, db *store.DB, c connection) error {
	_, err := db.Exec(ctx, `INSERT INTO audit_connections (host_id, host_uuid, peer_id, peer_name, action, conn_type, session_id, ip)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.hostID, c.hostUUID, c.peerID, c.peerName, c.action, c.connType, c.sessionID, c.ip)
	if err != nil {
		return fmt.Errorf("record a connection: %w", err)
	}
	return nil
}

// auditEntry is a row of audit_connections as the session history reads
// it.
type auditEntry struct {
	id                                     jsbind.Value
	hostID, peerID, peerName, action, sess jsbind.Value
	createdAt                              store.Time
}

// auditConnections are the newest rows of the connection audit that the
// operator's sessions wrote (host_id is the operator's name and conn_type
// operatorSessionType), newest first.
func auditConnections(ctx context.Context, db *store.DB, operator string, limit int) ([]auditEntry, error) {
	rows, err := store.Select(ctx, db, "SELECT id, host_id, peer_id, peer_name, action, session_id, created_at FROM audit_connections WHERE host_id = ? AND conn_type = ? ORDER BY created_at DESC LIMIT ? OFFSET ?", operator, operatorSessionType, limit, 0)
	if err != nil {
		return nil, fmt.Errorf("load the connection audit: %w", err)
	}
	defer rows.Close()
	var out []auditEntry
	for rows.Next() {
		var id, host, peer, name, action, sess jsbind.Cell
		var e auditEntry
		if err := rows.Scan(&id, &host, &peer, &name, &action, &sess, &e.createdAt); err != nil {
			return nil, fmt.Errorf("load the connection audit: %w", err)
		}
		e.id, e.hostID, e.peerID, e.peerName, e.action, e.sess = id.Value(), host.Value(), peer.Value(), name.Value(), action.Value(), sess.Value()
		out = append(out, e)
	}
	return out, rows.Err()
}

// createdText is the time of a connection row as the session history
// shows it, as the API writes times; "" for none.
func createdText(t store.Time) string {
	return t.JSONText()
}
