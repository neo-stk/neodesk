package scaling

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The settings rows of the two lists.
const (
	keyRelays = "scaling_relay_nodes"
	keyRules  = "scaling_assignment_rules"
)

// getSetting reads a row of the settings table. ok is false when the row
// is missing or its value is NULL.
func getSetting(ctx context.Context, db store.Querier, key string) (value string, ok bool, err error) {
	var stored sql.NullString
	err = db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read setting %s: %w", key, err)
	}
	return stored.String, stored.Valid, nil
}

// setSetting writes a row of the settings table and stamps it with the
// database's clock.
func setSetting(ctx context.Context, db store.Querier, key, value string) error {
	now := db.Pick("datetime('now')", "NOW()")
	_, err := db.Exec(ctx, "INSERT INTO settings (key, value, updated_at) VALUES (?, ?, "+now+") "+
		"ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = "+now, key, value)
	if err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}
	return nil
}

// listLockKey is the PostgreSQL advisory lock a write of the lists holds
// for its transaction ("NDSCALE").
const listLockKey = 0x4e445343414c45

// refused is why a write changes nothing: the status and the text of its
// answer.
type refused struct {
	status int
	text   string
}

func (e refused) Error() string { return e.text }

// change reads the list, lets edit change it and stores what edit returns,
// one write at a time over all servers of an installation: two at once would
// store two lists and the second would replace the first. Nothing is stored
// when edit returns an error.
func (h *handlers) change(ctx context.Context, key string, edit func(items []any) ([]any, error)) error {
	return h.db.InTx(ctx, func(tx *store.Tx) error {
		// SQLite has one write transaction at a time anyway
		if tx.Dialect() == store.Postgres {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(?)", int64(listLockKey)); err != nil {
				return fmt.Errorf("lock setting %s: %w", key, err)
			}
		}
		items, err := load(ctx, tx, key)
		if err != nil {
			return err
		}
		if items, err = edit(items); err != nil {
			return err
		}
		text, _ := list(items).MarshalJSON()
		return setSetting(ctx, tx, key, string(text))
	})
}

// failWrite answers a write that change refused or that failed, which is
// logged as what and answered with failure.
func (h *handlers) failWrite(w http.ResponseWriter, r *http.Request, err error, what, failure string) {
	var no refused
	if errors.As(err, &no) {
		kit.FailText(w, r, no.status, no.text)
		return
	}
	h.log.Error("[Scaling] "+what+":", err)
	kit.FailText(w, r, http.StatusInternalServerError, failure)
}

func (h *handlers) load(ctx context.Context, key string) ([]any, error) {
	return load(ctx, h.db, key)
}

// load reads a stored list. A row that is missing or empty is an empty
// list; a value that is no JSON array, or a failed read, is an error, so
// that no write replaces a list it could not read.
func load(ctx context.Context, db store.Querier, key string) ([]any, error) {
	raw, ok, err := getSetting(ctx, db, key)
	if err != nil {
		return nil, err
	}
	if !ok || raw == "" {
		return []any{}, nil
	}
	items, err := parseArray(raw)
	if err == nil && items == nil {
		err = errors.New("no list")
	}
	if err != nil {
		return nil, fmt.Errorf("read setting %s: %w", key, err)
	}
	return items, nil
}
