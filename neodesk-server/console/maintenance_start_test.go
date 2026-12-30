package console

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

func TestFleetTaskDoneChecksOpenRunsAndLatestFinish(t *testing.T) {
	var queries []string
	var body string
	client := goapi.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))

	body = `{"success":true,"runs":[{"status":"success","finished_at":"2026-12-30T11:01:00Z"},{"status":"pending"}]}`
	if _, done := fleetTaskDone(context.Background(), client, "42"); done {
		t.Fatal("reported done while an older-batch run is pending")
	}
	if len(queries) != 1 || queries[0] != "include_open=1" {
		t.Fatalf("query = %v, want [include_open=1]", queries)
	}

	body = `{"success":true,"last_finished_at":"2026-12-30T11:30:00Z","runs":[{"status":"success","finished_at":"2026-12-30T11:01:00Z"}]}`
	at, done := fleetTaskDone(context.Background(), client, "42")
	want := time.Date(2026, 12, 30, 11, 30, 0, 0, time.UTC)
	if !done || !at.Equal(want) {
		t.Fatalf("done=%v at=%v, want true %v", done, at, want)
	}
}
