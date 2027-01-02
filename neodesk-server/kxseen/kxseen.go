// Package kxseen keeps, per device, the key exchange version it last ran
// with this server, so Settings, Joining can say which devices a higher
// minimum key exchange version would shut out before an admin sets it.
//
// The server learns the version two ways:
//
//   - signal: the device's own secure channel to the signal server (an app
//     that keeps its signal connection over TCP or WebSocket, or that asked
//     for a session as the controller). The version is what the handshake
//     ran.
//   - app: the newest version a NeoDesk app speaks, which it sends in its
//     sealed heartbeat (kx_version). The heartbeat is signed with the
//     device's key, so only the device can say it.
//
// A device that registers over UDP and never did either has no entry: the
// server has not seen which version it speaks. Each entry is a
// server_config row kx_seen_<device id> holding JSON, as the pending
// devices are kept, so no table changes.
package kxseen

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// Prefix starts the server_config key of each device's entry.
const Prefix = "kx_seen_"

// Sources of an entry.
const (
	SourceSignal = "signal"
	SourceApp    = "app"
)

// refreshAfter is how old an unchanged entry gets before a new sighting
// writes it again, so seen_at stays close to the last connection without a
// database write per message.
const refreshAfter = time.Hour

// Store is the part of the database the book needs.
type Store interface {
	GetConfig(key string) (string, error)
	SetConfig(key, value string) error
	ListConfigByPrefix(prefix string) ([]db.ServerConfig, error)
}

// Seen is one device's entry.
type Seen struct {
	DeviceID string    `json:"-"`
	Version  uint32    `json:"version"`
	Source   string    `json:"source"`
	SeenAt   time.Time `json:"seen_at"`
}

// Book records sightings. The zero value and a nil Book record nothing.
type Book struct {
	store Store
	now   func() time.Time

	mu      sync.Mutex
	written map[string]Seen
}

// New returns a book that keeps its entries in store.
func New(store Store) *Book {
	return &Book{store: store, now: time.Now, written: map[string]Seen{}}
}

// Note records that deviceID ran (signal) or speaks (app) version. It
// writes when the version changed or when the last write is older than an
// hour, so a device that both reports and connects doesn't write twice.
func (b *Book) Note(deviceID string, version uint32, source string) {
	if b == nil || b.store == nil || deviceID == "" {
		return
	}
	now := b.now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	last, ok := b.written[deviceID]
	if !ok {
		if stored, found := b.read(deviceID); found {
			last, ok = stored, true
		}
	}
	if ok && last.Version == version && now.Sub(last.SeenAt) < refreshAfter {
		return
	}
	entry := Seen{DeviceID: deviceID, Version: version, Source: source, SeenAt: now}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := b.store.SetConfig(Prefix+deviceID, string(raw)); err != nil {
		return
	}
	b.written[deviceID] = entry
}

func (b *Book) read(deviceID string) (Seen, bool) {
	raw, err := b.store.GetConfig(Prefix + deviceID)
	if err != nil || raw == "" {
		return Seen{}, false
	}
	var s Seen
	if json.Unmarshal([]byte(raw), &s) != nil {
		return Seen{}, false
	}
	s.DeviceID = deviceID
	return s, true
}

// All returns every entry, keyed by device ID.
func (b *Book) All() (map[string]Seen, error) {
	out := map[string]Seen{}
	if b == nil || b.store == nil {
		return out, nil
	}
	rows, err := b.store.ListConfigByPrefix(Prefix)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		// LIKE takes _ for any letter: keep the rows that start with the prefix
		if !strings.HasPrefix(row.Key, Prefix) {
			continue
		}
		var s Seen
		if json.Unmarshal([]byte(row.Value), &s) != nil {
			continue
		}
		s.DeviceID = strings.TrimPrefix(row.Key, Prefix)
		out[s.DeviceID] = s
	}
	return out, nil
}
