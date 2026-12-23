// Package policy resolves organization network policies for signal routing.
package policy

import (
	"encoding/json"
	"net"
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

// NetworkResolver loads and caches org network policy for signal decisions.
type NetworkResolver struct {
	db  db.Database
	mu  sync.Mutex
	org map[string]cachedPolicy
	dev map[string]cachedEntry
	ttl time.Duration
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
// none; kept for the ttl.
func (r *NetworkResolver) networkPolicyOf(orgID string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()

	if ce, ok := r.org[orgID]; ok && time.Now().Before(ce.expires) {
		return ce.stored
	}
	var stored map[string]any
	if raw, err := r.db.GetOrgSetting(orgID, networkPolicyKey); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &stored)
	}
	r.org[orgID] = cachedPolicy{stored: stored, expires: time.Now().Add(r.ttl)}
	return stored
}

// settingsOf are the network settings in force for a device of these
// organizations (Merge).
func (r *NetworkResolver) settingsOf(orgIDs []string) NetworkSettings {
	var policies []map[string]any
	for _, id := range orgIDs {
		if stored := r.networkPolicyOf(id); stored != nil {
			policies = append(policies, map[string]any{"network": stored})
		}
	}
	settings := NetworkSettings{}
	if raw, err := json.Marshal(Merge(policies)["network"]); err == nil {
		_ = json.Unmarshal(raw, &settings)
	}
	return settings
}

// SettingsForDevice returns the effective network policy of a registered
// device, over all of its organizations.
func (r *NetworkResolver) SettingsForDevice(deviceID string) NetworkSettings {
	if deviceID == "" {
		return NetworkSettings{}
	}

	r.mu.Lock()
	if ce, ok := r.dev[deviceID]; ok && time.Now().Before(ce.expires) {
		s := ce.settings
		r.mu.Unlock()
		return s
	}
	r.mu.Unlock()

	orgIDs, _ := r.db.DeviceOrgIDs(deviceID)
	settings := r.settingsOf(orgIDs)

	r.mu.Lock()
	r.dev[deviceID] = cachedEntry{settings: settings, expires: time.Now().Add(r.ttl)}
	r.mu.Unlock()
	return settings
}

// ShouldForceRelay returns true when any listed device belongs to an org with block_direct_p2p.
func (r *NetworkResolver) ShouldForceRelay(deviceIDs ...string) bool {
	for _, id := range deviceIDs {
		if id == "" {
			continue
		}
		if r.SettingsForDevice(id).BlockDirectP2P {
			return true
		}
	}
	return false
}

// ResolveRelay picks a relay address allowed by org policy when an allowlist is configured.
func (r *NetworkResolver) ResolveRelay(defaultRelay string, deviceIDs ...string) string {
	var allowed []string
	for _, id := range deviceIDs {
		if id == "" {
			continue
		}
		s := r.SettingsForDevice(id)
		if len(s.AllowedRelayServers) > 0 {
			allowed = s.AllowedRelayServers
			break
		}
	}
	if len(allowed) == 0 {
		return defaultRelay
	}

	for _, entry := range allowed {
		if relayAllowed(entry, defaultRelay) {
			return defaultRelay
		}
	}
	return strings.TrimSpace(allowed[0])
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
