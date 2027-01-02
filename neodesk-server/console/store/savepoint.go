package store

import (
	"context"
	"errors"
)

// InSavepoint runs fn in a savepoint, which is rolled back when fn fails,
// so that the transaction goes on. Savepoints of this function nest.
func InSavepoint(ctx context.Context, tx *Tx, fn func() error) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT in_savepoint`); err != nil {
		return err
	}
	if err := fn(); err != nil {
		if _, rerr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT in_savepoint`); rerr != nil {
			return errors.Join(err, rerr)
		}
		_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT in_savepoint`)
		return err
	}
	_, err := tx.Exec(ctx, `RELEASE SAVEPOINT in_savepoint`)
	return err
}
