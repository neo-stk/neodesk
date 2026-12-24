package api

import (
	"encoding/json"
	"testing"
)

// The "app deleted" flag is written only when an approved service reports
// it. A waiting service's word is ignored, the flag carries the time it was
// first seen, a later false clears it, and so does the app's own heartbeat.
func TestAppMissingTakenOnlyFromApprovedService(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)

	// A waiting service says the app is gone: nothing is stored.
	if got := ask(service.seal(1, map[string]any{"app_missing": true}, pub)); got["service_key"] != serviceKeyWaiting {
		t.Fatalf("the first request should wait, got %v", got)
	}
	if missing, _ := srv.appMissing(id); missing {
		t.Fatal("a waiting service marked the app as deleted")
	}

	// Approved, the same report is taken, with the time.
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(service.seal(2, map[string]any{"app_missing": true}, pub))
	missing, since := srv.appMissing(id)
	if !missing || since == "" {
		t.Fatalf("an approved service did not mark the app deleted: missing=%v since=%q", missing, since)
	}

	// A second report keeps the first time.
	ask(service.seal(3, map[string]any{"app_missing": true}, pub))
	if _, again := srv.appMissing(id); again != since {
		t.Fatalf("the time moved: %q then %q", since, again)
	}

	// The service says the app is back: the mark goes.
	ask(service.seal(4, map[string]any{"app_missing": false}, pub))
	if missing, _ := srv.appMissing(id); missing {
		t.Fatal("app_missing false did not clear the mark")
	}

	// Marked again, the app's own sealed heartbeat clears it.
	ask(service.seal(5, map[string]any{"app_missing": true}, pub))
	if missing, _ := srv.appMissing(id); !missing {
		t.Fatal("the mark was not set again")
	}
	postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1, map[string]any{"id": id}, pub))
	if missing, _ := srv.appMissing(id); missing {
		t.Fatal("the app's heartbeat did not clear the mark")
	}
}
