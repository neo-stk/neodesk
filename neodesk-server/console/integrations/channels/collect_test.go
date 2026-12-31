package channels

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// collectRig is a service with a clock, two organizations with thirty
// devices each, and the rows moved back in time by pass.
type collectRig struct {
	t  *testing.T
	db *store.DB
	s  *integrations.Service
}

func newCollectRig(t *testing.T, db *store.DB) *collectRig {
	s := service(t, db)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS organizations (id TEXT PRIMARY KEY, name TEXT, slug TEXT)`,
		`CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`,
		`INSERT INTO organizations (id, name, slug) VALUES ('orga', 'A', 'a'), ('orgb', 'B', 'b')`,
	} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ {
		for _, org := range []string{"a", "b"} {
			if _, err := db.Exec(context.Background(), `INSERT INTO org_devices (org_id, device_id) VALUES (?, ?)`, "org"+org, fmt.Sprintf("dev-%s-%02d", org, i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &collectRig{t: t, db: db, s: s}
}

func (r *collectRig) channel(h *hook, kind, org string) *integrations.Target {
	r.t.Helper()
	events := []integrations.Type{integrations.AlertRaised}
	in := integrations.Input{Kind: kind, Name: new("C " + kind + org), Events: &events}
	if kind == integrations.KindWebhook {
		in.URL = &h.srv.URL
	} else {
		in.Settings, in.Secrets = &map[string]any{"language": "en"}, &map[string]string{"webhook_url": h.srv.URL + "/services/T0/B0/x"}
	}
	if org != "" {
		in.ScopeType, in.ScopeID = new(integrations.ScopeOrganization), &org
	}
	tg, _, err := r.s.Create(context.Background(), in, "admin")
	if err != nil {
		r.t.Fatal(err)
	}
	return tg
}

func (r *collectRig) raise(rule, device string) {
	r.s.Emit(context.Background(), integrations.Event{Type: integrations.AlertRaised, Subject: "Rule " + rule, Device: &integrations.Device{ID: device},
		Data: map[string]any{"rule_id": rule, "rule_name": "Rule " + rule, "severity": "warning", "message": "m", "metric": "cpu_usage", "op": "gt", "value": 95.0, "threshold": 90.0}})
}

// settle hands out and sends everything that is due.
func (r *collectRig) settle() {
	for i := 0; i < 12; i++ {
		r.s.Step(context.Background(), nil, nil)
	}
}

// pass lets time go by.
func (r *collectRig) pass(d time.Duration) {
	r.t.Helper()
	for _, q := range []string{`UPDATE integration_deliveries SET next_ms = next_ms - ?`, `UPDATE integration_collected SET created_ms = created_ms - ?`} {
		if _, err := r.db.Exec(context.Background(), q, d.Milliseconds()); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (h *hook) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.bodies...)
}

// Ten alerts of a rule go out one by one, the rest in one message with
// the devices, also when two servers share the database. A channel of one
// organization gets its own devices only, in the list as before it, and
// a webhook gets every alert by itself.
func TestManyAlertsOfARuleComeInOneMessage(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r := newCollectRig(t, db)
		other := service(t, db)
		all, onlyA, hook := newHook(t, http.StatusOK), newHook(t, http.StatusOK), newHook(t, http.StatusOK)
		r.channel(all, KindSlack, "")
		r.channel(onlyA, KindSlack, "orga")
		r.channel(hook, integrations.KindWebhook, "")
		for i := 0; i < 30; i++ {
			r.raise("1", fmt.Sprintf("dev-a-%02d", i))
			r.raise("1", fmt.Sprintf("dev-b-%02d", i))
		}
		r.raise("2", "dev-a-00") // another rule is counted by itself
		r.settle()
		if n := len(all.all()); n != 11 {
			t.Fatalf("%d messages at first, want ten of rule 1 and one of rule 2", n)
		}
		if n := len(hook.all()); n != 61 {
			t.Errorf("the webhook got %d alerts, want all 61", n)
		}
		r.pass(integrations.CollectWindow + time.Second)
		var wg sync.WaitGroup
		for _, s := range []*integrations.Service{r.s, other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 6; i++ {
					s.Step(context.Background(), nil, nil)
				}
			}()
		}
		wg.Wait()
		got := all.all()
		if len(got) != 12 {
			t.Fatalf("%d messages, want one list more", len(got))
		}
		list := got[11]
		if !strings.Contains(list, "More alerts of Rule 1: 50") || !strings.Contains(list, "And 30 more") || strings.Count(list, `\ndev-`) != integrations.CollectListed ||
			!strings.Contains(list, "CPU use (%): 95, above 90") {
			t.Errorf("list %s", list)
		}
		mine := onlyA.all()
		if len(mine) != 12 || !strings.Contains(mine[11], "More alerts of Rule 1: 20") {
			t.Fatalf("the channel of organization A got %d messages, the last %s", len(mine), mine[len(mine)-1])
		}
		for _, body := range mine {
			if strings.Contains(body, "dev-b-") {
				t.Errorf("the channel of organization A reads a device of B: %s", body)
			}
		}
		var open int
		if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM integration_deliveries WHERE status = 'pending'`).Scan(&open); err != nil || open != 0 {
			t.Errorf("%d deliveries still wait (%v)", open, err)
		}
		// once it is quiet again, alerts come one by one
		r.pass(integrations.CollectWindow + time.Second)
		r.raise("1", "dev-a-01")
		r.settle()
		if got := all.all(); len(got) != 13 || strings.Contains(got[12], "More alerts") {
			t.Errorf("%d messages after the flood, want one single alert more", len(got))
		}
	})
}

// A list the service refuses is sent again as the same list, and an alert
// that went out in a list goes out by itself when somebody sends it again.
func TestACollectedListIsSentAgain(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r := newCollectRig(t, db)
		h := newHook(t, http.StatusOK)
		r.channel(h, KindSlack, "")
		for i := 0; i < 13; i++ {
			r.raise("1", fmt.Sprintf("dev-a-%02d", i))
		}
		r.settle()
		h.mu.Lock()
		h.status = http.StatusServiceUnavailable
		h.mu.Unlock()
		r.pass(integrations.CollectWindow + time.Second)
		r.settle()
		h.mu.Lock()
		h.status = http.StatusOK
		h.mu.Unlock()
		r.pass(time.Hour)
		r.settle()
		got := h.all()
		if len(got) != 12 || !strings.Contains(got[10], "More alerts of Rule 1: 3") || got[10] != got[11] {
			t.Fatalf("%d messages, want ten and the same list twice: %q", len(got), got[10:])
		}
		var id string
		if err := db.QueryRow(context.Background(), `SELECT id FROM integration_deliveries WHERE status = 'skipped' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := r.s.Redeliver(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		r.settle()
		if got := h.all(); len(got) != 13 || strings.Contains(got[12], "More alerts") {
			t.Errorf("%d messages after sending one again, want a single alert more", len(got))
		}
	})
}
