package db

import (
	"net"
	"strings"
	"time"
	"unicode/utf8"
)

// The outcomes of an automatic response (ResponseAutoEntry.Outcome).
const (
	ResponseAutoIssued  = "issued"
	ResponseAutoDryRun  = "dry_run"
	ResponseAutoRefused = "refused"
	ResponseAutoSkipped = "skipped"
	ResponseAutoCapped  = "capped"
	// ResponseAutoClaimed is an entry written before its action is taken,
	// so the caps count it; it gets its outcome right after
	ResponseAutoClaimed = "claimed"
	// ResponseAutoLifted is a lasting state (a block, a ban) a rule or
	// workflow set that the server ended at its end
	ResponseAutoLifted = "lifted"
	// ResponseAutoProposed is an action a rule asks a person to take
	// instead of taking it itself
	ResponseAutoProposed = "proposed"
)

// ResponseAutoEntry is a line of the log of automatic responses: what a
// rule or a workflow did on a device by itself, would have done in a dry
// run, or was kept from doing, and why.
type ResponseAutoEntry struct {
	ID        int64
	CreatedAt string
	DeviceID  string
	OrgID     string
	Kind      string
	// Source is "rule:<id>" or "workflow:<id>", SourceName its name then
	Source     string
	SourceName string
	// Account is the account the action ran as
	Account string
	// Alert names the alert that started it, "" for none
	Alert   string
	Outcome string
	// Reason says why it was refused, skipped or capped
	Reason   string
	ActionID string
	// Until is the end an isolation was given, RFC 3339
	Until string
}

const responseAutoColumns = `id, created_at, device_id, org_id, kind, source, source_name, account, alert, outcome, reason, action_id, until`

func (r *responseStore) AddResponseAuto(e *ResponseAutoEntry) error {
	if e.CreatedAt == "" {
		e.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	id, err := r.b.insert(`INSERT INTO device_response_auto (created_at, device_id, org_id, kind, source, source_name, account, alert,
		outcome, reason, action_id, until) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		e.CreatedAt, e.DeviceID, e.OrgID, e.Kind, e.Source, cutText(e.SourceName, 200), e.Account, cutText(e.Alert, 500),
		e.Outcome, cutText(e.Reason, 300), e.ActionID, e.Until)
	e.ID = id
	return err
}

func (r *responseStore) CountResponseAuto(kind, outcome, source string, since time.Time) (int, error) {
	q := `SELECT COUNT(*) FROM device_response_auto WHERE kind = ? AND outcome = ? AND created_at >= ?`
	args := []any{kind, outcome, since.UTC().Format(time.RFC3339Nano)}
	if source != "" {
		q += ` AND source = ?`
		args = append(args, source)
	}
	n := 0
	err := r.b.each(q, args, func(scan func(dest ...any) error) error { return scan(&n) })
	return n, err
}

func (r *responseStore) ListResponseAuto(source, outcome string, limit int) ([]*ResponseAutoEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var where []string
	var args []any
	if source != "" {
		where, args = append(where, "source = ?"), append(args, source)
	}
	if outcome != "" {
		where, args = append(where, "outcome = ?"), append(args, outcome)
	}
	q := `SELECT ` + responseAutoColumns + ` FROM device_response_auto`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, int64(limit))
	out := []*ResponseAutoEntry{}
	err := r.b.each(q, args, func(scan func(dest ...any) error) error {
		e := &ResponseAutoEntry{}
		if err := scan(&e.ID, &e.CreatedAt, &e.DeviceID, &e.OrgID, &e.Kind, &e.Source, &e.SourceName, &e.Account, &e.Alert,
			&e.Outcome, &e.Reason, &e.ActionID, &e.Until); err != nil {
			return err
		}
		out = append(out, e)
		return nil
	})
	return out, err
}

func (r *responseStore) DeleteResponseAutoBefore(before time.Time) (int64, error) {
	return r.b.exec(`DELETE FROM device_response_auto WHERE created_at < ?`, before.UTC().Format(time.RFC3339Nano))
}

// cutText keeps at most n bytes of s, on a rune boundary.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func (r *responseStore) UpdateResponseAuto(e *ResponseAutoEntry) error {
	_, err := r.b.exec(`UPDATE device_response_auto SET outcome = ?, reason = ?, action_id = ?, until = ? WHERE id = ?`,
		e.Outcome, cutText(e.Reason, 300), e.ActionID, e.Until, e.ID)
	return err
}

func (r *responseStore) CountResponseAutoGroup(kinds, outcomes []string, source string, since time.Time, upTo int64) (int, error) {
	return r.countResponseAuto(kinds, outcomes, source, nil, since, upTo)
}

func (r *responseStore) CountResponseAutoOrg(kinds, outcomes []string, source, orgID string, since time.Time, upTo int64) (int, error) {
	return r.countResponseAuto(kinds, outcomes, source, &orgID, since, upTo)
}

// countResponseAuto counts the entries of a source, "" for every one, and
// of an organization, nil for all.
func (r *responseStore) countResponseAuto(kinds, outcomes []string, source string, orgID *string, since time.Time, upTo int64) (int, error) {
	if len(kinds) == 0 || len(outcomes) == 0 {
		return 0, nil
	}
	q := `SELECT COUNT(*) FROM device_response_auto WHERE kind IN (` + inList(len(kinds)) + `) AND outcome IN (` + inList(len(outcomes)) +
		`) AND created_at >= ?`
	var args []any
	for _, k := range kinds {
		args = append(args, k)
	}
	for _, o := range outcomes {
		args = append(args, o)
	}
	args = append(args, since.UTC().Format(time.RFC3339Nano))
	if source != "" {
		q += ` AND source = ?`
		args = append(args, source)
	}
	if orgID != nil {
		q += ` AND org_id = ?`
		args = append(args, *orgID)
	}
	if upTo > 0 {
		q += ` AND id <= ?`
		args = append(args, upTo)
	}
	n := 0
	err := r.b.each(q, args, func(scan func(dest ...any) error) error { return scan(&n) })
	return n, err
}

func (r *responseStore) GetResponseAutoByAction(actionID string) (*ResponseAutoEntry, error) {
	if actionID == "" {
		return nil, nil
	}
	var out *ResponseAutoEntry
	err := r.b.each(`SELECT `+responseAutoColumns+` FROM device_response_auto WHERE action_id = ? AND outcome IN ('issued', 'lifted')
		ORDER BY id DESC LIMIT 1`, []any{actionID}, func(scan func(dest ...any) error) error {
		e := &ResponseAutoEntry{}
		if err := scan(&e.ID, &e.CreatedAt, &e.DeviceID, &e.OrgID, &e.Kind, &e.Source, &e.SourceName, &e.Account, &e.Alert,
			&e.Outcome, &e.Reason, &e.ActionID, &e.Until); err != nil {
			return err
		}
		out = e
		return nil
	})
	return out, err
}

func (r *responseStore) ListResponseAutoEnded(kind string, now time.Time, limit int) ([]*ResponseAutoEntry, error) {
	if limit <= 0 {
		limit = 500
	}
	out := []*ResponseAutoEntry{}
	err := r.b.each(`SELECT `+responseAutoColumns+` FROM device_response_auto WHERE kind = ? AND outcome = 'issued' AND until <> ''
		AND until <= ? ORDER BY until LIMIT ?`, []any{kind, now.UTC().Format(time.RFC3339), int64(limit)},
		func(scan func(dest ...any) error) error {
			e := &ResponseAutoEntry{}
			if err := scan(&e.ID, &e.CreatedAt, &e.DeviceID, &e.OrgID, &e.Kind, &e.Source, &e.SourceName, &e.Account, &e.Alert,
				&e.Outcome, &e.Reason, &e.ActionID, &e.Until); err != nil {
				return err
			}
			out = append(out, e)
			return nil
		})
	return out, err
}

func (r *responseStore) RecentAddressUse(ip string, since time.Time) (devices, clients int, err error) {
	want := net.ParseIP(ip)
	if want == nil {
		return 0, 0, nil
	}
	same := func(v string) bool {
		v = strings.TrimSpace(v)
		if host, _, err := net.SplitHostPort(v); err == nil {
			v = host
		}
		got := net.ParseIP(strings.Trim(v, "[]"))
		return got != nil && got.Equal(want)
	}
	text := want.String()
	// Each device once: its current address and the ones it left within
	// the window
	seenDevices := map[string]bool{}
	err = r.b.each(`SELECT id, ip, last_online FROM peers WHERE ip = ? OR ip LIKE ? OR ip LIKE ?`, []any{text, text + ":%", "[" + text + "]:%"},
		func(scan func(dest ...any) error) error {
			var id, addr string
			var seen any
			if err := scan(&id, &addr, &seen); err != nil {
				return err
			}
			if t, ok := anyTime(seen); ok && !t.Before(since) && same(addr) {
				seenDevices[id] = true
			}
			return nil
		})
	if err != nil {
		return 0, 0, err
	}
	err = r.b.each(`SELECT device_id, ip, last_seen FROM device_response_addresses WHERE ip = ? OR ip LIKE ? OR ip LIKE ?`,
		[]any{text, text + ":%", "[" + text + "]:%"},
		func(scan func(dest ...any) error) error {
			var id, addr, seen string
			if err := scan(&id, &addr, &seen); err != nil {
				return err
			}
			if t, ok := anyTime(seen); ok && !t.Before(since) && same(addr) {
				seenDevices[id] = true
			}
			return nil
		})
	if err != nil {
		return 0, 0, err
	}
	devices = len(seenDevices)
	err = r.b.each(`SELECT ip_address, last_used FROM client_sessions WHERE ip_address = ?`, []any{text},
		func(scan func(dest ...any) error) error {
			var addr string
			var seen any
			if err := scan(&addr, &seen); err != nil {
				return err
			}
			if t, ok := anyTime(seen); ok && !t.Before(since) && same(addr) {
				clients++
			}
			return nil
		})
	return devices, clients, err
}

// anyTime reads a time the engines store differently: a time from
// PostgreSQL, a text from SQLite (RFC 3339 or "2006-01-02 15:04:05").
func anyTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x, true
	case []byte:
		return anyTime(string(x))
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04:05.999999999-07:00"} {
			if t, err := time.Parse(layout, strings.TrimSpace(x)); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// PruneAddressHistory runs on every fleet tick and almost never finds an
// address to forget. It reads first: on SQLite a delete waits for the
// file's write lock, and every API request waits behind it on the one
// connection, while a read in WAL mode doesn't wait.
func (r *responseStore) PruneAddressHistory(before time.Time) error {
	cut := before.UTC().Format(time.RFC3339)
	old := false
	if err := r.b.each(`SELECT 1 FROM device_response_addresses WHERE last_seen < ? LIMIT 1`, []any{cut},
		func(func(dest ...any) error) error { old = true; return nil }); err != nil || !old {
		return err
	}
	_, err := r.b.exec(`DELETE FROM device_response_addresses WHERE last_seen < ?`, cut)
	return err
}
