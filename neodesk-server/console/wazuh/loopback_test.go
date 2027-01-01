package wazuh

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/wait"
)

func TestEventLoopbackStages(t *testing.T) {
	for _, tc := range []struct {
		name, state, stage string
	}{
		{"disabled", "not_sent", "delivery"},
		{"writer failed", "not_sent", "delivery"},
		{"no indexer login", "not_checked", "indexer_login"},
		{"indexer denied", "indexer_unreadable", "indexer"},
		{"timed out", "indexer_unreadable", "indexer"},
		{"failed shard", "indexer_unreadable", "indexer"},
		{"no completed search", "indexer_unreadable", "indexer"},
		{"not found", "not_found", "pipeline"},
		{"last poll expired", "not_found", "pipeline"},
		{"found", "found", "complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			s := testService(t, nil)
			s.o.DataDir = t.TempDir()
			if tc.name == "writer failed" {
				s.o.DataDir = ""
			}
			t.Cleanup(s.closeEventFile)
			q := eventQueue(t, s)
			f := newFake(t)
			c := connect(t, s, f)
			if tc.name != "disabled" {
				// Heartbeats bypass subscription filters and go to the
				// intended target only.
				setEvents(t, s, c.ID, EventInput{Enabled: new(true), Events: &[]integrations.Type{integrations.DeviceOnline}})
			}
			if tc.name == "no indexer login" {
				if _, _, err := s.Update(ctx, c.ID, Input{IndexerPassword: new("")}); err != nil {
					t.Fatal(err)
				}
			}
			var probe atomic.Bool
			var searches atomic.Int32
			f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
				if r.URL.Path != "/wazuh-alerts-*/_search" {
					return false
				}
				if user, _, _ := r.BasicAuth(); user != "neodesk" {
					t.Errorf("search used %q, want the indexer reader", user)
				}
				var req struct {
					Query struct {
						Bool struct {
							Filter []map[string]json.RawMessage
						}
					}
				}
				if err := json.Unmarshal(body, &req); err != nil || len(req.Query.Bool.Filter) != 2 || req.Query.Bool.Filter[1]["range"] == nil {
					t.Errorf("no time range in %s (%v)", body, err)
				}
				isProbe := strings.Contains(string(body), "data.integration")
				if !isProbe && !strings.Contains(string(body), "data.neodesk.event.nonce") {
					t.Errorf("search used no nonce in an exact term: %s", body)
				}
				if isProbe {
					probe.Store(true)
				} else {
					n := searches.Add(1)
					if tc.name == "no completed search" || tc.name == "last poll expired" && n > 1 {
						<-r.Context().Done()
						return true
					}
				}
				switch tc.name {
				case "indexer denied":
					w.WriteHeader(403)
				case "timed out":
					_, _ = w.Write([]byte(`{"timed_out":true,"_shards":{"failed":0},"hits":{"hits":[{}]}}`))
				case "failed shard":
					_, _ = w.Write([]byte(`{"timed_out":false,"_shards":{"failed":1},"hits":{"hits":[{}]}}`))
				default:
					if tc.name == "found" && !isProbe {
						_, _ = w.Write([]byte(`{"timed_out":false,"_shards":{"failed":0},"hits":{"hits":[{"_source":{"agent":{"id":"000"},"location":"/var/lib/neodesk/wazuh/neodesk.json"}}]}}`))
					} else if isProbe {
						_, _ = w.Write([]byte(`{"timed_out":false,"_shards":{"failed":0},"hits":{"hits":[{}]}}`))
					} else {
						_, _ = w.Write([]byte(`{"timed_out":false,"_shards":{"failed":0},"hits":{"hits":[]}}`))
					}
				}
				return true
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				for ctx.Err() == nil {
					q.Step(ctx, nil, nil)
					_ = wait.Sleep(ctx, 10*time.Millisecond)
				}
			}()
			t.Cleanup(func() { stop(); <-stopped })
			pending, err := s.StartEventTest(ctx, c.ID)
			if err != nil || pending.State != "pending" || pending.Stage != "queued" {
				t.Fatalf("start check: %+v (%v)", pending, err)
			}
			repeat, err := s.StartEventTest(ctx, c.ID)
			if err != nil || repeat.CheckedAt != pending.CheckedAt {
				t.Fatalf("duplicate check: %+v (%v)", repeat, err)
			}
			// How long the check looks. "found" ends with the first search. The
			// check for "not_found" looks to the end, so it starts short. When
			// a busy machine didn't get a search through, it looks longer.
			search := 750 * time.Millisecond
			if tc.state == "found" {
				search = 30 * time.Second
			}
			var result LoopbackResult
			for {
				result, err = s.testEvents(ctx, q, c.ID, loopbackTiming{delivery: 30 * time.Second, search: search, poll: 25 * time.Millisecond})
				slow := result.Stage == "indexer" || result.RecentNeoDeskAlerts == nil
				if err != nil || tc.state != "not_found" || !slow || search > 30*time.Second {
					break
				}
				search *= 4
				searches.Store(0)
				if _, err := s.StartEventTest(ctx, c.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil || result.State != tc.state || result.Stage != tc.stage || result.Message == "" {
				t.Fatalf("loopback = %+v (%v), want %s %s", result, err, tc.state, tc.stage)
			}
			recorded, err := s.EventTarget(ctx, c.ID)
			if err != nil || recorded.LastLoopback == nil || recorded.LastLoopback.State != result.State || recorded.LastLoopback.CheckedAt != result.CheckedAt {
				t.Fatalf("stored: %+v (%v)", recorded.LastLoopback, err)
			}
			if tc.state == "not_found" && (!probe.Load() || searches.Load() == 0 || result.RecentNeoDeskAlerts == nil || !*result.RecentNeoDeskAlerts) {
				t.Fatalf("other recent NeoDesk alert should aid diagnosis: %+v", result)
			}
			if tc.name == "found" {
				// The heartbeat's alert says how this installation's events
				// arrive: the ban trusts only alerts that came the same way
				if result.AgentID != "000" || result.Location != "/var/lib/neodesk/wazuh/neodesk.json" ||
					recorded.LastLoopback.AgentID != "000" || recorded.LastLoopback.Location != result.Location {
					t.Fatalf("the heartbeat's transport: %+v, stored %+v", result, recorded.LastLoopback)
				}
				lines := readEventFile(t, s.o.DataDir)
				if len(lines) != 1 || checkedFields(t, lines[0])["event"].(map[string]any)["nonce"] == "" || result.Delay <= 0 {
					t.Fatalf("heartbeat was not encoded in file: %+v (%v)", result, lines)
				}
			}
			if ids, err := s.dueLoopbacks(ctx); len(ids) != 0 || err != nil {
				t.Fatalf("recent test should satisfy the hourly check: %v (%v)", ids, err)
			}
		})
	}
}
