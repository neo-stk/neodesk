package timesync

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// PersistedConfigKey is the server_config key used for panel-managed
// time-sync overrides. It is intentionally a single allowlisted record so
// updates are persisted atomically from the panel's point of view.
const PersistedConfigKey = "timesync_config"

// Status is the last known clock synchronization state.
type Status struct {
	Synced        bool       `json:"synced"`
	OffsetMS      int64      `json:"offset_ms"`
	LastCheckAt   httpx.Time `json:"last_check_at"`
	NTPServer     string     `json:"ntp_server,omitempty"`
	Stratum       uint8      `json:"stratum,omitempty"`
	MaxSkewMS     int64      `json:"max_skew_ms"`
	RequireSync   bool       `json:"require_sync_for_billing"`
	LastError     string     `json:"last_error,omitempty"`
	OSClockSynced *bool      `json:"os_clock_synced,omitempty"`
}

// Config controls periodic NTP checks.
type Config struct {
	Servers      []string
	Interval     time.Duration
	QueryTimeout time.Duration
	MaxSkew      time.Duration
	RequireSync  bool
	TrustOSNTP   bool
}

// Service periodically queries NTP and exposes clock health for billing.
type Service struct {
	cfg Config
	db  db.Database

	mu     sync.RWMutex
	status Status

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// defaultServers are asked when no server is set.
var defaultServers = []string{"pool.ntp.org", "time.google.com", "time.cloudflare.com"}

// NewService creates a time sync monitor.
func NewService(database db.Database, cfg Config) *Service {
	if len(cfg.Servers) == 0 {
		cfg.Servers = defaultServers
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 60 * time.Second
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = 5 * time.Second
	}
	if cfg.MaxSkew <= 0 {
		cfg.MaxSkew = 2 * time.Second
	}
	return &Service{
		cfg: cfg,
		db:  database,
		status: Status{
			MaxSkewMS:   cfg.MaxSkew.Milliseconds(),
			RequireSync: cfg.RequireSync,
		},
	}
}

// Start begins periodic NTP checks.
func (s *Service) Start(ctx context.Context) {
	if s.cancel != nil {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.wg.Add(1)
	go s.loop(runCtx)
}

// Stop stops background checks.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
		s.wg.Wait()
		s.cancel = nil
	}
}

func (s *Service) loop(ctx context.Context) {
	defer s.wg.Done()
	s.takeOSClock()
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		s.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// takeOSClock sets the state from before the first check: synced when the
// operating system says so and may be trusted (TrustOSNTP), as when no server
// answers; else not synced.
func (s *Service) takeOSClock() {
	cfg := s.GetConfig()
	if !cfg.TrustOSNTP {
		return
	}
	if synced := osClockSyncedReader(); synced != nil && *synced {
		s.setStatus(Status{Synced: true, NTPServer: osClock, OSClockSynced: synced, LastCheckAt: httpx.TimeOf(time.Now().UTC()),
			MaxSkewMS: cfg.MaxSkew.Milliseconds(), RequireSync: cfg.RequireSync})
	}
}

// ApplyConfig hot-reloads NTP/billing clock settings (e.g. after SIGHUP);
// Interval and QueryTimeout stay as the service was made with.
func (s *Service) ApplyConfig(cfg Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(cfg.Servers) > 0 {
		s.cfg.Servers = append([]string(nil), cfg.Servers...)
	} else {
		s.cfg.Servers = defaultServers
	}
	if cfg.MaxSkew > 0 {
		s.cfg.MaxSkew = cfg.MaxSkew
	}
	s.cfg.RequireSync = cfg.RequireSync
	s.cfg.TrustOSNTP = cfg.TrustOSNTP
	s.status.MaxSkewMS = s.cfg.MaxSkew.Milliseconds()
	s.status.RequireSync = s.cfg.RequireSync
}

// GetConfig returns the active NTP and billing clock configuration.
func (s *Service) GetConfig() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// osClock is the source of a state the operating system gave.
const osClock = "os:systemd-timesyncd"

// CheckNow runs an immediate NTP check against configured servers.
func (s *Service) CheckNow() Status { return s.check(context.Background()) }

// check asks the configured servers, all at the same time, and takes the
// answer with the smallest offset. It lasts as long as one query at most. When
// ctx ends meanwhile, the state stays as it is.
func (s *Service) check(ctx context.Context) Status {
	var (
		bestOffset  time.Duration
		bestServer  string
		bestStratum uint8
		lastErr     error
		found       bool
	)

	s.mu.RLock()
	servers := append([]string(nil), s.cfg.Servers...)
	queryTimeout := s.cfg.QueryTimeout
	maxSkew := s.cfg.MaxSkew
	requireSync := s.cfg.RequireSync
	trustOSNTP := s.cfg.TrustOSNTP
	s.mu.RUnlock()

	type answer struct {
		offset  time.Duration
		stratum uint8
		err     error
	}
	answers := make([]answer, len(servers))
	var asked sync.WaitGroup
	for i, server := range servers {
		asked.Go(func() {
			a := &answers[i]
			a.offset, a.stratum, a.err = QueryNTP(ctx, server, queryTimeout)
		})
	}
	asked.Wait()
	if ctx.Err() != nil {
		return s.GetStatus()
	}
	for i, a := range answers {
		if a.err != nil {
			lastErr = a.err
			log.Printf("[timesync] NTP query %s failed: %v", servers[i], a.err)
			continue
		}
		if !found || absDuration(a.offset) < absDuration(bestOffset) {
			bestOffset, bestServer, bestStratum, found = a.offset, servers[i], a.stratum, true
		}
	}

	st := Status{
		LastCheckAt: httpx.TimeOf(time.Now().UTC()),
		MaxSkewMS:   maxSkew.Milliseconds(),
		RequireSync: requireSync,
	}
	if osSync := osClockSyncedReader(); osSync != nil {
		st.OSClockSynced = osSync
	}

	if !found {
		if trustOSNTP && st.OSClockSynced != nil && *st.OSClockSynced {
			st.Synced = true
			st.NTPServer = osClock
			st.LastError = ""
			s.setStatus(st)
			s.persistStatus(st)
			return st
		}
		st.Synced = false
		st.LastError = lastErr.Error()
		s.setStatus(st)
		s.persistStatus(st)
		return st
	}

	offsetMS := bestOffset.Milliseconds()
	st.OffsetMS = offsetMS
	st.NTPServer = bestServer
	st.Stratum = bestStratum
	st.Synced = absDuration(bestOffset) <= maxSkew
	if !st.Synced {
		st.LastError = "clock skew exceeds threshold"
	}

	s.setStatus(st)
	s.persistStatus(st)
	if !st.Synced {
		log.Printf("[timesync] WARNING: clock skew %dms (max %dms) via %s",
			offsetMS, maxSkew.Milliseconds(), bestServer)
	}
	return st
}

func (s *Service) setStatus(st Status) {
	s.mu.Lock()
	s.status = st
	s.mu.Unlock()
}

// persistStatus keeps the status in server_config when its state differs
// from the stored one. A check every minute only moves the time and the
// offset, and the error text names a new local port each time; writing
// those would take the database's write lock every minute, and on SQLite
// every API request waits behind a write that waits for the file.
func (s *Service) persistStatus(st Status) {
	if s.db == nil {
		return
	}
	if stored, err := s.db.GetConfig(lastStatusKey); err == nil && stored != "" {
		var prev Status
		if json.Unmarshal([]byte(stored), &prev) == nil && sameState(prev, st) {
			return
		}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = s.db.SetConfig(lastStatusKey, string(b))
}

// lastStatusKey is the server_config key of the last status.
const lastStatusKey = "timesync_last_status"

// sameState reports whether two statuses say the same apart from the time
// of the check, the offset and the wording of an error.
func sameState(a, b Status) bool {
	osSame := (a.OSClockSynced == nil) == (b.OSClockSynced == nil) &&
		(a.OSClockSynced == nil || *a.OSClockSynced == *b.OSClockSynced)
	return a.Synced == b.Synced && a.NTPServer == b.NTPServer && a.Stratum == b.Stratum &&
		a.MaxSkewMS == b.MaxSkewMS && a.RequireSync == b.RequireSync &&
		(a.LastError == "") == (b.LastError == "") && osSame
}

// GetStatus returns the cached synchronization state.
func (s *Service) GetStatus() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// IsSynced reports whether the server clock is within configured skew.
func (s *Service) IsSynced() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status.Synced
}

// AllowsBilling reports whether billable sessions may start: the clock is
// synced, or a synced clock is not required for billing.
func (s *Service) AllowsBilling() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.cfg.RequireSync || s.status.Synced
}

// NowUTC returns the current UTC time used for billing timestamps.
func (s *Service) NowUTC() time.Time {
	return time.Now().UTC()
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// osClockSyncedReader is overridden in tests.
var osClockSyncedReader = readOSClockSynced
