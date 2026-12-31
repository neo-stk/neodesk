package maintenance

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The metrics of the maintenance windows and paused rules, read from the
// database on every scrape.
var (
	heldDesc = prometheus.NewDesc("neodesk_maintenance_held_alerts",
		"Alerts a maintenance window held instead of sending, by window", []string{"window_id", "window"}, nil)
	runningDesc = prometheus.NewDesc("neodesk_maintenance_windows_running",
		"Maintenance windows that hold alerts now, their grace time included", nil, nil)
	pausedDesc = prometheus.NewDesc("neodesk_alert_rules_paused",
		"Alert rules paused until a time", nil, nil)
	mutedDesc = prometheus.NewDesc("neodesk_alert_rules_muted_devices",
		"Alert rules muted for one device until a time, counted per rule and device", nil, nil)
)

// Collector is the service's metrics for a Prometheus registry.
type Collector struct{ s *Service }

// Collector returns the service's metrics.
func (s *Service) Collector() *Collector { return &Collector{s: s} }

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- heldDesc
	ch <- runningDesc
	ch <- pausedDesc
	ch <- mutedDesc
}

// Collect implements prometheus.Collector. A window's held alerts are
// reported while the window exists; a deleted window's are not.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db := c.s.o.DB
	windows, err := ListWindows(ctx, db)
	if err != nil {
		return
	}
	held, _ := HeldCounts(ctx, db)
	now := c.s.o.Now()
	running := 0
	for _, w := range windows {
		ch <- prometheus.MustNewConstMetric(heldDesc, prometheus.GaugeValue, float64(held[w.ID]), w.ID, w.Name)
		if _, ok := HoldRun(w, c.s.ZoneOf(ctx, w), now); ok {
			running++
		}
	}
	ch <- prometheus.MustNewConstMetric(runningDesc, prometheus.GaugeValue, float64(running))
	var paused, muted int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_snoozes WHERE (device_id = '' OR created_by = 'brake') AND (until_ms = 0 OR until_ms > ?)`, now.UnixMilli()).Scan(&paused)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_snoozes WHERE device_id <> '' AND created_by <> 'brake' AND (until_ms = 0 OR until_ms > ?)`, now.UnixMilli()).Scan(&muted)
	ch <- prometheus.MustNewConstMetric(pausedDesc, prometheus.GaugeValue, float64(paused))
	ch <- prometheus.MustNewConstMetric(mutedDesc, prometheus.GaugeValue, float64(muted))
}
