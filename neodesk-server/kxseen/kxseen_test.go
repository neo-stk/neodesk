package kxseen

import (
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

type memStore struct {
	rows   map[string]string
	writes int
}

func (m *memStore) GetConfig(key string) (string, error) { return m.rows[key], nil }
func (m *memStore) SetConfig(key, value string) error {
	m.rows[key] = value
	m.writes++
	return nil
}
func (m *memStore) ListConfigByPrefix(prefix string) ([]db.ServerConfig, error) {
	var out []db.ServerConfig
	for k, v := range m.rows {
		// LIKE's _ matches any letter, as the databases do
		if len(k) >= len(prefix) && strings.EqualFold(strings.ReplaceAll(k[:len(prefix)], "X", "_"), prefix) {
			out = append(out, db.ServerConfig{Key: k, Value: v})
		}
	}
	return out, nil
}

// A sighting writes when the version changes or an hour passed, not on
// every message; an entry survives a new book (a restart).
func TestTheBookWritesOnChangeAndHourly(t *testing.T) {
	store := &memStore{rows: map[string]string{}}
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	b := New(store)
	b.now = func() time.Time { return now }

	b.Note("PC1", 0, SourceSignal)
	b.Note("PC1", 0, SourceSignal)
	b.Note("PC1", 0, SourceApp)
	if store.writes != 1 {
		t.Fatalf("writes %d, want 1", store.writes)
	}
	b.Note("PC1", 1, SourceApp)
	if store.writes != 2 {
		t.Fatalf("a new version wrote %d times in all, want 2", store.writes)
	}
	now = now.Add(61 * time.Minute)
	b.Note("PC1", 1, SourceApp)
	if store.writes != 3 {
		t.Fatalf("an hour later: %d writes, want 3", store.writes)
	}

	restarted := New(store)
	restarted.now = func() time.Time { return now.Add(time.Minute) }
	restarted.Note("PC1", 1, SourceApp)
	if store.writes != 3 {
		t.Fatalf("a restart wrote an unchanged entry: %d writes", store.writes)
	}
	all, _ := restarted.All()
	if s := all["PC1"]; s.Version != 1 || s.Source != SourceApp || !s.SeenAt.Equal(now) {
		t.Fatalf("entry %+v", s)
	}
}

// Rows LIKE matches through its _ wildcard but that don't start with the
// prefix are not entries, and a nil book notes and lists nothing.
func TestTheBookReadsOnlyItsRows(t *testing.T) {
	store := &memStore{rows: map[string]string{
		"kxXseen_PC9": `{"version":0}`,
		"kx_seen_PC2": `{"version":0,"source":"signal","seen_at":"2026-12-04T10:00:00Z"}`,
		"kx_seen_PC3": `not json`,
	}}
	all, err := New(store).All()
	if err != nil || len(all) != 1 || all["PC2"].Version != 0 || all["PC2"].DeviceID != "PC2" {
		t.Fatalf("All = %+v, %v", all, err)
	}
	var nilBook *Book
	nilBook.Note("PC1", 0, SourceSignal)
	if got, err := nilBook.All(); err != nil || len(got) != 0 {
		t.Fatalf("nil book: %+v %v", got, err)
	}
}
