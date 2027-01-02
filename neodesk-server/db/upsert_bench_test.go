package db

import (
	"path/filepath"
	"testing"
)

// BenchmarkUpsertKnownPeer times the hot path: a known device's heartbeat,
// which updates its row (no new row, no former-ID look). Used to check that
// wrapping UpsertPeer in one transaction did not slow heartbeats.
func BenchmarkUpsertKnownPeer(b *testing.B) {
	store, err := OpenSQLite(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(); err != nil {
		b.Fatal(err)
	}
	p := &Peer{ID: "BENCHDEV1", UUID: "uuid-bench", PK: []byte("key-bench"), Status: "ONLINE", IP: "198.51.100.2"}
	if err := store.UpsertPeer(p); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.UpsertPeer(p); err != nil {
			b.Fatal(err)
		}
	}
}
