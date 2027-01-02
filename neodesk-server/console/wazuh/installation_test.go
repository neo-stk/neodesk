package wazuh

import (
	"testing"

	"github.com/google/uuid"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

func TestInstallationIDConcurrentCreation(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		first := testService(t, db)
		second := New(first.o)
		start := make(chan struct{})
		type result struct {
			id  string
			err error
		}
		results := make(chan result, 2)
		for _, service := range []*Service{first, second} {
			go func() {
				<-start
				id, err := service.installationID(t.Context())
				results <- result{id, err}
			}()
		}
		close(start)
		a, b := <-results, <-results
		id, err := uuid.Parse(a.id)
		if a.err != nil || b.err != nil || err != nil || id.Version() != 4 || a.id != b.id {
			t.Fatalf("nodes chose different or invalid IDs: %+v %+v", a, b)
		}
		var persisted string
		if err := db.QueryRow(t.Context(), "SELECT value FROM settings WHERE key = ?", installationIDKey).Scan(&persisted); err != nil || persisted != a.id {
			t.Fatalf("stored installation ID = %q (%v), want %q", persisted, err, a.id)
		}
	})
}
