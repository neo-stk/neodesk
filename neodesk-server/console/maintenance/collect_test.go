package maintenance

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Thirty devices that go offline at once send ten mails and one list with
// the other twenty, once, also when two instances sweep; and the alerts
// don't show as recorded in quiet hours or held.
func TestManyAlertsOfARuleComeInOneMail(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().UTC()
		c := &clock{t: now}
		f := &fleet{}
		var off []*goapi.Object
		for i := 0; i < 30; i++ {
			off = append(off, offlineSince(fmt.Sprintf("PC%06d", i), now.Add(-time.Hour)))
		}
		f.set(off...)
		r := newRig(t, db, c, f)
		var mu sync.Mutex
		var lists []*Summary
		r.svc.o.Summary = func(context.Context, *Summary) error {
			t.Error("the channels collect by themselves")
			return nil
		}
		r.svc.o.SummaryMail = func(_ context.Context, s *Summary, addr string) error {
			mu.Lock()
			defer mu.Unlock()
			if addr != "ops@example.com" || !s.Collected {
				t.Errorf("a list for %q, collected %v", addr, s.Collected)
			}
			lists = append(lists, s)
			return nil
		}
		r.sweep(t)
		if n := r.mail.n.Load(); n != integrations.CollectAfter {
			t.Fatalf("%d mails, want %d", n, integrations.CollectAfter)
		}
		if got := alertRows(t, db); len(got) != 30 {
			t.Fatalf("%d alerts, want all 30 written", len(got))
		}
		r.svc.Sweep(context.Background())
		if len(lists) != 0 {
			t.Fatal("a list before its time")
		}
		c.set(now.Add(integrations.CollectWindow + time.Minute))
		other := newRig(t, db, c, f)
		other.svc.o.Summary, other.svc.o.SummaryMail = r.svc.o.Summary, r.svc.o.SummaryMail
		var wg sync.WaitGroup
		for _, s := range []*Service{r.svc, other.svc} {
			wg.Add(1)
			go func() { defer wg.Done(); s.Sweep(context.Background()) }()
		}
		wg.Wait()
		r.svc.Sweep(context.Background())
		if len(lists) != 1 || len(lists[0].Items) != 20 {
			t.Fatalf("lists %+v, want one with the other 20", lists)
		}
	})
}
