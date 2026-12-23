package wazuh

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
)

// The neodesk_wazuh_* metrics: the requests each connection sent and how
// they ended, how long its requests waited for its budget, its agents by
// state, their links by kind, the suggestions waiting, and the agent
// sync's duration, last success and failures. Later parts add lag and
// imported alerts.
var (
	eventsDesc = prometheus.NewDesc("neodesk_wazuh_events_total",
		"Event delivery attempts by connection, mode and result", []string{"connection", "mode", "result"}, nil)
	eventLagDesc = prometheus.NewDesc("neodesk_wazuh_event_lag_seconds",
		"Age of the most recently acknowledged Wazuh event", []string{"connection", "mode"}, nil)
	eventsWaitingDesc = prometheus.NewDesc("neodesk_wazuh_events_waiting",
		"Number of events waiting for delivery", []string{"connection"}, nil)
	oldestWaitingDesc = prometheus.NewDesc("neodesk_wazuh_oldest_waiting_seconds",
		"Time the oldest waiting delivery has spent in the queue, or zero when empty", []string{"connection"}, nil)
	encodeChecksDesc = prometheus.NewDesc("neodesk_wazuh_encode_check_failures_total",
		"Encoded events refused by the Wazuh field catalogue", nil, nil)
	loopbackStateDesc = prometheus.NewDesc("neodesk_wazuh_loopback_state",
		"Latest Wazuh heartbeat check result (pending, not_checked, not_sent, indexer_unreadable, not_found, or found)", []string{"connection", "state"}, nil)
	loopbackDelayDesc = prometheus.NewDesc("neodesk_wazuh_loopback_delay_seconds",
		"Elapsed time for the last Wazuh heartbeat check that found its event", []string{"connection"}, nil)
	requestsDesc = prometheus.NewDesc("neodesk_wazuh_requests_total",
		"Requests to Wazuh by connection, target (api or indexer) and result (ok, partial, failed, denied, rate_limited, error)",
		[]string{"connection", "target", "result"}, nil)
	limitedDesc = prometheus.NewDesc("neodesk_wazuh_rate_limited_total",
		"Times Wazuh answered 429 to a connection, which then sent nothing for the rest of Wazuh's minute", []string{"connection"}, nil)
	waitDesc = prometheus.NewDesc("neodesk_wazuh_budget_wait_seconds_total",
		"Time requests to Wazuh waited for their connection's request budget", []string{"connection"}, nil)
	waitingDesc = prometheus.NewDesc("neodesk_wazuh_budget_waiting_requests",
		"Requests to Wazuh waiting for their connection's request budget now", []string{"connection"}, nil)
	packRunsDesc = prometheus.NewDesc("neodesk_wazuh_pack_runs_total",
		"Runs of the content pack installer by connection, operation (install, uninstall) and result (installed, partial, unchanged, restart_needed, removed, refused, failed, restored)",
		[]string{"connection", "operation", "result"}, nil)
	packInstalledDesc = prometheus.NewDesc("neodesk_wazuh_pack_installed_info",
		"1 for each connection whose Wazuh runs the content pack NeoDesk installed, with its version and rule id base",
		[]string{"connection", "version", "base"}, nil)
	packShippedDesc = prometheus.NewDesc("neodesk_wazuh_pack_shipped_version",
		"Version of the content pack this server ships", nil, nil)
	agentsDesc = prometheus.NewDesc("neodesk_wazuh_agents",
		"Wazuh agents NeoDesk keeps, by connection and state (active, disconnected, pending, never_connected, gone, unknown)",
		[]string{"connection", "status"}, nil)
	linksDesc = prometheus.NewDesc("neodesk_wazuh_agent_links",
		"Wazuh agents linked to a NeoDesk device, by connection and how they were linked (reported, registered, label, confirmed, manual)",
		[]string{"connection", "kind"}, nil)
	suggestionsDesc = prometheus.NewDesc("neodesk_wazuh_link_suggestions_open",
		"Suggested links of Wazuh agents to devices waiting for a person, by connection", []string{"connection"}, nil)
	syncDurationDesc = prometheus.NewDesc("neodesk_wazuh_agent_sync_duration_seconds",
		"How long the last agent sync of a connection took", []string{"connection"}, nil)
	syncSuccessDesc = prometheus.NewDesc("neodesk_wazuh_agent_sync_last_success_timestamp_seconds",
		"When the agent sync of a connection last ended without an error, in seconds since 1970", []string{"connection"}, nil)
	syncFailuresDesc = prometheus.NewDesc("neodesk_wazuh_agent_sync_failures_total",
		"Agent syncs of a connection that ended with an error", []string{"connection"}, nil)
	alertsImportedDesc = prometheus.NewDesc("neodesk_wazuh_alerts_imported_total",
		"Wazuh alerts NeoDesk read and kept, by connection (each alert once, also when it joined a storm's row)", []string{"connection"}, nil)
	alertsCollapsedDesc = prometheus.NewDesc("neodesk_wazuh_alerts_collapsed_total",
		"Wazuh alerts that joined the row of a storm of the same rule on the same agent instead of a row of their own", []string{"connection"}, nil)
	alertsLoopDesc = prometheus.NewDesc("neodesk_wazuh_alerts_about_neodesk_total",
		"Wazuh alerts about events NeoDesk sent to Wazuh (the loop guard keeps them away from alert rules that don't ask for them)", []string{"connection"}, nil)
	alertsSkippedDesc = prometheus.NewDesc("neodesk_wazuh_alerts_skipped_total",
		"Wazuh alerts passed by, by reason: unreadable (types, sizes or sort values NeoDesk can't read), foreign (an agent an organization's connection doesn't have), future (timestamped more than two minutes ahead)",
		[]string{"connection", "reason"}, nil)
	alertsLateDesc = prometheus.NewDesc("neodesk_wazuh_alerts_late_total",
		"Wazuh alerts a sweep found: the indexer took them in after the main walk had passed their time", []string{"connection"}, nil)
	alertPollErrorsDesc = prometheus.NewDesc("neodesk_wazuh_alert_poll_errors_total",
		"Alert polls of a connection that ended with an error", []string{"connection"}, nil)
	alertLagDesc = prometheus.NewDesc("neodesk_wazuh_alert_lag_seconds",
		"Time since the alert poller of a connection last read everything the indexer had", []string{"connection"}, nil)
	alertRereadLagDesc = prometheus.NewDesc("neodesk_wazuh_alert_reread_lag_seconds",
		"How long the sweep that rereads a connection's alerts for those the indexer took in late has been running; 0 between sweeps. Above the reach, what comes late is read with that delay", []string{"connection"}, nil)
	alertReaderDesc = prometheus.NewDesc("neodesk_wazuh_alert_reader_state",
		"1 for the state a connection's alert reader is in, 0 for the others (off, no_indexer, no_agents, no_group, no_manager, waiting_agents, waiting, ok, behind, rereading, raising, stalled, failing)",
		[]string{"connection", "state"}, nil)
)

// alertStat counts what the alert polls of a connection did in this
// process.
type alertStat struct {
	imported, collapsed, loop, late, errors float64
	skipped                                 map[string]float64
}

// agentGauges are the numbers the collector reads from the database on
// every scrape.
type agentGauges struct {
	agents      map[[2]string]float64 // connection, status
	links       map[[2]string]float64 // connection, kind
	suggestions map[string]float64
}

// syncStat is what the last agent sync of a connection did in this
// process.
type syncStat struct {
	duration float64
	success  time.Time
	failures float64
}

// Results of a request in neodesk_wazuh_requests_total.
const (
	ResultOK      = "ok"      // answered, everything done
	ResultPartial = "partial" // Wazuh did some of it (error 2)
	ResultFailed  = "failed"  // Wazuh did none of it (error 1, or another status)
	ResultDenied  = "denied"  // 401 or 403
	// ResultRateLimited: 429, Wazuh's limit for all its users was hit
	ResultRateLimited = "rate_limited"
	ResultError       = "error" // no answer: network, TLS, timeout
)

type requestKey struct{ connection, target, result string }

type packRunKey struct{ connection, operation, result string }

// installedPack is a connection's installed pack, for the gauge.
type installedPack struct {
	connection    string
	version, base int
}

// metrics counts in memory; the collector reads it on every scrape.
type metrics struct {
	mu       sync.Mutex
	requests map[requestKey]float64
	waited   map[string]float64
	limits   map[string]float64
	waiting  func() map[string]int
	events   map[requestKey]float64
	eventLag map[[2]string]float64
	packRuns map[packRunKey]float64
	// installed reads the installed packs from the connections, shipped
	// is the version this server ships (0 when its pack doesn't build)
	installed                  func() []installedPack
	shipped                    func() int
	syncs                      map[string]*syncStat
	gauges                     func() *agentGauges
	stateLists, stateCacheHits map[[2]string]float64
	alerts                     map[string]*alertStat
}

func newMetrics() *metrics {
	return &metrics{
		requests: map[requestKey]float64{}, waited: map[string]float64{}, limits: map[string]float64{},
		events: map[requestKey]float64{}, eventLag: map[[2]string]float64{}, packRuns: map[packRunKey]float64{}, syncs: map[string]*syncStat{},
		stateLists: map[[2]string]float64{}, stateCacheHits: map[[2]string]float64{},
		alerts: map[string]*alertStat{},
	}
}

// packRun counts one run of the installer; a failed run whose files of
// before are back counts as restored.
func (m *metrics) packRun(connection, operation, result string, restored bool) {
	if restored && result == PackFailed {
		result = "restored"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.packRuns[packRunKey{connection, operation, result}]++
}

func (m *metrics) request(connection, target, result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[requestKey{connection, target, result}]++
}

func (m *metrics) wait(connection string, d time.Duration) {
	if d <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waited[connection] += d.Seconds()
}

func (m *metrics) limited(connection string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limits[connection]++
}

func (s *Service) countEvents(id, mode string, events []integrations.Event, attempts []integrations.Attempt, took time.Duration) {
	m := s.metrics
	now := s.o.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, a := range attempts {
		result := "retry"
		switch {
		case a.Unattempted:
			continue
		case a.OK:
			result = "delivered"
			m.eventLag[[2]string{id, mode}] = max(0, now.Sub(events[i].OccurredAt.Time).Seconds())
		case a.Skipped:
			result = "skipped"
		case a.Final:
			result = "failed"
		}
		attempts[i].Duration = took / time.Duration(len(attempts))
		m.events[requestKey{id, mode, result}]++
	}
}

func (m *metrics) agentSync(connection string, ok bool, seconds float64, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.syncs[connection]
	if st == nil {
		st = &syncStat{}
		m.syncs[connection] = st
	}
	st.duration = seconds
	if ok {
		st.success = now
	} else {
		st.failures++
	}
}

// alertPoll counts what one alert poll did.
func (m *metrics) alertPoll(connection string, res *AlertPollResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.alerts[connection]
	if st == nil {
		st = &alertStat{skipped: map[string]float64{}}
		m.alerts[connection] = st
	}
	st.imported += float64(res.New + res.Collapsed)
	st.collapsed += float64(res.Collapsed)
	st.loop += float64(res.NeoDesk)
	st.late += float64(res.Late)
	st.skipped["unreadable"] += float64(res.Unreadable)
	st.skipped["foreign"] += float64(res.Foreign)
	st.skipped["future"] += float64(res.Future)
	if res.Error != "" {
		st.errors++
	}
}

// Collector is the package's metrics for a Prometheus registry.
type Collector struct {
	m       *metrics
	service *Service
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- requestsDesc
	ch <- waitDesc
	ch <- waitingDesc
	ch <- limitedDesc
	ch <- eventsDesc
	ch <- eventLagDesc
	ch <- eventsWaitingDesc
	ch <- oldestWaitingDesc
	ch <- encodeChecksDesc
	ch <- loopbackStateDesc
	ch <- loopbackDelayDesc
	ch <- packRunsDesc
	ch <- packInstalledDesc
	ch <- packShippedDesc
	ch <- agentsDesc
	ch <- linksDesc
	ch <- suggestionsDesc
	ch <- syncDurationDesc
	ch <- syncSuccessDesc
	ch <- syncFailuresDesc
	ch <- stateDevicesDesc
	ch <- stateFindingsDesc
	ch <- stateLagDesc
	ch <- stateFailuresDesc
	ch <- stateReadsDesc
	ch <- stateCacheDesc
	ch <- alertsImportedDesc
	ch <- alertsCollapsedDesc
	ch <- alertsLoopDesc
	ch <- alertsSkippedDesc
	ch <- alertsLateDesc
	ch <- alertPollErrorsDesc
	ch <- alertLagDesc
	ch <- alertRereadLagDesc
	ch <- alertReaderDesc
}

// Collect implements prometheus.Collector.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.m.mu.Lock()
	keys := make([]requestKey, 0, len(c.m.requests))
	for k := range c.m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.connection != b.connection {
			return a.connection < b.connection
		}
		if a.target != b.target {
			return a.target < b.target
		}
		return a.result < b.result
	})
	for _, k := range keys {
		ch <- prometheus.MustNewConstMetric(requestsDesc, prometheus.CounterValue, c.m.requests[k], k.connection, k.target, k.result)
	}
	for conn, s := range c.m.waited {
		ch <- prometheus.MustNewConstMetric(waitDesc, prometheus.CounterValue, s, conn)
	}
	for conn, n := range c.m.limits {
		ch <- prometheus.MustNewConstMetric(limitedDesc, prometheus.CounterValue, n, conn)
	}
	for k, n := range c.m.events {
		ch <- prometheus.MustNewConstMetric(eventsDesc, prometheus.CounterValue, n, k.connection, k.target, k.result)
	}
	for k, lag := range c.m.eventLag {
		ch <- prometheus.MustNewConstMetric(eventLagDesc, prometheus.GaugeValue, lag, k[0], k[1])
	}
	ch <- prometheus.MustNewConstMetric(encodeChecksDesc, prometheus.CounterValue, float64(encode.CheckFailures()))
	for k, n := range c.m.packRuns {
		ch <- prometheus.MustNewConstMetric(packRunsDesc, prometheus.CounterValue, n, k.connection, k.operation, k.result)
	}
	for conn, st := range c.m.syncs {
		ch <- prometheus.MustNewConstMetric(syncDurationDesc, prometheus.GaugeValue, st.duration, conn)
		ch <- prometheus.MustNewConstMetric(syncFailuresDesc, prometheus.CounterValue, st.failures, conn)
		if !st.success.IsZero() {
			ch <- prometheus.MustNewConstMetric(syncSuccessDesc, prometheus.GaugeValue, float64(st.success.UnixMilli())/1000, conn)
		}
	}
	for k, n := range c.m.stateLists {
		ch <- prometheus.MustNewConstMetric(stateReadsDesc, prometheus.CounterValue, n, k[0], k[1])
		ch <- prometheus.MustNewConstMetric(stateCacheDesc, prometheus.CounterValue, c.m.stateCacheHits[k], k[0], k[1])
	}
	for conn, st := range c.m.alerts {
		ch <- prometheus.MustNewConstMetric(alertsImportedDesc, prometheus.CounterValue, st.imported, conn)
		ch <- prometheus.MustNewConstMetric(alertsCollapsedDesc, prometheus.CounterValue, st.collapsed, conn)
		ch <- prometheus.MustNewConstMetric(alertsLoopDesc, prometheus.CounterValue, st.loop, conn)
		for reason, n := range st.skipped {
			ch <- prometheus.MustNewConstMetric(alertsSkippedDesc, prometheus.CounterValue, n, conn, reason)
		}
		ch <- prometheus.MustNewConstMetric(alertsLateDesc, prometheus.CounterValue, st.late, conn)
		ch <- prometheus.MustNewConstMetric(alertPollErrorsDesc, prometheus.CounterValue, st.errors, conn)
	}
	waiting, installed, shipped, gauges := c.m.waiting, c.m.installed, c.m.shipped, c.m.gauges
	c.m.mu.Unlock()
	if installed != nil {
		for _, p := range installed() {
			ch <- prometheus.MustNewConstMetric(packInstalledDesc, prometheus.GaugeValue, 1, p.connection, strconv.Itoa(p.version), strconv.Itoa(p.base))
		}
	}
	if shipped != nil {
		if v := shipped(); v > 0 {
			ch <- prometheus.MustNewConstMetric(packShippedDesc, prometheus.GaugeValue, float64(v))
		}
	}
	if gauges != nil {
		if g := gauges(); g != nil {
			for k, n := range g.agents {
				ch <- prometheus.MustNewConstMetric(agentsDesc, prometheus.GaugeValue, n, k[0], k[1])
			}
			for k, n := range g.links {
				ch <- prometheus.MustNewConstMetric(linksDesc, prometheus.GaugeValue, n, k[0], k[1])
			}
			for conn, n := range g.suggestions {
				ch <- prometheus.MustNewConstMetric(suggestionsDesc, prometheus.GaugeValue, n, conn)
			}
		}
	}
	if waiting != nil {
		for conn, n := range waiting() {
			ch <- prometheus.MustNewConstMetric(waitingDesc, prometheus.GaugeValue, float64(n), conn)
		}
	}
	c.collectLoopback(ch)
	c.collectEventBacklog(ch)
	c.collectDeviceState(ch)
	c.collectAlertLag(ch)
}

// collectAlertLag reads how far behind each connection's alert poller
// is: the time since a poll last read everything, or since the import
// was switched on before the first such poll. The cursor is shared by the
// cluster, so every instance answers the same.
func (c *Collector) collectAlertLag(ch chan<- prometheus.Metric) {
	if c.service == nil || c.service.o.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, l := range c.service.alertLags(ctx) {
		ch <- prometheus.MustNewConstMetric(alertLagDesc, prometheus.GaugeValue, l.seconds, l.connection)
		ch <- prometheus.MustNewConstMetric(alertRereadLagDesc, prometheus.GaugeValue, l.reread, l.connection)
	}
	for id, now := range c.service.readerStates(ctx) {
		for _, state := range ReaderStates {
			value := 0.0
			if state == now {
				value = 1
			}
			ch <- prometheus.MustNewConstMetric(alertReaderDesc, prometheus.GaugeValue, value, id, state)
		}
	}
}

func (c *Collector) collectEventBacklog(ch chan<- prometheus.Metric) {
	if c.service == nil || c.service.o.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rows, err := c.service.o.DB.Query(ctx, `SELECT c.id, COUNT(d.id), COALESCE(MIN(d.created_ms), 0)
		FROM wazuh_connections c LEFT JOIN integration_deliveries d
		ON d.target_id = c.id AND d.sink = 'wazuh' AND d.status = 'pending'
		GROUP BY c.id HAVING COUNT(d.id) > 0 OR MAX(c.event_enabled) = 1`)
	if err != nil {
		return
	}
	defer rows.Close()
	now := c.service.o.Now().UnixMilli()
	for rows.Next() {
		var id string
		var waiting, oldest int64
		if err := rows.Scan(&id, &waiting, &oldest); err != nil {
			return
		}
		age := 0.0
		if waiting > 0 {
			age = float64(max(0, now-oldest)) / 1000
		}
		ch <- prometheus.MustNewConstMetric(eventsWaitingDesc, prometheus.GaugeValue, float64(waiting), id)
		ch <- prometheus.MustNewConstMetric(oldestWaitingDesc, prometheus.GaugeValue, age, id)
	}
}

// The most recent check is shared by the cluster and survives a restart.
func (c *Collector) collectLoopback(ch chan<- prometheus.Metric) {
	if c.service == nil || c.service.o.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rows, err := c.service.o.DB.Query(ctx, `SELECT id, event_loopback FROM wazuh_connections WHERE event_loopback <> ''`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		var result LoopbackResult
		if rows.Scan(&id, &raw) != nil || json.Unmarshal([]byte(raw), &result) != nil {
			continue
		}
		ch <- prometheus.MustNewConstMetric(loopbackStateDesc, prometheus.GaugeValue, 1, id, result.State)
		if result.State == "found" {
			ch <- prometheus.MustNewConstMetric(loopbackDelayDesc, prometheus.GaugeValue, result.Delay, id)
		}
	}

}
