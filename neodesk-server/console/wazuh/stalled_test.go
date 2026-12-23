package wazuh

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// While requests wait on a manager that takes connections and never
// answers, the database stays free (#1031): other writes and reads of the
// console, a change of the same connection and its deletion go through at
// once, on SQLite with its one writer and four readers too.
func TestAStalledManagerHoldsNoWrite(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s, f := testService(t, db), newFake(t)
		id := connect(t, s, f).ID
		stall := make(chan struct{})
		arrived := make(chan struct{}, 100)
		f.handle = func(_ http.ResponseWriter, r *http.Request, _ []byte) bool {
			arrived <- struct{}{}
			select {
			case <-stall:
			case <-r.Context().Done():
			}
			return false
		}
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET sync_agents = 1, sync_alerts = 1, sync_sca = 1, sync_vulnerabilities = 1,
			version = '4.14.11' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		waits := map[string]func(){
			"agents sync": func() { _, _ = s.SyncAgentsNow(ctx, id) },
			"alert poll":  func() { _, _ = s.PollAlertsNow(ctx, id) },
			"test":        func() { _, _ = s.Test(ctx, id) },
			"pack status": func() { _, _ = s.PackStatus(ctx, id, true) },
			"sca read":    func() { _, _ = s.ReadSCANow(ctx, id) },
		}
		for range 3 {
			for _, wait := range waits {
				wg.Add(1)
				go func() { defer wg.Done(); wait() }()
			}
		}
		defer func() { cancel(); close(stall); wg.Wait() }()
		for range 2 {
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				t.Fatal("no request reached the manager")
			}
		}
		time.Sleep(500 * time.Millisecond)
		for _, c := range []struct {
			name string
			do   func(ctx context.Context) error
		}{
			{"another write", func(ctx context.Context) error {
				_, err := db.Exec(ctx, `UPDATE organizations SET name = name`)
				return err
			}},
			{"a read", func(ctx context.Context) error { _, err := s.Connections(ctx); return err }},
			{"a change of the connection", func(ctx context.Context) error {
				_, _, err := s.Update(ctx, id, Input{Name: ptr("renamed")})
				return err
			}},
			{"its deletion", func(ctx context.Context) error { _, _, err := s.Delete(ctx, id, AdminLogin{}); return err }},
		} {
			short, done := context.WithTimeout(t.Context(), 4*time.Second)
			start := time.Now()
			if err := c.do(short); err != nil {
				t.Errorf("%s while requests wait on the manager: %v after %s", c.name, err, time.Since(start).Round(time.Millisecond))
			}
			done()
		}
	})
}
