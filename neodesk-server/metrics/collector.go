// Package metrics is the server's Prometheus exposition, built on
// prometheus/client_golang. Each process target (the server's API, the
// console, a relay node) has its own Collector with its own registry.
//
// A Collector always has neodesk_uptime_seconds and neodesk_build_info.
// The groups of Settings add the rest: go_* and process_* (Runtime), and
// the recorders of the other groups, which are nil while their group is
// off. Every recorder method is safe to call on nil, so the code that
// records does not check the switches.
package metrics

import (
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/expfmt"
)

// Settings say which groups of metrics a Collector has.
type Settings struct {
	Runtime    bool // go_* and process_*
	HTTP       bool // neodesk_http_*
	Rendezvous bool // neodesk_rendezvous_*
	Relay      bool // neodesk_relay_bytes_total, neodesk_relay_session_duration_seconds
	DB         bool // neodesk_db_*
	Auth       bool // neodesk_auth_*
	Events     bool // neodesk_events_*
	Jobs       bool // neodesk_job_*
	// HTTPBuckets are the bounds of the HTTP latency histogram (seconds);
	// nil is prometheus.DefBuckets.
	HTTPBuckets []float64
	// Version is the build's version, the label of neodesk_build_info.
	Version string
}

// Collector is the metrics of one target.
type Collector struct {
	startTime time.Time
	settings  Settings
	reg       *prometheus.Registry

	// The recorders, nil while their group is off
	http       *HTTPMetrics
	rendezvous *RendezvousMetrics
	relay      *RelayMetrics
	db         *DBMetrics
	auth       *AuthMetrics
	jobs       *JobMetrics

	nodeOnce sync.Once
	node     *nodeCollector

	serverOnce sync.Once
	server     *serverCollector
	// ClientAPIDropsAddress and ClientAPIDropsDevice count client API
	// calls (heartbeat, sysinfo) refused by the address's or the device's
	// rate limit: neodesk_client_api_dropped_total.
	ClientAPIDropsAddress atomic.Int64
	ClientAPIDropsDevice  atomic.Int64
}

// New returns a Collector with the groups that s switches on.
func New(s Settings) *Collector {
	c := &Collector{startTime: time.Now(), settings: s, reg: prometheus.NewRegistry()}
	c.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "neodesk_uptime_seconds",
		Help: "Server uptime in seconds",
	}, func() float64 { return time.Since(c.startTime).Seconds() }))
	version := s.Version
	if version == "" {
		version = "unknown"
	}
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "neodesk_build_info",
		Help:        "The running NeoDesk build; always 1",
		ConstLabels: prometheus.Labels{"version": version},
	})
	info.Set(1)
	c.reg.MustRegister(info)
	if s.Runtime {
		c.reg.MustRegister(
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		)
	}
	if s.HTTP {
		c.http = newHTTPMetrics(c.reg, s.HTTPBuckets)
	}
	if s.Rendezvous {
		c.rendezvous = newRendezvousMetrics(c.reg)
	}
	if s.Relay {
		c.relay = newRelayMetrics(c.reg)
	}
	if s.DB {
		c.db = newDBMetrics(c.reg)
	}
	if s.Auth {
		c.auth = newAuthMetrics(c.reg)
	}
	if s.Jobs {
		c.jobs = newJobMetrics(c.reg)
	}
	return c
}

// NewCollector returns a Collector with every group on.
func NewCollector() *Collector {
	return New(Settings{Runtime: true, HTTP: true, Rendezvous: true, Relay: true, DB: true, Auth: true, Events: true, Jobs: true})
}

// Registry is the Collector's registry, for collectors of other packages.
func (c *Collector) Registry() *prometheus.Registry { return c.reg }

// Handler serves the metrics in the Prometheus text format. It does not
// check who asks: the callers put their access rules in front of it.
func (c *Collector) Handler() http.Handler {
	return promhttp.HandlerFor(c.reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
}

// WritePrometheus writes every metric in the Prometheus text format.
func (c *Collector) WritePrometheus(w io.Writer) error {
	families, err := c.reg.Gather()
	enc := expfmt.NewEncoder(w, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, f := range families {
		if encErr := enc.Encode(f); encErr != nil {
			return encErr
		}
	}
	return err
}
