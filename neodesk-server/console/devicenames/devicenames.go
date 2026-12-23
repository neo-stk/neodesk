// Package devicenames reads the names people know devices by, for lists
// that hold only their ids.
package devicenames

import (
	"context"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// most is how many ids one query asks for.
const most = 500

// Of returns the devices' names by id: the display name, else the host
// name. A device without one, or that the server doesn't have, is left
// out, as is every one on a database the server never ran on.
func Of(ctx context.Context, db *store.DB, ids []string) map[string]string {
	out := map[string]string{}
	seen := map[string]bool{}
	var args []any
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			args = append(args, id)
		}
	}
	for len(args) > 0 {
		n := min(len(args), most)
		rows, err := db.Query(ctx, `SELECT id, COALESCE(NULLIF(display_name, ''), hostname, '') FROM peers WHERE id IN (`+
			strings.TrimSuffix(strings.Repeat("?, ", n), ", ")+`)`, args[:n]...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var id, name string
			if rows.Scan(&id, &name) == nil && strings.TrimSpace(name) != "" {
				out[id] = strings.TrimSpace(name)
			}
		}
		rows.Close()
		args = args[n:]
	}
	return out
}
