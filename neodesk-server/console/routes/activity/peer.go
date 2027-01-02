package activity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/peerrow"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The console keeps its own table of devices, peer, beside the signal
// server's table, peers. The routes name a device by what they find in
// either; they write to neither.

// peerByID returns the device with the id as the console knows it, nil
// when neither table has it: its row in the console's table, unless that
// is marked deleted, else its row in the signal server's table. Nothing
// is written. What goes wrong while reading the signal server's table is
// logged and the device counts as unknown.
func (h *handlers) peerByID(ctx context.Context, id string) (*peerrow.Row, error) {
	p, err := peerrow.Read(ctx, h.db, id)
	if err != nil || p != nil {
		return p, err
	}
	p, err = signalServerPeer(ctx, h.db, id)
	if err != nil {
		// The signal server's table is missing until the server has run
		if message := jsbind.Message(err); !strings.Contains(message, "no such table") && !strings.Contains(message, "does not exist") {
			h.log.Warn("Fallback peers lookup error:", err)
		}
		return nil, nil
	}
	return p, nil
}

// signalServerPeer reads a device in the signal server's table, unless it
// is deleted there: no note, and an info with the hostname the signal
// server has for it.
func signalServerPeer(ctx context.Context, db *store.DB, id string) (*peerrow.Row, error) {
	var hostname jsbind.Cell
	err := db.QueryRow(ctx, "SELECT hostname FROM peers WHERE id = ? AND NOT soft_deleted", id).Scan(&hostname)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look device %s up in the signal server's table: %w", id, err)
	}
	info := `{"hostname":` + hostname.Value().Or(jsbind.String("")).JSON() + `}`
	return &peerrow.Row{Info: sql.NullString{String: info, Valid: true}}, nil
}
