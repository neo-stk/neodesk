package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"
)

// The minimum key exchange version (Settings, Joining, Oldest key
// exchange). Version 0 is RustDesk's original scheme with one key for both
// directions of a session, version 1 one key per direction (#728), version 2
// adds a quantum-safe exchange (#729), which only the NeoDesk apps from
// crypto.Kx2Apps on have. At a
// minimum above 0:
//
//   - the signal server answers a secure channel that runs an older
//     version with a refusal the apps show (signal/kx_minimum.go);
//   - the console's viewer refuses a device that offers only an older one
//     (viewer answer minKxVersion);
//   - the NeoDesk apps get the minimum in their sealed heartbeat answer
//     (min_kx_version) and refuse peers below it in both roles.
//
// GET /api/key-exchange also lists the devices that last ran or reported
// a version below the newest, so an admin sees who a higher minimum would
// shut out before setting it.

// SetKxBook sets the book of the key exchange version each device last
// ran or reported; nil keeps none.
func (s *Server) SetKxBook(b *kxseen.Book) {
	s.kxBook = b
}

// keyExchangeDevice is a device that last ran or reported a key exchange
// version below the newest.
type keyExchangeDevice struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Platform   string     `json:"platform"`
	AppVersion string     `json:"app_version"`
	KxVersion  uint32     `json:"kx_version"`
	Source     string     `json:"source"`
	SeenAt     httpx.Time `json:"seen_at"`
	LastOnline httpx.Time `json:"last_online_at"`
}

// keyExchangeAnswer is the answer of GET and PUT /api/key-exchange.
type keyExchangeAnswer struct {
	MinVersion uint32 `json:"min_version"`
	// NewestVersion is the highest minimum the server takes
	// (crypto.KxNewestMinimum)
	NewestVersion uint32 `json:"newest_version"`
	// Version2Apps are the oldest apps that run version 2, once it can be
	// required
	Version2Apps *crypto.KxApps `json:"version_2_apps,omitempty"`
	// OldDevices are the devices whose last key exchange version is below
	// NewestVersion, the oldest first; a minimum of N shuts out those
	// below N.
	OldDevices []keyExchangeDevice `json:"old_devices"`
	// UnseenDevicesCount is how many devices the server has not seen run
	// or report a key exchange version: an app that registers over UDP
	// and sends no sealed heartbeat (older NeoDesk apps, stock RustDesk)
	// until it starts a session through this server.
	UnseenDevicesCount int `json:"unseen_devices_count"`
}

func (s *Server) keyExchangeAnswer() (keyExchangeAnswer, error) {
	answer := keyExchangeAnswer{
		MinVersion:    s.cfg.MinKxVersion(),
		NewestVersion: crypto.KxNewestMinimum(),
		OldDevices:    []keyExchangeDevice{},
	}
	if answer.NewestVersion >= crypto.KxVersion2 {
		apps := crypto.Kx2Apps
		answer.Version2Apps = &apps
	}
	seen, err := s.kxBook.All()
	if err != nil {
		return answer, err
	}
	peers, err := s.db.ListPeers(false)
	if err != nil {
		return answer, err
	}
	for _, p := range peers {
		if p == nil || p.SoftDeleted {
			continue
		}
		entry, ok := seen[p.ID]
		if !ok {
			answer.UnseenDevicesCount++
			continue
		}
		if entry.Version >= answer.NewestVersion {
			continue
		}
		name := p.DisplayName
		if name == "" {
			name = p.Hostname
		}
		answer.OldDevices = append(answer.OldDevices, keyExchangeDevice{
			ID:         p.ID,
			Name:       name,
			Platform:   p.OS,
			AppVersion: p.Version,
			KxVersion:  entry.Version,
			Source:     entry.Source,
			SeenAt:     httpx.TimeOf(entry.SeenAt),
			LastOnline: p.LastOnline,
		})
	}
	sort.SliceStable(answer.OldDevices, func(i, j int) bool {
		a, b := answer.OldDevices[i], answer.OldDevices[j]
		if a.KxVersion != b.KxVersion {
			return a.KxVersion < b.KxVersion
		}
		return a.ID < b.ID
	})
	return answer, nil
}

// handleGetKeyExchange answers GET /api/key-exchange.
func (s *Server) handleGetKeyExchange(w http.ResponseWriter, r *http.Request) {
	answer, err := s.keyExchangeAnswer()
	if err != nil {
		writeInternalError(w, err, "key exchange devices")
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleSetKeyExchange answers PUT /api/key-exchange with {min_version}:
// it stores the minimum and applies it at once. New secure channels and
// sessions follow it; open ones stay.
func (s *Server) handleSetKeyExchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MinVersion *int64 `json:"min_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MinVersion == nil ||
		*req.MinVersion < 0 || *req.MinVersion > int64(crypto.KxNewestMinimum()) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "min_version must be a whole number from 0 to " + strconv.FormatUint(uint64(crypto.KxNewestMinimum()), 10),
		})
		return
	}
	value := uint32(*req.MinVersion)
	if err := s.db.SetConfig(config.MinKxVersionKey, strconv.FormatUint(uint64(value), 10)); err != nil {
		log.Printf("[API] SetConfig %s=%d: %v", config.MinKxVersionKey, value, err)
		writeInternalError(w, err, "SetConfig")
		return
	}
	before := s.cfg.MinKxVersion()
	s.cfg.SetMinKxVersion(value)
	if s.auditLog != nil && before != value {
		s.auditLog.Log("key_exchange_minimum_changed", s.eventActor(r), "key_exchange", map[string]string{
			"min_version":      strconv.FormatUint(uint64(value), 10),
			"previous_version": strconv.FormatUint(uint64(before), 10),
		})
	}
	answer, err := s.keyExchangeAnswer()
	if err != nil {
		writeInternalError(w, err, "key exchange devices")
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// ApplyMinKxVersion reads the stored minimum key exchange version into cfg,
// at the start and on a reload. No row is 0, which accepts every client. A
// value this server doesn't speak, as a newer version leaves it before a
// step back, is its newest version: an admin who refused old clients must
// not get them back by it, nor the apps a minimum of 0. The error says so
// and the row stays, so the newer version finds its value again. When the
// row can't be read, cfg keeps what it has.
func ApplyMinKxVersion(cfg *config.Config, store interface{ GetConfig(string) (string, error) }) (uint32, error) {
	raw, err := store.GetConfig(config.MinKxVersionKey)
	if err != nil {
		return cfg.MinKxVersion(), err
	}
	if raw == "" {
		cfg.SetMinKxVersion(0)
		return 0, nil
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || v > uint64(crypto.KxVersionLatest) {
		cfg.SetMinKxVersion(crypto.KxVersionLatest)
		return crypto.KxVersionLatest, &unknownMinKxVersion{raw: raw}
	}
	cfg.SetMinKxVersion(uint32(v))
	return uint32(v), nil
}

type unknownMinKxVersion struct{ raw string }

func (e *unknownMinKxVersion) Error() string {
	return fmt.Sprintf("the stored value %q is not a version this server speaks, its newest one, %d, is the minimum", e.raw, crypto.KxVersionLatest)
}
