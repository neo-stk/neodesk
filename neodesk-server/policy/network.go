// Package policy resolves organization network policies for signal routing.
package policy

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const networkPolicyKey = "policy_network"

// NetworkSettings is stored JSON under org_settings policy_network.
type NetworkSettings struct {
	BlockDirectP2P      bool     `json:"block_direct_p2p"`
	AllowedRelayServers []string `json:"allowed_relay_servers"`
	IPAllowlist         []string `json:"ip_allowlist"`
}

type cachedEntry struct {
	settings NetworkSettings
	expires  time.Time
}

type cachedPolicy struct {
	stored  map[string]any
	expires time.Time
}

const (
	// lastKnownFor is how long a rule past its ttl still stands in for one
	// that can't be read.
	lastKnownFor = time.Hour
	// maxCachedDevices bounds the device cache: callers without an account
	// get an ID per connection.
	maxCachedDevices = 100000
)

// NetworkResolver loads and caches org network policy for signal decisions.
type NetworkResolver struct {
	db    db.Database
	mu    sync.Mutex
	org   map[string]cachedPolicy
	dev   map[string]cachedEntry
	ttl   time.Duration
	swept time.Time
}

// NewNetworkResolver creates a resolver with a 60s TTL cache.
func NewNetworkResolver(database db.Database) *NetworkResolver {
	return &NetworkResolver{
		db:  database,
		org: make(map[string]cachedPolicy),
		dev: make(map[string]cachedEntry),
		ttl: 60 * time.Second,
	}
}

// networkPolicyOf is the stored network policy of an organization, nil for
// none; kept for the ttl. One that can't be read is the last known one.
func (r *NetworkResolver) networkPolicyOf(orgID string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	known, ok := r.org[orgID]
	if ok && time.Now().Before(known.expires) {
		return known.stored, nil
	}
	var stored map[string]any
	raw, err := r.db.GetOrgSetting(orgID, networkPolicyKey)
	switch {
	case db.IsNoRows(err):
		err = nil
	case err == nil && raw != "":
		err = json.Unmarshal([]byte(raw), &stored)
	}
	if err != nil {
		if ok && time.Since(known.expires) < lastKnownFor {
			log.Printf("[policy] network policy of organization %s can't be read, the last known one stands: %v", orgID, err)
			return known.stored, nil
		}
		return nil, fmt.Errorf("network policy of organization %s: %w", orgID, err)
	}
	r.org[orgID] = cachedPolicy{stored: stored, expires: time.Now().Add(r.ttl)}
	return stored, nil
}

// settingsOf are the network settings in force for a device of these
// organizations (Merge).
func (r *NetworkResolver) settingsOf(orgIDs []string) (NetworkSettings, error) {
	var policies []map[string]any
	for _, id := range orgIDs {
		stored, err := r.networkPolicyOf(id)
		if err != nil {
			return NetworkSettings{}, err
		}
		if stored != nil {
			policies = append(policies, map[string]any{"network": stored})
		}
	}
	settings := NetworkSettings{}
	raw, err := json.Marshal(Merge(policies)["network"])
	if err == nil {
		err = json.Unmarshal(raw, &settings)
	}
	if err != nil {
		log.Printf("[policy] a rule in the network policy of organizations %s has a value of the wrong type and doesn't count: %v", strings.Join(orgIDs, ", "), err)
	}
	return settings, nil
}

// SettingsForDevice returns the effective network policy of a registered
// device, over all of its organizations. When it can't be read, the last
// known one stands; without one it is an error.
func (r *NetworkResolver) SettingsForDevice(deviceID string) (NetworkSettings, error) {
	if deviceID == "" {
		return NetworkSettings{}, nil
	}

	r.mu.Lock()
	known, ok := r.dev[deviceID]
	r.mu.Unlock()
	if ok && time.Now().Before(known.expires) {
		return known.settings, nil
	}

	orgIDs, err := r.db.DeviceOrgIDs(deviceID)
	var settings NetworkSettings
	if err == nil {
		settings, err = r.settingsOf(orgIDs)
	}
	if err != nil {
		if ok && time.Since(known.expires) < lastKnownFor {
			log.Printf("[policy] network policy of %s can't be read, the last known one stands: %v", deviceID, err)
			return known.settings, nil
		}
		return NetworkSettings{}, fmt.Errorf("network policy of %s can't be read: %w", deviceID, err)
	}

	r.mu.Lock()
	r.makeRoom()
	r.dev[deviceID] = cachedEntry{settings: settings, expires: time.Now().Add(r.ttl)}
	r.mu.Unlock()
	return settings, nil
}

// makeRoom drops the entries past lastKnownFor once per ttl, and when the
// cache is full those past their ttl, or all. The caller holds r.mu.
func (r *NetworkResolver) makeRoom() {
	if now := time.Now(); now.Sub(r.swept) >= r.ttl {
		r.swept = now
		maps.DeleteFunc(r.dev, func(_ string, e cachedEntry) bool { return now.Sub(e.expires) >= lastKnownFor })
	}
	if len(r.dev) < maxCachedDevices {
		return
	}
	now := time.Now()
	maps.DeleteFunc(r.dev, func(_ string, e cachedEntry) bool { return now.After(e.expires) })
	if len(r.dev) >= maxCachedDevices {
		clear(r.dev)
	}
}

// ShouldForceRelay returns true when any listed device belongs to an org
// with block_direct_p2p, and when that can't be read.
func (r *NetworkResolver) ShouldForceRelay(deviceIDs ...string) bool {
	for _, id := range deviceIDs {
		settings, err := r.SettingsForDevice(id)
		if err != nil {
			log.Printf("[policy] no direct connection: %v", err)
			return true
		}
		if settings.BlockDirectP2P {
			return true
		}
	}
	return false
}

// ResolveRelay picks a relay every listed device's allowed_relay_servers
// allows: defaultRelay when it is one, else the first they have in common.
// It is an error when there is none or a list can't be read: then no relay
// may be used.
func (r *NetworkResolver) ResolveRelay(defaultRelay string, deviceIDs ...string) (string, error) {
	// allowed is what all the lists so far have in common, nil for no list
	var allowed []string
	keepsDefault := true
	for _, id := range deviceIDs {
		s, err := r.SettingsForDevice(id)
		if err != nil {
			return "", err
		}
		var list []string
		for _, entry := range s.AllowedRelayServers {
			if entry = strings.TrimSpace(entry); entry != "" {
				list = append(list, entry)
			}
		}
		if len(list) == 0 {
			continue
		}
		keepsDefault = keepsDefault && slices.ContainsFunc(list, func(entry string) bool { return relayAllowed(entry, defaultRelay) })
		if allowed == nil {
			allowed = list
			continue
		}
		var both []string
		for _, a := range allowed {
			for _, b := range list {
				if n := narrowerRelay(a, b); n != "" {
					both = append(both, n)
				}
			}
		}
		if len(both) == 0 {
			return "", fmt.Errorf("the organizations of %s allow no relay in common", strings.Join(deviceIDs, " and "))
		}
		allowed = both
	}
	if keepsDefault {
		return defaultRelay, nil
	}
	return allowed[0], nil
}

// relayAllowed reports whether relay matches an allowlist entry: the same
// host, and the same port when the entry names one.
func relayAllowed(entry, relay string) bool {
	entryHost, entryPort := splitRelayAddr(entry)
	relayHost, relayPort := splitRelayAddr(relay)
	if entryHost == "" || !strings.EqualFold(entryHost, relayHost) {
		return false
	}
	return entryPort == "" || entryPort == relayPort
}

// splitRelayAddr splits "host", "host:port", "[v6]" or "[v6]:port".
func splitRelayAddr(addr string) (host, port string) {
	addr = strings.TrimSpace(addr)
	if h, p, err := net.SplitHostPort(addr); err == nil {
		return h, p
	}
	return strings.Trim(addr, "[]"), ""
}

// InvalidateOrg drops cached org/device entries after policy updates.
func (r *NetworkResolver) InvalidateOrg(orgID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.org, orgID)
	for devID, _ := range r.dev {
		delete(r.dev, devID)
	}
}
