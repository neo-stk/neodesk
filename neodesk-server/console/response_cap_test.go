package console

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The alert of a cap that was hit names what stopped: isolations, or the
// other automatic actions with their own cap.
func TestResponseCapHitNamesItsGroup(t *testing.T) {
	sdb := storetest.Migrated(t)
	w := newWorld(t, setup{db: sdb})
	w.s.ResponseCapHit("Brute force", "rule:7", "D1", "source", "actions", 20)
	w.s.ResponseCapHit("Brute force", "rule:7", "D1", "installation", "isolation", 10)
	w.s.ResponseCapHit("Brute force", "rule:7", "D1", "organization", "isolation", 7)
	rows, err := sdb.Query(context.Background(), `SELECT body FROM integration_events WHERE type = 'alert.raised' ORDER BY created_ms, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var b string
		_ = rows.Scan(&b)
		bodies = append(bodies, b)
	}
	joined := strings.Join(bodies, "\n")
	if len(bodies) != 3 || !strings.Contains(joined, "organization reached its cap of 7 automatic isolations") || !strings.Contains(joined, "Brute force reached its cap of 20 automatic actions an hour") ||
		!strings.Contains(joined, "Automatic actions stopped") || !strings.Contains(joined, "cap of 10 automatic isolations an hour") {
		t.Fatalf("events:\n%s", joined)
	}
}
