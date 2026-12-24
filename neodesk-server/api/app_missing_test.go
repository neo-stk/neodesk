package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// countingDB counts the writes to the app_missing_ keys, to prove the
// clear on each heartbeat touches the database only when there is a mark.
type countingDB struct {
	db.Database
	sets, deletes int
}

func (c *countingDB) SetConfig(key, value string) error {
	if strings.HasPrefix(key, appMissingConfigPrefix) {
		c.sets++
	}
	return c.Database.SetConfig(key, value)
}

func (c *countingDB) DeleteConfig(key string) error {
	if strings.HasPrefix(key, appMissingConfigPrefix) {
		c.deletes++
	}
	return c.Database.DeleteConfig(key)
}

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

// The clear on each heartbeat writes only when the device carries a mark:
// the common case, no mark, does no database write at all.
func TestAppMissingWritesOnlyWhenNeeded(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	counter := &countingDB{Database: srv.db}
	srv.db = counter
	beat := func(seq uint64) {
		postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, seq, map[string]any{"id": id}, pub))
	}

	// Nothing is marked: heartbeats clear nothing and write nothing.
	for seq := uint64(1); seq <= 5; seq++ {
		beat(seq)
	}
	if counter.deletes != 0 {
		t.Fatalf("cleared %d times with nothing marked", counter.deletes)
	}

	// An approved service marks the device (one write), then a heartbeat
	// clears it once.
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)
	ask(service.seal(1, map[string]any{"app_missing": true}, pub)) // waiting: no write
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(service.seal(2, map[string]any{"app_missing": true}, pub))
	if counter.sets != 1 {
		t.Fatalf("set the mark %d times, want 1", counter.sets)
	}
	beat(6)
	if counter.deletes != 1 {
		t.Fatalf("cleared %d times, want 1", counter.deletes)
	}

	// With the mark gone, more heartbeats write nothing more.
	for seq := uint64(7); seq <= 11; seq++ {
		beat(seq)
	}
	if counter.deletes != 1 {
		t.Fatalf("cleared %d times after the mark was gone, want 1", counter.deletes)
	}
}

// With two servers on one database, a mark one set is cleared by the
// service's report reaching the other, and the first server does not skip a
// later mark because its memory is stale.
func TestAppMissingClearsAcrossServers(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	a := &Server{db: database}
	b := &Server{db: database}
	id := "cmxserver"

	// A marks the device while B is already running and knows nothing of it.
	a.reportAppMissing(id, true)
	if missing, _ := b.appMissing(id); !missing {
		t.Fatal("B does not see A's mark in the database")
	}

	// The service tells B the app is back: B clears the mark although it
	// was never in B's memory.
	b.reportAppMissing(id, false)
	if missing, _ := a.appMissing(id); missing {
		t.Fatal("B did not clear a mark set on A")
	}

	// A must not still think it holds a mark: its next report writes again.
	a.reportAppMissing(id, true)
	if missing, _ := a.appMissing(id); !missing {
		t.Fatal("A skipped the new mark because of stale memory")
	}
}

// A device that no longer lists root_channel_v1 has no service to govern the
// mark, so the app's own heartbeat clears it.
func TestAppMissingHeartbeatWithoutRootChannelClears(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)
	ask(service.seal(1, map[string]any{"app_missing": true}, pub)) // waiting
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(service.seal(2, map[string]any{"app_missing": true}, pub))
	if missing, _ := srv.appMissing(id); !missing {
		t.Fatal("the service did not mark the app deleted")
	}
	// A heartbeat that lists no capabilities clears it.
	postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1, map[string]any{"id": id}, pub))
	if missing, _ := srv.appMissing(id); missing {
		t.Fatal("a heartbeat without root_channel_v1 did not clear the mark")
	}
}

// On a managed Mac, root's stand-in app sends the app's heartbeats while the
// real app is gone. Such a heartbeat still lists root_channel_v1, so it must
// not clear the mark: only the service's report does.
func TestAppMissingHeartbeatWithRootChannelKeepsMark(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)
	ask(service.seal(1, map[string]any{"app_missing": true}, pub)) // waiting
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(service.seal(2, map[string]any{"app_missing": true}, pub))
	// A heartbeat that still lists root_channel_v1 leaves the mark alone.
	postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1,
		map[string]any{"id": id, "capabilities": []string{CapRootChannel}}, pub))
	if missing, _ := srv.appMissing(id); !missing {
		t.Fatal("a heartbeat with root_channel_v1 wrongly cleared the mark")
	}
	// The service's own report still clears it at once.
	ask(service.seal(3, map[string]any{"app_missing": false}, pub))
	if missing, _ := srv.appMissing(id); missing {
		t.Fatal("the service's false report did not clear the mark")
	}
}

// A repeated true report keeps the first time it was seen, so "Noticed ..."
// does not start over.
func TestAppMissingRepeatedReportKeepsTheTime(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)
	ask(service.seal(1, map[string]any{"app_missing": true}, pub)) // waiting
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(service.seal(2, map[string]any{"app_missing": true}, pub))
	_, since := srv.appMissing(id)
	if since == "" {
		t.Fatal("the first report did not set a time")
	}
	ask(service.seal(3, map[string]any{"app_missing": true}, pub))
	if _, again := srv.appMissing(id); again != since {
		t.Fatalf("a repeated true moved the time: %q then %q", since, again)
	}
}
