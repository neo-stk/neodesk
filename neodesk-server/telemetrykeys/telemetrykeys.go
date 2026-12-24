// Package telemetrykeys keeps the keys the apps seal their heartbeats and API
// requests to: a ring of X25519 keys for the first format and one of hybrid
// keys (crypto/hybrid) for the second (docs/hybrid-encryption.md).
//
// The keys of a ring are one row of server_private, StoreKey and HybridKey,
// which every instance of an installation shares and no backup holds. Each private key in it is sealed
// with the key file of the device secrets (crypto/devicevault), so a copy of
// the database holds none that opens anything. An instance needs the same
// key file as the others for that, as it does for saved sign-ins; one with
// another file adds a key of its own and leaves the others alone.
//
// A key is published for Period. After that a new one takes its place, and
// the old one still opens requests for Grace. An app asks for the key once an
// hour, but the clock it counts by stands still while the computer sleeps, so
// one that slept may hold a key that was replaced long ago. After the grace the
// private key is gone, and with it the means to open what was sealed to it. Every change of the row is a compare-and-swap, so
// instances that rotate at the same time end up with one new key.
//
// Servers before this kept one key in plain text in server_config, under
// LegacyKey, and never changed it. That key moves into the row at the first start, stays the
// published one for MovedPeriod (instances that still run the old version
// know no other) and is then replaced, since old backups hold it. An older
// version started later finds LegacyKey empty and makes a key there. It moves
// in as a replaced one, for opening only: the ring has a key to publish.
package telemetrykeys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/curve25519"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

const (
	// StoreKey is the row of server_private with the sealed X25519 keys as
	// JSON, HybridKey the one with the hybrid keys. A version before the
	// second format doesn't touch the latter.
	StoreKey  = "telemetry_keys"
	HybridKey = "telemetry_hybrid_keys"
	// LegacyKey is the row of server_config that held the one key of older
	// versions, in plain base64.
	LegacyKey = "telemetry_x25519_private"
)

// How long keys last.
const (
	// Period is how long a key is the published one.
	Period = 7 * 24 * time.Hour
	// MovedPeriod is how long the key of an older version stays the
	// published one after it moved.
	MovedPeriod = 24 * time.Hour
	// Grace is how long a replaced key still opens requests.
	Grace = 14 * 24 * time.Hour
	// Tick is how often the server calls Refresh.
	Tick = 10 * time.Minute
)

// lookupPause is the least time between two reads of the row for a key id
// this instance doesn't know, so requests that name random ids cost no
// database read each.
const lookupPause = 2 * time.Second

// Store is the part of the database the ring needs.
type Store interface {
	GetPrivate(key string) (string, error)
	// InsertPrivate adds the row unless the key has one, and says whether
	// it did.
	InsertPrivate(key, value string) (bool, error)
	CompareAndSwapPrivate(key, expected, replacement string) (bool, error)
	GetConfig(key string) (string, error)
	CompareAndSwapConfig(key, expected, replacement string) (bool, error)
}

// Sealer seals a private key for the key id it belongs to
// (devicevault.Vault).
type Sealer interface {
	SealTelemetryKey(id, value string) (nonce, ciphertext string, err error)
	OpenTelemetryKey(id, nonce, ciphertext string) (string, error)
}

// Key is one key pair, X25519 or hybrid.
type Key struct {
	// ID is the first 16 hex digits of SHA-256 of an X25519 public key, or
	// all 64 of a hybrid one.
	ID      string
	Public  [32]byte
	Private [32]byte
	// Hybrid is set in the ring of OpenHybrid, and the two above are not.
	Hybrid *hybrid.PrivateKey
}

// secret is what to store of the key, 32 bytes for either kind.
func (k Key) secret() [32]byte {
	if k.Hybrid != nil {
		return [32]byte(k.Hybrid.Seed())
	}
	return k.Private
}

// row is the JSON of StoreKey, the newest key first.
type row struct {
	Version int     `json:"version"`
	Keys    []entry `json:"keys"`
}

// entry is a sealed key. Times are Unix seconds.
type entry struct {
	ID     string `json:"id"`
	Nonce  string `json:"nonce"`
	Sealed string `json:"sealed"`
	// RotateAt is when a new key takes the place of this one.
	RotateAt int64 `json:"rotate_at"`
	// RemoveAt is when a replaced key goes; 0 while it is published.
	RemoveAt int64 `json:"remove_at,omitempty"`
}

// Ring is the installation's keys as this instance knows them.
type Ring struct {
	row string
	// from makes the key of a stored secret
	from func([32]byte) (Key, error)
	// legacy says that the ring takes in the key of older versions
	legacy bool
	store  Store
	sealer Sealer
	now    func() time.Time

	mu      sync.Mutex
	current *Key
	keys    map[string]Key
	readAt  time.Time
	// foreign says the row holds a key this instance can't open, so that is
	// logged once
	foreign bool
}

// Open reads the keys and makes or moves one when that is due. The ring is
// usable also when it returns an error: Refresh tries again.
//
// Without a sealer (the key file can't be made or read) the keys stay out of
// the database: the ring keeps using the key of an older version where it is,
// else one in memory that lasts until the server stops.
func Open(store Store, sealer Sealer) (*Ring, error) {
	r := newRing(store, sealer)
	return r, r.Refresh()
}

func newRing(store Store, sealer Sealer) *Ring {
	return &Ring{
		row: StoreKey, legacy: true, store: store, sealer: sealer, now: time.Now, keys: map[string]Key{},
		from: func(secret [32]byte) (Key, error) { return newKey(secret), nil },
	}
}

// OpenHybrid is Open for the hybrid keys of the second format.
func OpenHybrid(store Store, sealer Sealer) (*Ring, error) {
	r := &Ring{row: HybridKey, store: store, sealer: sealer, now: time.Now, keys: map[string]Key{}, from: newHybridKey}
	return r, r.Refresh()
}

func newHybridKey(seed [32]byte) (Key, error) {
	private, err := hybrid.NewPrivateKey(seed[:])
	if err != nil {
		return Key{}, err
	}
	sum := sha256.Sum256(private.PublicKey())
	return Key{ID: hex.EncodeToString(sum[:]), Hybrid: private}, nil
}

func (r *Ring) generate() (Key, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Key{}, err
	}
	return r.from(secret)
}

// Current is the key to publish, false when there is none.
func (r *Ring) Current() (Key, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current == nil {
		return Key{}, false
	}
	return *r.current, true
}

// Find is the key a request names. Another instance may have made it since
// this one last read the row, so an unknown id reads it again.
func (r *Ring) Find(id string) (Key, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key, ok := r.keys[id]; ok {
		return key, true
	}
	if elapsed := r.now().Sub(r.readAt); elapsed >= 0 && elapsed < lookupPause {
		return Key{}, false
	}
	if err := r.refresh(); err != nil {
		log.Printf("[telemetry] reading the heartbeat keys: %v", err)
	}
	key, ok := r.keys[id]
	return key, ok
}

// Refresh reads the row, does what is due and takes over the result. After
// an error the ring keeps the keys it had.
func (r *Ring) Refresh() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refresh()
}

func (r *Ring) refresh() error {
	r.readAt = r.now()
	if r.sealer == nil {
		return r.withoutSealer()
	}
	// Each lost swap means another instance wrote, which happens a few
	// times at most when several start together
	for range 10 {
		done, err := r.round()
		if done || err != nil {
			return err
		}
	}
	return errors.New("the stored keys keep changing")
}

// round is one read, change and write. It is not done when another instance
// wrote in between.
func (r *Ring) round() (bool, error) {
	raw, err := r.store.GetPrivate(r.row)
	if err != nil {
		return false, err
	}
	var legacy string
	if r.legacy {
		if legacy, err = r.store.GetConfig(LegacyKey); err != nil {
			return false, err
		}
	}
	stored := row{Version: 1}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			return false, fmt.Errorf("the row %s is not readable: %w", r.row, err)
		}
		if stored.Version != 1 {
			return false, fmt.Errorf("the row %s has version %d, this server knows 1", r.row, stored.Version)
		}
	}
	next, open, notes, err := r.step(stored, legacy)
	if err != nil {
		return false, err
	}
	if !slices.Equal(next.Keys, stored.Keys) {
		text, err := json.Marshal(next)
		if err != nil {
			return false, err
		}
		var written bool
		if raw == "" {
			written, err = r.store.InsertPrivate(r.row, string(text))
		} else {
			written, err = r.store.CompareAndSwapPrivate(r.row, raw, string(text))
		}
		if err != nil || !written {
			return false, err
		}
	}
	for _, note := range notes {
		log.Printf("[telemetry] %s", note)
	}
	r.take(next, open)
	// Only now that the row holds it: a start that stops before this line
	// finds both and clears the old one then
	if legacy != "" {
		if _, err := r.store.CompareAndSwapConfig(LegacyKey, legacy, ""); err != nil {
			return false, fmt.Errorf("clear %s: %w", LegacyKey, err)
		}
	}
	return true, nil
}

// step is the row after everything due now, the keys of it this instance can
// open, and what to log once the row is written.
func (r *Ring) step(stored row, legacy string) (row, map[string]Key, []string, error) {
	now := r.now()
	var notes []string
	open := map[string]Key{}
	next := row{Version: 1}
	foreign := false
	for _, e := range stored.Keys {
		removeAt := e.RemoveAt
		// A time further away was set while the clock was ahead
		if removeAt == 0 {
			e.RotateAt = min(e.RotateAt, now.Add(Period).Unix())
		} else {
			removeAt = min(removeAt, now.Add(Grace).Unix())
			e.RemoveAt = removeAt
		}
		key, err := r.open(e)
		if err != nil {
			foreign = true
			// Whoever can open it replaces it in time; nobody can when the
			// key file is gone, and then it goes by itself
			if removeAt == 0 {
				removeAt = time.Unix(e.RotateAt, 0).Add(Grace).Unix()
			}
		}
		if removeAt != 0 && removeAt <= now.Unix() {
			continue
		}
		if err == nil {
			open[e.ID] = key
		}
		next.Keys = append(next.Keys, e)
	}
	if foreign && !r.foreign {
		notes = append(notes, "a stored heartbeat key does not open with this server's .device_vault_key. "+
			"That is normal once after the file was lost; several servers of one installation need the same file")
	}
	r.foreign = foreign

	if legacy != "" {
		private, err := decodeKey(legacy)
		if err != nil {
			notes = append(notes, "the stored heartbeat key of an older version is not readable and was dropped")
		} else if key := newKey(private); !r.has(next, key.ID) {
			// Next to a published key it only opens requests: whoever can
			// write the old row must not choose the key the server signs
			if r.published(next, open) >= 0 {
				if err := r.keep(&next, open, key); err != nil {
					return row{}, nil, nil, err
				}
				notes = append(notes, "took in the heartbeat key an older version made, for opening only")
			} else {
				if err := r.publish(&next, open, key, now.Add(MovedPeriod)); err != nil {
					return row{}, nil, nil, err
				}
				notes = append(notes, "the heartbeat key moved out of the database in plain text; a new one takes its place in a day")
			}
		}
	}

	current := r.published(next, open)
	if current < 0 || next.Keys[current].RotateAt <= now.Unix() {
		key, err := r.generate()
		if err != nil {
			return row{}, nil, nil, err
		}
		if err := r.publish(&next, open, key, now.Add(Period)); err != nil {
			return row{}, nil, nil, err
		}
		if current >= 0 {
			notes = append(notes, "new heartbeat key ("+r.row+"); the previous one opens requests for 14 more days")
		}
	}
	return next, open, notes, nil
}

// publish puts key first and starts the grace of the key it replaces.
func (r *Ring) publish(next *row, open map[string]Key, key Key, rotateAt time.Time) error {
	e, err := r.seal(key)
	if err != nil {
		return err
	}
	if i := r.published(*next, open); i >= 0 {
		next.Keys[i].RemoveAt = r.now().Add(Grace).Unix()
	}
	e.RotateAt = rotateAt.Unix()
	next.Keys = slices.Insert(next.Keys, 0, e)
	open[key.ID] = key
	return nil
}

// keep adds key as a replaced one.
func (r *Ring) keep(next *row, open map[string]Key, key Key) error {
	e, err := r.seal(key)
	if err != nil {
		return err
	}
	e.RotateAt, e.RemoveAt = r.now().Unix(), r.now().Add(Grace).Unix()
	next.Keys = append(next.Keys, e)
	open[key.ID] = key
	return nil
}

func (r *Ring) seal(key Key) (entry, error) {
	secret := key.secret()
	nonce, sealed, err := r.sealer.SealTelemetryKey(key.ID, base64.StdEncoding.EncodeToString(secret[:]))
	return entry{ID: key.ID, Nonce: nonce, Sealed: sealed}, err
}

// published is the index of the key to publish, -1 without one.
func (r *Ring) published(stored row, open map[string]Key) int {
	return slices.IndexFunc(stored.Keys, func(e entry) bool {
		_, ok := open[e.ID]
		return ok && e.RemoveAt == 0
	})
}

func (r *Ring) has(stored row, id string) bool {
	return slices.ContainsFunc(stored.Keys, func(e entry) bool { return e.ID == id })
}

func (r *Ring) open(e entry) (Key, error) {
	// A key this instance has in memory was opened before
	if key, ok := r.keys[e.ID]; ok {
		return key, nil
	}
	text, err := r.sealer.OpenTelemetryKey(e.ID, e.Nonce, e.Sealed)
	if err != nil {
		return Key{}, err
	}
	secret, err := decodeKey(text)
	if err != nil {
		return Key{}, err
	}
	return r.from(secret)
}

func (r *Ring) take(stored row, open map[string]Key) {
	r.keys = open
	r.current = nil
	if i := r.published(stored, open); i >= 0 {
		key := open[stored.Keys[i].ID]
		r.current = &key
	}
}

// withoutSealer uses the key of an older version, or one in memory.
func (r *Ring) withoutSealer() error {
	if r.current != nil {
		return nil
	}
	var legacy string
	var err error
	if r.legacy {
		if legacy, err = r.store.GetConfig(LegacyKey); err != nil {
			return err
		}
	}
	var key Key
	if private, err := decodeKey(legacy); err == nil {
		key = newKey(private)
	} else if key, err = r.generate(); err != nil {
		return err
	}
	r.current = &key
	r.keys = map[string]Key{key.ID: key}
	return nil
}

func decodeKey(text string) ([32]byte, error) {
	var out [32]byte
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(raw) != len(out) {
		return out, errors.New("not a 32-byte key in base64")
	}
	copy(out[:], raw)
	return out, nil
}

func newKey(private [32]byte) Key {
	key := Key{Private: private}
	curve25519.ScalarBaseMult(&key.Public, &key.Private)
	sum := sha256.Sum256(key.Public[:])
	key.ID = hex.EncodeToString(sum[:8])
	return key
}
