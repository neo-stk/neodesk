package integrations

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// A delivery is recorded and sent once whatever the receiver answers: text
// that is cut inside a letter, text in another encoding or a NUL byte, which
// PostgreSQL refuses in a text.
func TestADeliveryIsSentOnceWhateverTheAnswerHolds(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		for name, c := range map[string]struct{ answer, want string }{
			"cut inside a letter": {"x" + strings.Repeat("ж", 2000), "x" + strings.Repeat("ж", 499)},
			"another encoding":    {"gr\xfc\xdfe", "gr�e"},
			"a NUL byte":          {"a\x00b", "ab"},
		} {
			sent := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent++
				_, _ = io.WriteString(w, c.answer)
			}))
			clk := &clock{t: time.Unix(1_800_000_000, 0)}
			s := newService(t, db, clk, &audit{})
			tg, _ := webhook(t, s, srv.URL, AlertRaised)
			s.Emit(context.Background(), Event{Type: AlertRaised})
			for range 4 {
				step(s)
				clk.add(time.Hour)
			}
			srv.Close()
			ds, err := s.Deliveries(context.Background(), tg.ID, 10)
			if err != nil || len(ds) != 1 {
				t.Fatalf("%s: deliveries %v %v", name, ds, err)
			}
			if sent != 1 || ds[0].Status != StatusSucceeded || ds[0].ResponseExcerpt != c.want {
				t.Errorf("%s: sent %d times, %s with %.60q, want once and %.60q", name, sent, ds[0].Status, ds[0].ResponseExcerpt, c.want)
			}
		}
	})
}
