package users

import (
	"context"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// SetBeforeErase sets the hook that runs after the checks of an erasure
// and before the erasure itself; nil removes it.
func SetBeforeErase(fn func(*http.Request)) { beforeErase = fn }

// RenameLikeNode renames an account, with what keys on its name, past the
// refusal of a name another account has in another letter case, as Node
// did: the replay writes what Node's request wrote (#398).
func RenameLikeNode(ctx context.Context, db *store.DB, id int64, name string) (old string, err error) {
	err = db.InTx(ctx, func(tx *store.Tx) error {
		var cell jsbind.Cell
		if err := tx.QueryRow(ctx, `SELECT username FROM users WHERE id = ?`, id).Scan(&cell); err != nil {
			return err
		}
		old = cell.Value().ToString()
		if _, err := tx.Exec(ctx, `UPDATE users SET username = ? WHERE id = ?`, name, id); err != nil {
			return err
		}
		return renameCascade(ctx, tx, db.Shape().Table("address_books").Has("username"), cell.Value(), name)
	})
	return old, err
}
