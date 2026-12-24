package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditView is what an account limited to some devices reads of the server
// events and of the apps' reports: the entries about its devices and about
// itself. A nil view reads every entry, the zero value none. The console's
// own log has the same rule (console/auditlog.View).
//
// It goes by the columns only: device, account and by_account of the
// events, host_id and account of the reports. Entries from before those
// columns have none and are left out.
type AuditView struct {
	// Account is the account's name, "" for none.
	Account string
	// Since is when the account was made: entries about an earlier account
	// of the same name are not its own. Zero for no limit.
	Since time.Time
	// Devices are the IDs of the devices it sees, those they had before
	// among them.
	Devices []string
}

type auditViewKey struct{}

// WithAuditView returns a context with the view of the account an
// in-process request to the API server reads the log for.
func WithAuditView(ctx context.Context, v *AuditView) context.Context {
	return context.WithValue(ctx, auditViewKey{}, v)
}

// AuditViewFrom is the view WithAuditView put into ctx; false without one.
func AuditViewFrom(ctx context.Context) (*AuditView, bool) {
	v, ok := ctx.Value(auditViewKey{}).(*AuditView)
	return v, ok
}

// Sees reports whether the view reads an entry about device or about one of
// the accounts, recorded at that time.
func (v *AuditView) Sees(device string, at time.Time, accounts ...string) bool {
	if v == nil {
		return true
	}
	if device != "" {
		for _, id := range v.Devices {
			if id == device {
				return true
			}
		}
	}
	if v.Account == "" || at.Before(v.Since) {
		return false
	}
	for _, account := range accounts {
		if account == v.Account {
			return true
		}
	}
	return false
}

// Where is the condition that keeps what the view reads, with "?"
// placeholders, and its arguments: rows whose device column names one of
// the devices or whose accounts columns name the account. "" for nil.
func (v *AuditView) Where(postgres bool, device string, accounts ...string) (string, []any) {
	if v == nil {
		return "", nil
	}
	// Rows about no device have "" there
	ids := make([]string, 0, len(v.Devices))
	for _, id := range v.Devices {
		if id != "" {
			ids = append(ids, id)
		}
	}
	list, _ := json.Marshal(ids)
	among := ` IN (SELECT value FROM json_each(?))`
	if postgres {
		// An array, not a subquery: under OR only that uses the index
		among = ` = ANY(ARRAY(SELECT jsonb_array_elements_text(?::jsonb)))`
	}
	conditions := []string{device + among}
	args := []any{string(list)}
	if v.Account != "" {
		since := ""
		var at any
		if !v.Since.IsZero() {
			since = ` AND created_at >= ?`
			if at = v.Since.UTC(); !postgres {
				at = v.Since.UTC().Format("2006-01-02 15:04:05")
			}
		}
		for _, column := range accounts {
			conditions = append(conditions, `(`+column+` = ?`+since+`)`)
			if args = append(args, v.Account); since != "" {
				args = append(args, at)
			}
		}
	}
	return `(` + strings.Join(conditions, ` OR `) + `)`, args
}

// formerIDs follows the ID changes back: old_id IN (...) of step, again
// for what it found, until there is nothing new.
func formerIDs(ids []string, step func(list string) ([]string, error)) ([]string, error) {
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	var out []string
	for next := ids; len(next) > 0; {
		list, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		found, err := step(string(list))
		if err != nil {
			return nil, fmt.Errorf("db: former device IDs: %w", err)
		}
		next = nil
		for _, id := range found {
			if id != "" && !known[id] {
				known[id] = true
				next = append(next, id)
			}
		}
		out = append(out, next...)
	}
	return out, nil
}

// FormerPeerIDs returns the IDs the devices had before theirs was changed.
func (s *SQLiteDB) FormerPeerIDs(ids []string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return formerIDs(ids, func(list string) ([]string, error) {
		rows, err := s.db.Query(`SELECT DISTINCT old_id FROM id_change_history WHERE new_id IN (SELECT value FROM json_each(?))`, list)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	})
}

// FormerPeerIDs returns the IDs the devices had before theirs was changed.
func (pg *PostgresDB) FormerPeerIDs(ids []string) ([]string, error) {
	return formerIDs(ids, func(list string) ([]string, error) {
		rows, err := pg.pool.Query(pg.ctx, `SELECT DISTINCT old_id FROM id_change_history WHERE new_id = ANY(ARRAY(SELECT jsonb_array_elements_text($1::jsonb)))`, list)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}
