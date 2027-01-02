package inventory

import (
	"context"
	"fmt"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The console keeps its own table of devices, peer, beside the signal
// server's table, peers. An upload writes the info of a device's row in
// peer, if peer has one that is not marked deleted, and writes no other
// row of either table.

// updatePeer is updatePeer(id, {info}): the device's info becomes the
// JSON text.
func updatePeer(ctx context.Context, db *store.DB, id, info string) error {
	if _, err := db.Exec(ctx, "UPDATE peer SET info = ? WHERE id = ?", info, id); err != nil {
		return fmt.Errorf("update the info of device %s: %w", id, err)
	}
	return nil
}
