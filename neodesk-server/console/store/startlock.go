package store

import (
	"context"
	"fmt"

	"github.com/neo-stk/neodesk/neodesk-server/cluster"
)

// LockInstallation takes the installation's migration lock on PostgreSQL
// (cluster.LockInstallation, which the server takes around its
// migrations) and returns the function that releases it, so instances that
// start together run the console's one-time start steps (tables beside the
// schema, imports, the first account) one after the other. On SQLite,
// which has one instance, it takes nothing.
func (d *DB) LockInstallation(ctx context.Context) (unlock func(), err error) {
	unlock, err = cluster.LockInstallation(ctx, d.pool)
	if err != nil {
		return nil, fmt.Errorf("take the installation lock: %w", err)
	}
	return unlock, nil
}
