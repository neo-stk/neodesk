package store

import (
	"context"
	"fmt"
)

// installLockClass is the first key of the installation's migration lock,
// the PostgreSQL advisory lock (installLockClass, 0) that the server takes
// around its migrations (cluster.WithMigrationLock, migrateLockClass
// there). The two must stay equal.
const installLockClass = 1851876710

// LockInstallation takes the installation's migration lock on PostgreSQL
// and returns the function that releases it, so instances that start
// together run the console's one-time start steps (tables beside the
// schema, imports, the first account) one after the other. The connection
// that holds the lock leaves the pool, so the steps' own statements find
// one in a pool of any size. On SQLite, which has one instance, it takes
// nothing.
func (d *DB) LockInstallation(ctx context.Context) (unlock func(), err error) {
	if d.dialect != Postgres {
		return func() {}, nil
	}
	pooled, err := d.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take the installation lock: %w", err)
	}
	conn := pooled.Hijack()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, 0)`, installLockClass); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("take the installation lock: %w", err)
	}
	return func() {
		// Closing the connection releases a lock that could not be
		// unlocked
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1, 0)`, installLockClass)
		_ = conn.Close(context.WithoutCancel(ctx))
	}, nil
}
