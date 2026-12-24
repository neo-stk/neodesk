package telemetrykeys

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
)

// memStore is server_config and server_private with the database's semantics,
// one map since no key is in both. onWrite runs
// before a write and can fail it.
type memStore struct {
	mu      sync.Mutex
	rows    map[string]string
	onWrite func(key string) error
}

func newStore() *memStore { return &memStore{rows: map[string]string{}} }

func (m *memStore) GetConfig(key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rows[key], nil
}

func (m *memStore) GetPrivate(key string) (string, error) { return m.GetConfig(key) }

func (m *memStore) CompareAndSwapPrivate(key, expected, replacement string) (bool, error) {
	return m.CompareAndSwapConfig(key, expected, replacement)
}

func (m *memStore) InsertPrivate(key, value string) (bool, error) {
	return m.write(key, value, func(_ string, there bool) bool { return !there })
}

func (m *memStore) CompareAndSwapConfig(key, expected, replacement string) (bool, error) {
	return m.write(key, replacement, func(now string, there bool) bool { return there && now == expected })
}

func (m *memStore) write(key, value string, when func(string, bool) bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.onWrite != nil {
		if err := m.onWrite(key); err != nil {
			return false, err
		}
	}
	if now, there := m.rows[key]; !when(now, there) {
		return false, nil
	}
	m.rows[key] = value
	return true, nil
}

func newVault(t *testing.T) *devicevault.Vault {
	t.Helper()
	v, err := devicevault.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type clock struct{ at time.Time }

func (c *clock) add(d time.Duration) { c.at = c.at.Add(d) }

func ringAt(store Store, vault Sealer, c *clock) *Ring {
	r := newRing(store, vault)
	r.now = func() time.Time { return c.at }
	return r
}

func open(t *testing.T, store Store, vault Sealer, c *clock) *Ring {
	t.Helper()
	r := ringAt(store, vault, c)
	if err := r.Refresh(); err != nil {
		t.Fatal(err)
	}
	return r
}

func current(t *testing.T, r *Ring) Key {
	t.Helper()
	key, ok := r.Current()
	if !ok {
		t.Fatal("no key to publish")
	}
	return key
}

func refresh(t *testing.T, r *Ring) {
	t.Helper()
	if err := r.Refresh(); err != nil {
		t.Fatal(err)
	}
}

func oldInstall() (*memStore, string, Key) {
	var private [32]byte
	private[3] = 7
	plain := base64.StdEncoding.EncodeToString(private[:])
	store := newStore()
	store.rows[LegacyKey] = plain
	return store, plain, newKey(private)
}

func TestKeyOfAnOlderVersionMovesOnce(t *testing.T) {
	store, plain, old := oldInstall()
	vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}

	r := open(t, store, vault, c)
	if current(t, r) != old {
		t.Fatal("the apps' key is not the published one after the move")
	}
	for key, value := range store.rows {
		if strings.Contains(value, plain) {
			t.Fatalf("%s still holds the key in plain text", key)
		}
	}
	if current(t, open(t, store, vault, c)) != old {
		t.Fatal("the next start publishes another key")
	}

	// Old backups hold it, so it is replaced after a day already
	c.add(MovedPeriod)
	refresh(t, r)
	if current(t, r) == old {
		t.Fatal("the moved key was not replaced")
	}
	if _, ok := r.Find(old.ID); !ok {
		t.Fatal("the moved key opens nothing during its grace")
	}
	c.add(Grace)
	refresh(t, r)
	if _, ok := r.Find(old.ID); ok {
		t.Fatal("the moved key is still there after its grace")
	}
}

func TestStartThatStopsHalfwayThroughTheMove(t *testing.T) {
	for _, stopAt := range []string{StoreKey, LegacyKey} {
		store, plain, old := oldInstall()
		vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}
		store.onWrite = func(key string) error {
			if key == stopAt {
				return errors.New("stopped")
			}
			return nil
		}
		r := ringAt(store, vault, c)
		if err := r.Refresh(); err == nil {
			t.Fatalf("%s: the failed write went unnoticed", stopAt)
		}
		if store.rows[LegacyKey] != plain {
			t.Fatalf("%s: the key left its old place before the move was done", stopAt)
		}
		store.onWrite = nil
		if current(t, open(t, store, vault, c)) != old || store.rows[LegacyKey] != "" {
			t.Fatalf("%s: the next start did not finish the move", stopAt)
		}
		if n := strings.Count(store.rows[StoreKey], `"id"`); n != 1 {
			t.Fatalf("%s: the row holds %d keys, want 1", stopAt, n)
		}
	}
}

func TestOlderVersionInBetween(t *testing.T) {
	store := newStore()
	vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}
	first := current(t, open(t, store, vault, c))

	// The older version finds no key of its own, makes one and hands it out
	_, plain, handedOut := oldInstall()
	store.rows[LegacyKey] = plain

	// Both open requests. The published one stays: whoever can write the old
	// row must not choose the key the server signs
	r := open(t, store, vault, c)
	if current(t, r) != first || store.rows[LegacyKey] != "" {
		t.Fatal("the key in the old row took the place of the published one")
	}
	if _, ok := r.Find(handedOut.ID); !ok {
		t.Fatal("the key the older version handed out opens nothing")
	}
	c.add(Grace)
	refresh(t, r)
	if _, ok := r.Find(handedOut.ID); ok {
		t.Fatal("the key of the older version is still there after its grace")
	}
}

func TestInstancesAgreeOnTheKeys(t *testing.T) {
	store := newStore()
	vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}
	var wg sync.WaitGroup
	rings := make([]*Ring, 6)
	each := func(f func(i int) error) {
		t.Helper()
		errs := make([]error, len(rings))
		for i := range rings {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = f(i) }()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	each(func(i int) error {
		rings[i] = ringAt(store, vault, c)
		return rings[i].Refresh()
	})
	first := current(t, rings[0])
	c.add(Period)
	each(func(i int) error { return rings[i].Refresh() })
	for i, r := range rings {
		if current(t, r) != current(t, rings[0]) || current(t, r) == first {
			t.Fatalf("instance %d publishes another key", i)
		}
	}
	if n := strings.Count(store.rows[StoreKey], `"id"`); n != 2 {
		t.Fatalf("the row holds %d keys, want the new one and the old one", n)
	}

	// One instance rotates; the others learn the key from the first request
	c.add(Period)
	refresh(t, rings[0])
	if _, ok := rings[1].Find(current(t, rings[0]).ID); !ok {
		t.Fatal("a request sealed to the key another instance made does not open")
	}
}

func TestClockThatRanAheadKeepsNoKeyForYears(t *testing.T) {
	store := newStore()
	vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}
	r := open(t, store, vault, c)
	old := current(t, r)
	const years = 10 * 365 * 24 * time.Hour
	c.add(years)
	refresh(t, r)
	c.add(-years)
	refresh(t, r)
	made := current(t, r)
	c.add(Period)
	refresh(t, r)
	if current(t, r) == made {
		t.Fatal("the key made while the clock was ahead is not replaced")
	}
	c.add(Grace)
	refresh(t, r)
	if _, ok := r.Find(old.ID); ok {
		t.Fatal("the key replaced while the clock was ahead is still there")
	}
}

func TestLostKeyFileMakesANewKey(t *testing.T) {
	store := newStore()
	c := &clock{time.Unix(1_800_000_000, 0)}
	open(t, store, newVault(t), c)

	// Restored without the key file
	vault := newVault(t)
	r := open(t, store, vault, c)
	key := current(t, r)
	if current(t, open(t, store, vault, c)) != key {
		t.Fatal("every start makes another key")
	}
	c.add(Period + Grace)
	refresh(t, r)
	if strings.Contains(store.rows[StoreKey], `"remove_at":0`) || strings.Count(store.rows[StoreKey], `"id"`) > 2 {
		t.Fatalf("the key nobody can open stays: %s", store.rows[StoreKey])
	}
}

func TestWithoutKeyFileNothingIsStored(t *testing.T) {
	store, plain, old := oldInstall()
	r, err := Open(store, nil)
	if err != nil || current(t, r) != old || store.rows[LegacyKey] != plain {
		t.Fatalf("the key of the older version is not used where it is: %v", err)
	}
	fresh := newStore()
	r, err = Open(fresh, nil)
	if _, ok := r.Current(); err != nil || !ok || len(fresh.rows) != 0 {
		t.Fatalf("want a key in memory only, got %v %v", err, fresh.rows)
	}
}

// The hybrid keys renew like the others, in a row of their own.
func TestHybridRing(t *testing.T) {
	store, plain, old := oldInstall()
	vault, c := newVault(t), &clock{time.Unix(1_800_000_000, 0)}
	first, err := OpenHybrid(store, vault)
	if err != nil {
		t.Fatal(err)
	}
	made := current(t, first)
	if made.Hybrid == nil || len(made.ID) != 64 || made.ID == old.ID {
		t.Fatalf("not a hybrid key: %+v", made)
	}
	if store.rows[LegacyKey] != plain || store.rows[StoreKey] != "" {
		t.Fatal("the hybrid ring touched the keys of the other format")
	}
	open(t, store, vault, c)
	again, err := OpenHybrid(store, vault)
	if err != nil || current(t, again).ID != made.ID || !bytes.Equal(current(t, again).Hybrid.PublicKey(), made.Hybrid.PublicKey()) {
		t.Fatalf("the next start has another key (%v)", err)
	}
	again.now = func() time.Time { return time.Now().Add(Period) }
	refresh(t, again)
	if current(t, again).ID == made.ID {
		t.Fatal("the hybrid key is not renewed")
	}
	if _, ok := again.Find(made.ID); !ok {
		t.Fatal("the replaced hybrid key opens nothing during its grace")
	}
	alone, err := OpenHybrid(newStore(), nil)
	if err != nil || current(t, alone).Hybrid == nil {
		t.Fatalf("no key without a key file: %v", err)
	}
}
