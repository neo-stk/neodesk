package metrics

import (
	"runtime"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// ServerState is what the server's gauges and counters show, read on
// every scrape. Building it has to be cheap: counts the server keeps, no
// copy of every device and no database query.
type ServerState struct {
	PeersTotal, PeersOnline, PeersDegraded, PeersCritical, PeersOffline int64
	PeersBanned                                                         int64
	PeersUDP, PeersTCP, PeersWS                                         int64
	Registrations, Expired                                              int64
	RelayActiveSessions, RelaySessions, ThrottleHits                    int64
	BlocklistEntries, EventSubscribers, AuditEvents                     int64
	BillingPendingRelays                                                int64
}

// SetServerState adds the server's metrics (devices, relay, blocklist,
// events, audit, billing, client API drops, the three Go numbers), which
// state reads on every scrape. A second call replaces state.
func (c *Collector) SetServerState(state func() ServerState) {
	c.serverOnce.Do(func() {
		c.server = &serverCollector{c: c}
		c.reg.MustRegister(c.server)
	})
	c.server.state.Store(&state)
}

// serverDesc is one metric of the server collector.
type serverDesc struct {
	desc  *prometheus.Desc
	kind  prometheus.ValueType
	value func(ServerState) int64
}

func gauge(name, help string, value func(ServerState) int64) serverDesc {
	return serverDesc{prometheus.NewDesc(name, help, nil, nil), prometheus.GaugeValue, value}
}

func counter(name, help string, value func(ServerState) int64) serverDesc {
	return serverDesc{prometheus.NewDesc(name, help, nil, nil), prometheus.CounterValue, value}
}

// serverDescs are the server's metrics from before client_golang, with
// their names, types and help texts unchanged.
var serverDescs = []serverDesc{
	gauge("neodesk_peers_total", "Total registered peers", func(s ServerState) int64 { return s.PeersTotal }),
	gauge("neodesk_peers_online", "Currently online peers", func(s ServerState) int64 { return s.PeersOnline }),
	gauge("neodesk_peers_degraded", "Peers in degraded state", func(s ServerState) int64 { return s.PeersDegraded }),
	gauge("neodesk_peers_critical", "Peers in critical state", func(s ServerState) int64 { return s.PeersCritical }),
	gauge("neodesk_peers_offline", "Peers in offline state", func(s ServerState) int64 { return s.PeersOffline }),
	gauge("neodesk_peers_banned", "Banned peers", func(s ServerState) int64 { return s.PeersBanned }),
	gauge("neodesk_peers_udp", "Peers connected via UDP", func(s ServerState) int64 { return s.PeersUDP }),
	gauge("neodesk_peers_tcp", "Peers connected via TCP", func(s ServerState) int64 { return s.PeersTCP }),
	gauge("neodesk_peers_ws", "Peers connected via WebSocket", func(s ServerState) int64 { return s.PeersWS }),
	counter("neodesk_registrations_total", "Total peer registrations", func(s ServerState) int64 { return s.Registrations }),
	counter("neodesk_expired_total", "Total expired peers", func(s ServerState) int64 { return s.Expired }),
	gauge("neodesk_relay_active_sessions", "Active relay sessions", func(s ServerState) int64 { return s.RelayActiveSessions }),
	counter("neodesk_relay_sessions_total", "Total relay sessions", func(s ServerState) int64 { return s.RelaySessions }),
	counter("neodesk_bandwidth_throttle_hits_total", "Bandwidth throttle events", func(s ServerState) int64 { return s.ThrottleHits }),
	gauge("neodesk_blocklist_entries", "Blocklist entry count", func(s ServerState) int64 { return s.BlocklistEntries }),
	gauge("neodesk_event_subscribers", "Active WebSocket event subscribers", func(s ServerState) int64 { return s.EventSubscribers }),
	counter("neodesk_audit_events_total", "Total audit events logged", func(s ServerState) int64 { return s.AuditEvents }),
	gauge("neodesk_billing_pending_relays", "Billing relay UUIDs awaiting pairing", func(s ServerState) int64 { return s.BillingPendingRelays }),
}

var (
	dropsDesc = prometheus.NewDesc("neodesk_client_api_dropped_total",
		"Client API calls (heartbeat, sysinfo) refused by a rate limit", []string{"limit"}, nil)
	goroutinesDesc = prometheus.NewDesc("neodesk_goroutines", "Number of goroutines", nil, nil)
	allocDesc      = prometheus.NewDesc("neodesk_memory_alloc_bytes", "Memory allocated (bytes)", nil, nil)
	sysDesc        = prometheus.NewDesc("neodesk_memory_sys_bytes", "Memory obtained from OS (bytes)", nil, nil)
)

// serverCollector reads ServerState on every scrape.
type serverCollector struct {
	c     *Collector
	state atomic.Pointer[func() ServerState]
}

func (s *serverCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range serverDescs {
		ch <- d.desc
	}
	ch <- dropsDesc
	ch <- goroutinesDesc
	ch <- allocDesc
	ch <- sysDesc
}

func (s *serverCollector) Collect(ch chan<- prometheus.Metric) {
	var state ServerState
	if fn := s.state.Load(); fn != nil && *fn != nil {
		state = (*fn)()
	}
	for _, d := range serverDescs {
		ch <- prometheus.MustNewConstMetric(d.desc, d.kind, float64(d.value(state)))
	}
	ch <- prometheus.MustNewConstMetric(dropsDesc, prometheus.CounterValue, float64(s.c.ClientAPIDropsAddress.Load()), "address")
	ch <- prometheus.MustNewConstMetric(dropsDesc, prometheus.CounterValue, float64(s.c.ClientAPIDropsDevice.Load()), "device")
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	ch <- prometheus.MustNewConstMetric(goroutinesDesc, prometheus.GaugeValue, float64(runtime.NumGoroutine()))
	ch <- prometheus.MustNewConstMetric(allocDesc, prometheus.GaugeValue, float64(mem.Alloc))
	ch <- prometheus.MustNewConstMetric(sysDesc, prometheus.GaugeValue, float64(mem.Sys))
}
