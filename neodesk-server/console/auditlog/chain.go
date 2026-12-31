package auditlog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The chain makes changes to the audit log visible. Every entry is sealed:
// it gets the next number of the chain (chain_seq), the hash of the entry
// before it (prev_hash) and its own hash (entry_hash), a SHA-256 over its
// content and prev_hash. chain_user_id keeps the account that acted as it
// was when the entry was sealed: PostgreSQL empties user_id when the
// account is deleted (ON DELETE SET NULL), which is no change to the entry.
// chain_device is the device the entry is about, NULL for none. It decides
// which accounts see the entry (View), so the hash covers it.
//
// Entries are sealed in one transaction with their insert, under a lock
// that makes every writer of every instance wait for the one before it,
// so the chain's order is the order the entries were written. Rows that
// came in another way (an older backup, the merge of an old auth.db, a
// command that writes the table itself, the entries from before the chain
// existed) are sealed in the order of their id the next time anything is
// sealed.
//
// Erasing an account's personal data takes the person out of entries
// that are sealed already. It marks each entry it changes (chain_redacted):
// Verify still checks that such an entry keeps its place in the chain, and
// the entries after it keep their hashes, but it doesn't check its content
// against its hash. Report.Redacted counts them.
//
// Retention deletes the oldest entries only, and keeps the number and
// hash of the last one it deleted in audit_chain: the first entry left
// must follow it. Verify walks the chain and names the first entry that
// doesn't fit.

// ChainVersion is the first element of the text an entry's hash is made
// over. A change to what the hash covers gets a new version.
const ChainVersion = "neodesk-audit-1"

// ChainVersionDevice is that of an entry with a device (chain_device). An
// entry without one keeps ChainVersion, as did every entry before there
// were devices, so taking the device off an entry, giving it another one or
// giving one to an entry that had none changes what its hash must be.
const ChainVersionDevice = "neodesk-audit-2"

var chainTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS audit_chain (
			id INTEGER PRIMARY KEY,
			anchor_seq INTEGER NOT NULL DEFAULT 0,
			anchor_hash TEXT NOT NULL DEFAULT '',
			updated_ms INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS audit_chain (
			id INTEGER PRIMARY KEY,
			anchor_seq BIGINT NOT NULL DEFAULT 0,
			anchor_hash TEXT NOT NULL DEFAULT '',
			updated_ms BIGINT NOT NULL DEFAULT 0
		)`},
	// audit_refs: the device and organization an entry is about, by its
	// chain number, for the integrations, beside the chain and not covered
	// by its hashes (refs.go)
	{`CREATE TABLE IF NOT EXISTS audit_refs (
			seq INTEGER PRIMARY KEY,
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS audit_refs (
			seq BIGINT PRIMARY KEY,
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT NOT NULL DEFAULT ''
		)`},
}

var chainColumns = []struct{ name, sqlite, postgres string }{
	{"chain_seq", "INTEGER", "BIGINT"},
	{"prev_hash", "TEXT", "TEXT"},
	{"entry_hash", "TEXT", "TEXT"},
	{"chain_user_id", "INTEGER", "BIGINT"},
	{"chain_redacted", "INTEGER", "INTEGER"},
	{"chain_device", "TEXT", "TEXT"},
}

// chainLockKey is the PostgreSQL advisory lock every writer of the chain
// holds for its transaction ("NDAUDIT" and a 1).
const chainLockKey = 0x4e4441554449_5401

// chained remembers per database whether audit_log has the chain's
// columns: Ensure adds them at the console's start; a database without
// them (a test that made only the table) gets plain inserts.
var chained sync.Map // *store.DB -> bool

// Ensure adds the chain's columns to audit_log and creates audit_chain.
// Running it again changes nothing. Entries already there are sealed by
// the next Seal.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, c := range chainColumns {
		has, err := hasColumn(ctx, db, "audit_log", c.name)
		if err != nil {
			return fmt.Errorf("audit chain: %w", err)
		}
		if has {
			continue
		}
		ddl := "ALTER TABLE audit_log ADD COLUMN " + db.Pick("", "IF NOT EXISTS ") + c.name + " " + db.Pick(c.sqlite, c.postgres)
		if _, err := db.Exec(ctx, ddl); err != nil {
			return fmt.Errorf("audit chain: %w", err)
		}
	}
	for _, t := range chainTables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("audit chain: %w", err)
		}
	}
	// The source of an entry that follows from another system's data (an
	// alert raised from Wazuh): beside the chain like the references
	if has, err := hasColumn(ctx, db, "audit_refs", "source"); err != nil {
		return fmt.Errorf("audit chain: %w", err)
	} else if !has {
		if _, err := db.Exec(ctx, "ALTER TABLE audit_refs ADD COLUMN "+db.Pick("", "IF NOT EXISTS ")+"source TEXT NOT NULL DEFAULT ''"); err != nil {
			if again, _ := hasColumn(ctx, db, "audit_refs", "source"); !again {
				return fmt.Errorf("audit chain: %w", err)
			}
		}
	}
	if _, err := db.Exec(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_log_chain ON audit_log(chain_seq)`); err != nil {
		return fmt.Errorf("audit chain: %w", err)
	}
	// What an account limited to some devices reads (View) by
	for _, index := range []string{
		`CREATE INDEX IF NOT EXISTS idx_audit_log_device ON audit_log(chain_device) WHERE chain_device IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_audit_log_user ON audit_log(user_id)`,
	} {
		if _, err := db.Exec(ctx, index); err != nil {
			return fmt.Errorf("audit chain: %w", err)
		}
	}
	chained.Store(db, true)
	return nil
}

func hasColumn(ctx context.Context, db *store.DB, table, column string) (bool, error) {
	var n int
	var err error
	if db.IsPostgres() {
		err = db.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`, table, column).Scan(&n)
	} else {
		err = db.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	}
	return n > 0, err
}

// isChained reports whether db's audit_log has the chain's columns.
func isChained(ctx context.Context, db *store.DB) bool {
	if v, ok := chained.Load(db); ok {
		return v.(bool)
	}
	// the last column Ensure adds
	has, err := hasColumn(ctx, db, "audit_log", chainColumns[len(chainColumns)-1].name)
	if err != nil {
		return false
	}
	chained.Store(db, has)
	return has
}

// lockChain makes the transaction the only writer of the chain until it
// ends. SQLite's write transactions are immediate, so the lock is held
// from their start.
func lockChain(ctx context.Context, tx *store.Tx) error {
	if tx.Dialect() != store.Postgres {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(?)`, int64(chainLockKey))
	return err
}

// Link is the end of a chain: the number and hash of the last entry.
type Link struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// head is the last sealed entry, or the anchor retention left when there
// is none; the gap of a repair (gap.go) when that is later.
func head(ctx context.Context, q store.Querier) (Link, error) {
	var l Link
	err := q.QueryRow(ctx, `SELECT chain_seq, entry_hash FROM audit_log WHERE chain_seq IS NOT NULL ORDER BY chain_seq DESC LIMIT 1`).Scan(&l.Seq, &l.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		l, err = anchor(ctx, q)
	}
	if err != nil {
		return l, err
	}
	all, err := gaps(ctx, q)
	if err != nil {
		return l, err
	}
	for _, g := range all {
		if g.Seq >= l.Seq {
			l = g.Link
		}
	}
	return l, nil
}

func anchor(ctx context.Context, q store.Querier) (Link, error) {
	var l Link
	err := q.QueryRow(ctx, `SELECT anchor_seq, anchor_hash FROM audit_chain WHERE id = 1`).Scan(&l.Seq, &l.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, nil
	}
	return l, err
}

// Stored is an audit entry as the table holds it, with its place in the
// chain.
type Stored struct {
	ID           int64   `json:"id"`
	CreatedAt    string  `json:"created_at"`
	UserID       *int64  `json:"user_id"`
	Action       string  `json:"action"`
	Details      *string `json:"details"`
	IP           *string `json:"ip_address"`
	TargetUserID *int64  `json:"target_user_id"`
	Seq          int64   `json:"seq"`
	PrevHash     string  `json:"prev_hash"`
	Hash         string  `json:"hash"`
	// ChainUserID is the account that acted when the entry was sealed.
	ChainUserID *int64 `json:"-"`
	// Redacted is set when an erasure of personal data changed the entry
	// after it was written.
	Redacted bool `json:"-"`
	// Device is the device the entry is about, nil for none.
	Device *string `json:"device_id,omitempty"`
}

const storedColumns = `id, created_at, user_id, action, details, ip_address, target_user_id, chain_seq, prev_hash, entry_hash, chain_user_id, chain_redacted, chain_device`

func scanStored(row interface{ Scan(...any) error }) (Stored, error) {
	var s Stored
	var created any
	var user, target, seq, chainUser, redacted sql.NullInt64
	var details, ip, prev, hash, device sql.NullString
	if err := row.Scan(&s.ID, &created, &user, &s.Action, &details, &ip, &target, &seq, &prev, &hash, &chainUser, &redacted, &device); err != nil {
		return s, err
	}
	s.Redacted = redacted.Valid && redacted.Int64 != 0
	s.CreatedAt = TimeText(created)
	s.UserID, s.TargetUserID, s.ChainUserID = nullInt(user), nullInt(target), nullInt(chainUser)
	s.Details, s.IP, s.Device = nullString(details), nullString(ip), nullString(device)
	s.Seq, s.PrevHash, s.Hash = seq.Int64, prev.String, hash.String
	return s, nil
}

func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// TimeText is created_at as the hash covers it: UTC with six digits of
// the second, "2026-11-29T10:04:05.000000Z", whichever way the database
// gave it (text on SQLite, a time on PostgreSQL). Text that is no time is
// taken as it is.
func TimeText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case time.Time:
		return t.UTC().Format(chainTime)
	case []byte:
		return TimeText(string(t))
	case string:
		for _, layout := range []string{"2006-01-02 15:04:05.999999999", time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00"} {
			if at, err := time.Parse(layout, t); err == nil {
				return at.UTC().Format(chainTime)
			}
		}
		return t
	default:
		return fmt.Sprint(t)
	}
}

const chainTime = "2006-01-02T15:04:05.000000Z"

// EntryHash is the hash of an entry: the hex SHA-256 of the JSON list
// [ChainVersion, seq, id, created_at, user, action, details, ip, target,
// prev_hash], where user is the account that acted when the entry was
// sealed and the values that are NULL are null.
func EntryHash(seq, id int64, createdAt string, user *int64, action string, details, ip *string, target *int64, prev string) string {
	return hashOf(ChainVersion, seq, id, createdAt, user, action, details, ip, target, prev)
}

// EntryHashDevice is the hash of an entry about a device: that of the list
// [ChainVersionDevice, seq, id, created_at, user, action, details, ip,
// target, device, prev_hash].
func EntryHashDevice(seq, id int64, createdAt string, user *int64, action string, details, ip *string, target *int64, device, prev string) string {
	return hashOf(ChainVersionDevice, seq, id, createdAt, user, action, details, ip, target, device, prev)
}

func hashOf(list ...any) string {
	b, _ := json.Marshal(list)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s Stored) expectedHash() string {
	if s.Device != nil {
		return EntryHashDevice(s.Seq, s.ID, s.CreatedAt, s.ChainUserID, s.Action, s.Details, s.IP, s.TargetUserID, *s.Device, s.PrevHash)
	}
	return EntryHash(s.Seq, s.ID, s.CreatedAt, s.ChainUserID, s.Action, s.Details, s.IP, s.TargetUserID, s.PrevHash)
}

// sealPending seals up to limit entries that have no place in the chain
// yet, oldest id first, after h. It returns the new head.
func sealPending(ctx context.Context, tx *store.Tx, h Link, limit int) (Link, int, error) {
	rows, err := tx.Query(ctx, `SELECT `+storedColumns+` FROM audit_log WHERE chain_seq IS NULL ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return h, 0, err
	}
	var pending []Stored
	for rows.Next() {
		s, err := scanStored(rows)
		if err != nil {
			rows.Close()
			return h, 0, err
		}
		pending = append(pending, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return h, 0, err
	}
	for _, s := range pending {
		if h, err = sealOne(ctx, tx, s, h); err != nil {
			return h, 0, err
		}
	}
	return h, len(pending), nil
}

func sealOne(ctx context.Context, tx *store.Tx, s Stored, h Link) (Link, error) {
	s.Seq, s.PrevHash, s.ChainUserID = h.Seq+1, h.Hash, s.UserID
	s.Hash = s.expectedHash()
	if _, err := tx.Exec(ctx, `UPDATE audit_log SET chain_seq = ?, prev_hash = ?, entry_hash = ?, chain_user_id = ?, chain_device = ? WHERE id = ?`,
		s.Seq, s.PrevHash, s.Hash, s.ChainUserID, s.Device, s.ID); err != nil {
		return h, err
	}
	return Link{Seq: s.Seq, Hash: s.Hash}, nil
}

// pendingPerWrite is how many unsealed rows a write seals before its own.
const pendingPerWrite = 200

// writeChained inserts an entry and seals it in one transaction under the
// chain's lock, after the rows that wait to be sealed. It returns the
// entry as stored.
func writeChained(ctx context.Context, db *store.DB, query string, args []any, refs Refs) (Stored, error) {
	var out Stored
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if err := lockChain(ctx, tx); err != nil {
			return err
		}
		h, err := head(ctx, tx)
		if err != nil {
			return err
		}
		if h, _, err = sealPending(ctx, tx, h, pendingPerWrite); err != nil {
			return err
		}
		id, err := tx.Insert(ctx, query, args...)
		if err != nil {
			return err
		}
		s, err := scanStored(tx.QueryRow(ctx, `SELECT `+storedColumns+` FROM audit_log WHERE id = ?`, id))
		if err != nil {
			return err
		}
		if s.Seq == 0 {
			if refs.DeviceID != "" {
				s.Device = &refs.DeviceID
			}
			sealed, err := sealOne(ctx, tx, s, h)
			if err != nil {
				return err
			}
			s.Seq = sealed.Seq
		}
		if refs.empty() {
			// A log that was emptied starts its numbers again: what is
			// there under this one belongs to an entry that is gone
			if _, err := tx.Exec(ctx, `DELETE FROM audit_refs WHERE seq = ?`, s.Seq); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `INSERT INTO audit_refs (seq, device_id, org_id, source) VALUES (?, ?, ?, ?)
				ON CONFLICT (seq) DO UPDATE SET device_id = excluded.device_id, org_id = excluded.org_id, source = excluded.source`,
				s.Seq, refs.DeviceID, refs.OrgID, refs.Source); err != nil {
				return err
			}
		}
		out = s
		return nil
	})
	if err != nil {
		return out, err
	}
	// read it back as sealed
	if s, err := scanStored(db.QueryRow(ctx, `SELECT `+storedColumns+` FROM audit_log WHERE id = ?`, out.ID)); err == nil {
		out = s
	}
	return out, nil
}

// Seal seals every entry that has no place in the chain yet, oldest id
// first, in batches. It returns how many it sealed. A database without
// the chain's columns seals nothing.
func Seal(ctx context.Context, db *store.DB) (int, error) {
	if !isChained(ctx, db) {
		return 0, nil
	}
	total := 0
	for {
		// nothing waits: no write transaction, which on SQLite would hold
		// the file's write lock for every other writer
		var one int
		err := db.QueryRow(ctx, `SELECT 1 FROM audit_log WHERE chain_seq IS NULL LIMIT 1`).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return total, nil
		}
		if err != nil {
			return total, fmt.Errorf("seal the audit log: %w", err)
		}
		n := 0
		err = db.InTx(ctx, func(tx *store.Tx) error {
			if err := lockChain(ctx, tx); err != nil {
				return err
			}
			h, err := head(ctx, tx)
			if err != nil {
				return err
			}
			_, n, err = sealPending(ctx, tx, h, 1000)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("seal the audit log: %w", err)
		}
		total += n
		if n < 1000 {
			return total, nil
		}
	}
}

// Problem is the first entry of the chain that doesn't fit.
type Problem struct {
	// ID and Seq name the entry: its id in audit_log and its place in the
	// chain.
	ID  int64 `json:"id"`
	Seq int64 `json:"seq"`
	// Reason is "changed" (its content or hash isn't what was sealed),
	// "missing_before" (the entry before it in the chain is gone or was
	// replaced), "account_changed" (the account that acted is another
	// one) or "out_of_order" (its number repeats or goes back).
	Reason string `json:"reason"`
	// Message says it in a sentence.
	Message string `json:"message"`
}

// Report is what Verify found.
type Report struct {
	OK bool `json:"ok"`
	// Checked is how many entries were checked.
	Checked int64 `json:"checked"`
	// Sealed is how many entries were sealed before the check.
	Sealed int `json:"sealed"`
	// First and Last are the chain numbers of the first and last entry
	// checked, 0 when there is none.
	First int64 `json:"first_seq"`
	Last  int64 `json:"last_seq"`
	// Anchor is where retention left the chain: the first entry must
	// follow it.
	Anchor Link `json:"anchor"`
	// Redacted is how many of the checked entries an erasure of personal
	// data changed: their place in the chain is checked, their content
	// isn't.
	Redacted int64 `json:"redacted,omitempty"`
	// Gaps are the places where a repair of the database emptied the log:
	// the entries before them are lost, or came back from a backup.
	Gaps []Gap `json:"gaps,omitempty"`
	// Head is the last entry's number and hash. Note it somewhere else to
	// prove later that nothing after it was rewritten.
	Head    Link     `json:"head"`
	Problem *Problem `json:"problem,omitempty"`
}

// ErrNotChained is the error of Verify on a database whose audit log has
// no chain.
var ErrNotChained = errors.New("the audit log has no hash chain on this database")

// Verify seals what waits to be sealed and then walks the chain from the
// anchor to the last entry: every entry must follow the one before it
// (the next number, the hash of that one as prev_hash) and its hash must
// be the hash of its content. It stops at the first entry that doesn't
// fit and names it.
func Verify(ctx context.Context, db *store.DB) (Report, error) {
	var rep Report
	if !isChained(ctx, db) {
		return rep, ErrNotChained
	}
	sealed, err := Seal(ctx, db)
	if err != nil {
		return rep, err
	}
	start, err := anchor(ctx, db)
	if err != nil {
		return rep, err
	}
	rep, err = verifyFrom(ctx, db, start)
	rep.Sealed = sealed
	return rep, err
}

// verifyFrom is walk from the anchor start, and again from the new anchor
// when the walk finds a problem and the retention deleted entries
// meanwhile: then the gap is its own.
func verifyFrom(ctx context.Context, db *store.DB, start Link) (Report, error) {
	for {
		rep, err := walk(ctx, db, start)
		if err != nil || rep.Problem == nil {
			return rep, err
		}
		now, err := anchor(ctx, db)
		if err != nil {
			rep.Problem = nil
			return rep, err
		}
		if now == start {
			return rep, nil
		}
		start = now
	}
}

// walk checks every entry after start, up to the first that doesn't fit.
func walk(ctx context.Context, db *store.DB, start Link) (Report, error) {
	rep := Report{Anchor: start}
	prev := start
	after := int64(-1 << 62)
	repaired, err := gaps(ctx, db)
	if err != nil {
		return rep, err
	}
	for {
		rows, err := db.Query(ctx, `SELECT `+storedColumns+` FROM audit_log WHERE chain_seq IS NOT NULL AND chain_seq > ? ORDER BY chain_seq LIMIT 1000`, after)
		if err != nil {
			return rep, err
		}
		var batch []Stored
		for rows.Next() {
			s, err := scanStored(rows)
			if err != nil {
				rows.Close()
				return rep, err
			}
			batch = append(batch, s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rep, err
		}
		for _, s := range batch {
			if g, ok := repaired[s.Seq-1]; ok && g.Seq >= prev.Seq && s.PrevHash == g.Hash {
				rep.Gaps = append(rep.Gaps, g)
				prev = g.Link
			}
			p, err := check(ctx, db, s, prev)
			if err != nil {
				return rep, err
			}
			if p != nil {
				rep.Problem = p
				return rep, nil
			}
			if rep.First == 0 {
				rep.First = s.Seq
			}
			rep.Last = s.Seq
			rep.Checked++
			if s.Redacted {
				rep.Redacted++
			}
			prev = Link{Seq: s.Seq, Hash: s.Hash}
			after = s.Seq
		}
		if len(batch) < 1000 {
			break
		}
	}
	rep.Head = prev
	rep.OK = true
	return rep, nil
}

// check reports how s doesn't follow prev, nil when it does.
func check(ctx context.Context, db *store.DB, s Stored, prev Link) (*Problem, error) {
	p := &Problem{ID: s.ID, Seq: s.Seq}
	switch {
	case s.Seq <= prev.Seq:
		p.Reason = "out_of_order"
		p.Message = "Entry " + chainNum(s.ID) + " has chain number " + chainNum(s.Seq) + ", which isn't after " + chainNum(prev.Seq) + "."
	case s.Seq != prev.Seq+1 || s.PrevHash != prev.Hash:
		p.Reason = "missing_before"
		p.Message = "Entry " + chainNum(s.ID) + " (chain number " + chainNum(s.Seq) + ") doesn't follow the entry before it: an entry before it was removed or changed."
	case !s.Redacted && s.Hash != s.expectedHash():
		p.Reason = "changed"
		p.Message = "Entry " + chainNum(s.ID) + " (chain number " + chainNum(s.Seq) + ") was changed after it was written."
	default:
		if same, err := sameAccount(ctx, db, s); err != nil || same {
			return nil, err
		}
		p.Reason = "account_changed"
		p.Message = "Entry " + chainNum(s.ID) + " (chain number " + chainNum(s.Seq) + ") names another account than it was written with."
	}
	return p, nil
}

// sameAccount reports whether user_id is still the account the entry was
// sealed with, or empty because that account was deleted.
func sameAccount(ctx context.Context, db *store.DB, s Stored) (bool, error) {
	switch {
	case s.ChainUserID == nil:
		return s.UserID == nil, nil
	case s.UserID != nil:
		return *s.UserID == *s.ChainUserID, nil
	}
	var one int
	err := db.QueryRow(ctx, `SELECT 1 FROM users WHERE id = ?`, *s.ChainUserID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return false, err
}

func chainNum(n int64) string { return strconv.FormatInt(n, 10) }

// Prune deletes the entries older than days, by the database's clock, and
// keeps the chain checkable: only the oldest entries go, up to the last
// one before the first entry that is younger, and the number and hash of
// the last deleted entry become the anchor. days 0 or less deletes
// nothing. It returns how many entries it deleted.
func Prune(ctx context.Context, db *store.DB, days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	older := db.Pick("created_at < datetime('now', '-"+strconv.Itoa(days)+" days')",
		"created_at < NOW() - INTERVAL '"+strconv.Itoa(days)+" days'")
	// The hourly run almost always finds nothing to delete, and a delete
	// or a transaction takes the console's one write connection on SQLite:
	// what may go is asked on a read connection first.
	if !isChained(ctx, db) {
		if found, err := db.WorthWriting(ctx, `SELECT 1 FROM audit_log WHERE `+older+` LIMIT 1`); err != nil || !found {
			return 0, err
		}
		res, err := db.Exec(ctx, `DELETE FROM audit_log WHERE `+older)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return n, nil
	}
	if _, err := Seal(ctx, db); err != nil {
		return 0, err
	}
	// On SQLite a read connection looks first, so an idle run leaves the
	// file's one writer alone; on PostgreSQL the transaction's own look is
	// the only one, as before
	if !db.IsPostgres() {
		if _, ok, err := pruneEnd(ctx, db, older); err != nil || !ok {
			if err != nil {
				return 0, fmt.Errorf("prune the audit log: %w", err)
			}
			return 0, nil
		}
	}
	var deleted int64
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if err := lockChain(ctx, tx); err != nil {
			return err
		}
		last, ok, err := pruneEnd(ctx, tx, older)
		if err != nil || !ok {
			return err
		}
		var hash string
		if err := tx.QueryRow(ctx, `SELECT entry_hash FROM audit_log WHERE chain_seq = ?`, last).Scan(&hash); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, `DELETE FROM audit_log WHERE chain_seq IS NOT NULL AND chain_seq <= ?`, last)
		if err != nil {
			return err
		}
		deleted, _ = res.RowsAffected()
		if _, err := tx.Exec(ctx, `DELETE FROM audit_refs WHERE seq <= ?`, last); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM audit_chain WHERE id >= ? AND anchor_seq < ?`, firstGap, last); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_chain (id, anchor_seq, anchor_hash, updated_ms) VALUES (1, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET anchor_seq = excluded.anchor_seq, anchor_hash = excluded.anchor_hash, updated_ms = excluded.updated_ms`,
			last, hash, time.Now().UnixMilli())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune the audit log: %w", err)
	}
	return deleted, nil
}

// pruneEnd is the last entry of the chain a prune deletes, the one before
// the first entry that stays; ok is false when it is not past the anchor
// and there is nothing to delete.
func pruneEnd(ctx context.Context, q store.Querier, older string) (last int64, ok bool, err error) {
	a, err := anchor(ctx, q)
	if err != nil {
		return 0, false, err
	}
	var keep sql.NullInt64
	if err := q.QueryRow(ctx, `SELECT MIN(chain_seq) FROM audit_log WHERE chain_seq IS NOT NULL AND NOT (`+older+`)`).Scan(&keep); err != nil {
		return 0, false, err
	}
	var end sql.NullInt64
	query := `SELECT MAX(chain_seq) FROM audit_log WHERE chain_seq IS NOT NULL`
	args := []any{}
	if keep.Valid {
		query += ` AND chain_seq < ?`
		args = append(args, keep.Int64)
	}
	if err := q.QueryRow(ctx, query, args...).Scan(&end); err != nil {
		return 0, false, err
	}
	if !end.Valid || end.Int64 <= a.Seq {
		return 0, false, nil
	}
	return end.Int64, true, nil
}

// Entries reads the sealed entries after seq in the chain's order, at
// most limit.
func Entries(ctx context.Context, db *store.DB, after int64, limit int) ([]Stored, error) {
	rows, err := db.Query(ctx, `SELECT `+storedColumns+` FROM audit_log WHERE chain_seq IS NOT NULL AND chain_seq > ? ORDER BY chain_seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stored
	for rows.Next() {
		s, err := scanStored(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Head is the chain's last link: the last sealed entry, or the anchor.
func Head(ctx context.Context, db *store.DB) (Link, error) {
	if !isChained(ctx, db) {
		return Link{}, ErrNotChained
	}
	return head(ctx, db)
}
