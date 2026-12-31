package db

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPeerMetricsSendShortFloats: a stored heartbeat metric goes out as the
// number it was, 12.3 and not the 12.300000190734863 of the four-byte REAL
// column PostgreSQL keeps it in (BUGS D18).
func TestPeerMetricsSendShortFloats(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		// The PostgreSQL test database is shared: a peer of this run only,
		// its metrics removed afterwards
		peerID := "D18-" + strings.ReplaceAll(t.Name(), "/", "-")
		if pg, ok := database.(*PostgresDB); ok {
			clean := func() { _, _ = pg.pool.Exec(pg.ctx, `DELETE FROM peer_metrics WHERE peer_id = $1`, peerID) }
			clean()
			t.Cleanup(clean)
		}
		if err := database.SavePeerMetric(peerID, 12.3, 45.6, 0.1); err != nil {
			t.Fatal(err)
		}
		metrics, err := database.GetPeerMetrics(peerID, 10)
		if err != nil || len(metrics) != 1 {
			t.Fatalf("GetPeerMetrics: %v %v", metrics, err)
		}
		latest, err := database.GetLatestPeerMetric(peerID)
		if err != nil || latest == nil {
			t.Fatalf("GetLatestPeerMetric: %v %v", latest, err)
		}
		for name, m := range map[string]*PeerMetric{"GetPeerMetrics": metrics[0], "GetLatestPeerMetric": latest} {
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if want := `"cpu_percent":12.3,"memory_percent":45.6,"disk_percent":0.1,`; !strings.Contains(string(raw), want) {
				t.Errorf("%s: %s, want it to hold %s", name, raw, want)
			}
		}
	})
}

// TestPeerUsageKeepsUnknownValuesAndNetworkRates: a usage sample stores a
// value the device did not measure as NULL (null in JSON, not 0) and the
// network rates next to CPU, memory and disk (L480).
func TestPeerUsageKeepsUnknownValuesAndNetworkRates(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		peerID := "L480-" + strings.ReplaceAll(t.Name(), "/", "-")
		if pg, ok := database.(*PostgresDB); ok {
			clean := func() { _, _ = pg.pool.Exec(pg.ctx, `DELETE FROM peer_metrics WHERE peer_id = $1`, peerID) }
			clean()
			t.Cleanup(clean)
		}
		if err := database.SavePeerUsage(peerID, PeerUsage{CPU: new(float64(37.5)), Memory: new(float64(41.25)), Disk: new(float64(22.5)), NetRx: new(float64(1100)), NetTx: new(float64(30))}); err != nil {
			t.Fatal(err)
		}
		if err := database.SavePeerUsage(peerID, PeerUsage{Memory: new(float64(30))}); err != nil {
			t.Fatal(err)
		}
		metrics, err := database.GetPeerMetrics(peerID, 10)
		if err != nil || len(metrics) != 2 {
			t.Fatalf("GetPeerMetrics: %v %v", metrics, err)
		}
		newest, _ := json.Marshal(metrics[0])
		oldest, _ := json.Marshal(metrics[1])
		if want := `"cpu_percent":null,"memory_percent":30,"disk_percent":null,"created_at"`; !strings.Contains(string(newest), want) {
			t.Errorf("newest %s, want it to hold %s", newest, want)
		}
		if want := `"cpu_percent":37.5,"memory_percent":41.25,"disk_percent":22.5,"received_bps":1100,"transmitted_bps":30,`; !strings.Contains(string(oldest), want) {
			t.Errorf("oldest %s, want it to hold %s", oldest, want)
		}
	})
}

// A database from before the formats standard holds the network rates in
// bytes per second as net_rx_bps and net_tx_bps: the migration moves them
// into received_bps and transmitted_bps as bits per second, once, and the
// old columns go.
func TestPeerMetricsRatesMoveToBitsPerSecond(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		peerID := "RATES-" + strings.ReplaceAll(t.Name(), "/", "-")
		exec := func(query string, args ...any) error {
			if pg, ok := database.(*PostgresDB); ok {
				_, err := pg.pool.Exec(pg.ctx, query, args...)
				return err
			}
			_, err := database.(*SQLiteDB).db.Exec(strings.ReplaceAll(strings.ReplaceAll(query, "$1", "?"), "$2", "?"), args...)
			return err
		}
		if err := exec(`DELETE FROM peer_metrics WHERE peer_id = $1`, peerID); err != nil {
			t.Fatal(err)
		}
		for _, column := range []string{"net_rx_bps", "net_tx_bps"} {
			if err := exec(`ALTER TABLE peer_metrics ADD COLUMN ` + column + ` REAL`); err != nil {
				t.Fatal(err)
			}
		}
		if err := exec(`INSERT INTO peer_metrics (peer_id, cpu_usage, memory_usage, disk_usage, net_rx_bps, net_tx_bps) VALUES ($1, 1, 2, 3, 1100, 30)`, peerID); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := database.Migrate(); err != nil {
				t.Fatalf("migrate %d: %v", i, err)
			}
		}
		metrics, err := database.GetPeerMetrics(peerID, 1)
		if err != nil || len(metrics) != 1 {
			t.Fatalf("GetPeerMetrics: %v %v", metrics, err)
		}
		if m := metrics[0]; m.NetRx == nil || *m.NetRx != 8800 || m.NetTx == nil || *m.NetTx != 240 {
			t.Errorf("rates after the migration: %v %v, want 8800 and 240 bits per second", m.NetRx, m.NetTx)
		}
		if err := exec(`SELECT net_rx_bps FROM peer_metrics`); err == nil {
			t.Error("the column net_rx_bps is still there")
		}
	})
}
