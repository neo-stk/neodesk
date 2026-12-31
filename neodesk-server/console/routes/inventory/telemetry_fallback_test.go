package inventory_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func ensureTelemetrySnapshotsTable(t *testing.T, db *store.DB) {
	t.Helper()
	ddl := db.Pick(`CREATE TABLE IF NOT EXISTS device_telemetry_snapshots (
		device_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		sample_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'ok',
		payload TEXT NOT NULL DEFAULT '{}',
		collected_at TEXT NOT NULL DEFAULT '',
		received_at TEXT DEFAULT (datetime('now')),
		PRIMARY KEY (device_id, kind)
	)`, `CREATE TABLE IF NOT EXISTS device_telemetry_snapshots (
		device_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		sample_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'ok',
		payload JSONB NOT NULL DEFAULT '{}'::jsonb,
		collected_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		PRIMARY KEY (device_id, kind)
	)`)
	if _, err := db.Exec(context.Background(), ddl); err != nil {
		t.Fatalf("create device_telemetry_snapshots: %v", err)
	}
}

func TestInventoryCombinesDesktopHardwareSnapshots(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ensureTelemetrySnapshotsTable(t, db)
		api := routetest.NewAPI()
		api.Fallback = func(c routetest.Call) routetest.Reply {
			if c.Method == "GET" && c.Target == "/api/peers" {
				return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"AGENT1","hostname":"agent-1"},{"id":"DESK1","hostname":"desk-1"},{"id":"DESK2","hostname":"desk-2"},{"id":"ERR1","hostname":"err-1"}]}`}
			}
			return routetest.Reply{Status: 200, Body: `{"targets":[]}`}
		}
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		ctx := context.Background()

		// AGENT1 has a rich device_inventory upload plus a simpler hardware snapshot.
		for _, q := range []string{
			`INSERT INTO device_inventory (device_id, hardware, software, collected_at, received_at) VALUES (
				'AGENT1',
				'{"hostname":"agent-rich","os_name":"Ubuntu 24.04","cpu":{"brand":"EPYC 9654","logical_cores":32},"memory":{"total_bytes":68719476736,"used_bytes":17179869184},"disks":[{"mount_point":"/","total_bytes":500000000000,"used_bytes":100000000000}]}',
				'{"apps":[{"name":"nginx","version":"1.24"}]}',
				'2026-12-20T10:00:00Z',
				'2026-12-20T10:00:05Z'
			)`,
			`INSERT INTO device_telemetry_snapshots (device_id, kind, status, payload, collected_at, received_at) VALUES (
				'AGENT1', 'hardware', 'ok',
				'{"hostname":"agent-snap","os":"ubuntu / Ubuntu 24.04","cpu_name":"Snap CPU","cpu_cores":4,"memory_gb":8}',
				'2026-12-20T10:05:00Z', '2026-12-20T10:05:05Z'
			)`,
			// DESK1 reports only desktop hardware + metrics snapshots (no device_inventory row).
			`INSERT INTO device_telemetry_snapshots (device_id, kind, status, payload, collected_at, received_at) VALUES (
				'DESK1', 'hardware', 'ok',
				'{"hostname":"workstation-01","os":"windows / Windows 11 Pro - 23H2","cpu_name":"Intel Core i7-13700K","cpu_cores":24,"cpu_physical_cores":16,"memory_gb":32,"architecture":"x86_64"}',
				'2026-12-20T11:00:00Z', '2026-12-20T11:00:05Z'
			)`,
			`INSERT INTO device_telemetry_snapshots (device_id, kind, status, payload, collected_at, received_at) VALUES (
				'DESK1', 'metrics', 'ok',
				'{"cpu_percent":25.5,"cpu_window_seconds":60,"memory_percent":50}',
				'2026-12-20T11:01:00Z', '2026-12-20T11:01:05Z'
			)`,
			// DESK2 uses os_full and memory_bytes.
			`INSERT INTO device_telemetry_snapshots (device_id, kind, status, payload, collected_at, received_at) VALUES (
				'DESK2', 'hardware', 'ok',
				'{"hostname":"laptop-02","os_full":"macOS 15.2","cpu_name":"Apple M3","cpu_cores":8,"memory_bytes":17179869184}',
				'2026-12-20T09:00:00Z', '2026-12-20T09:00:05Z'
			)`,
			// ERR1 failed hardware collection and must not appear as a hardware report.
			`INSERT INTO device_telemetry_snapshots (device_id, kind, status, payload, collected_at, received_at) VALUES (
				'ERR1', 'hardware', 'error',
				'{"hostname":"broken-01"}',
				'2026-12-20T12:00:00Z', '2026-12-20T12:00:05Z'
			)`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("seed %s: %v", q, err)
			}
		}

		admin := w.As("admin")
		listRes := admin.Do("GET", "/api/inventory", "")
		if listRes.Status != http.StatusOK {
			t.Fatalf("GET /api/inventory: %d %s", listRes.Status, listRes.Body)
		}
		var listBody struct {
			Total   int `json:"total"`
			Devices []struct {
				DeviceID         string   `json:"device_id"`
				Hostname         string   `json:"hostname"`
				OS               string   `json:"os"`
				CPU              string   `json:"cpu"`
				CPUCores         float64  `json:"cpu_cores"`
				CPUPercent       *float64 `json:"cpu_percent"`
				MemoryTotalBytes float64  `json:"memory_total_bytes"`
				MemoryUsedBytes  float64  `json:"memory_used_bytes"`
				DiskCount        int      `json:"disk_count"`
				SoftwareCount    int      `json:"software_count"`
			} `json:"devices"`
		}
		if err := json.Unmarshal([]byte(listRes.Body), &listBody); err != nil {
			t.Fatalf("decode list: %v (%s)", err, listRes.Body)
		}
		if listBody.Total != 3 || len(listBody.Devices) != 3 {
			t.Fatalf("got %d devices (total %d), want 3 (AGENT1, DESK1, DESK2): %s", len(listBody.Devices), listBody.Total, listRes.Body)
		}
		byID := map[string]int{}
		for i, d := range listBody.Devices {
			byID[d.DeviceID] = i
		}
		agentIdx, ok := byID["AGENT1"]
		if !ok {
			t.Fatalf("AGENT1 missing: %s", listRes.Body)
		}
		agent := listBody.Devices[agentIdx]
		if agent.Hostname != "agent-rich" || agent.DiskCount != 1 || agent.SoftwareCount != 1 {
			t.Errorf("AGENT1 lost rich device_inventory fields: %+v", agent)
		}
		desk1Idx, ok := byID["DESK1"]
		if !ok {
			t.Fatalf("DESK1 missing from list: %s", listRes.Body)
		}
		desk1 := listBody.Devices[desk1Idx]
		if desk1.Hostname != "workstation-01" || desk1.CPU != "Intel Core i7-13700K" || desk1.CPUCores != 24 {
			t.Errorf("DESK1 hardware fields mismatch: %+v", desk1)
		}
		if desk1.CPUPercent == nil || *desk1.CPUPercent != 25.5 {
			t.Errorf("DESK1 cpu_percent = %v, want 25.5", desk1.CPUPercent)
		}
		wantMem := float64(32 * (1 << 30))
		if desk1.MemoryTotalBytes != wantMem || desk1.MemoryUsedBytes != wantMem/2 {
			t.Errorf("DESK1 memory total=%v used=%v, want %v / %v", desk1.MemoryTotalBytes, desk1.MemoryUsedBytes, wantMem, wantMem/2)
		}
		desk2Idx, ok := byID["DESK2"]
		if !ok {
			t.Fatalf("DESK2 missing from list: %s", listRes.Body)
		}
		if got := listBody.Devices[desk2Idx]; got.OS != "macOS 15.2" || got.MemoryTotalBytes != 17179869184 {
			t.Errorf("DESK2 fields mismatch: %+v", got)
		}

		// Detail endpoint for DESK1 returns 200 with mapped hardware instead of 404.
		detailRes := admin.Do("GET", "/api/inventory/DESK1", "")
		if detailRes.Status != http.StatusOK {
			t.Fatalf("GET /api/inventory/DESK1: %d %s", detailRes.Status, detailRes.Body)
		}
		var detailBody struct {
			DeviceID string `json:"device_id"`
			Hardware struct {
				Hostname     string `json:"hostname"`
				OSName       string `json:"os_name"`
				Architecture string `json:"architecture"`
				CPU          struct {
					Brand         string  `json:"brand"`
					LogicalCores  float64 `json:"logical_cores"`
					PhysicalCores float64 `json:"physical_cores"`
					UsagePercent  float64 `json:"usage_percent"`
				} `json:"cpu"`
				Memory struct {
					TotalBytes float64 `json:"total_bytes"`
					UsedBytes  float64 `json:"used_bytes"`
				} `json:"memory"`
			} `json:"hardware"`
		}
		if err := json.Unmarshal([]byte(detailRes.Body), &detailBody); err != nil {
			t.Fatalf("decode detail: %v (%s)", err, detailRes.Body)
		}
		if detailBody.DeviceID != "DESK1" || detailBody.Hardware.Hostname != "workstation-01" ||
			detailBody.Hardware.CPU.Brand != "Intel Core i7-13700K" || detailBody.Hardware.CPU.PhysicalCores != 16 ||
			detailBody.Hardware.Architecture != "x86_64" || detailBody.Hardware.Memory.TotalBytes != wantMem {
			t.Errorf("DESK1 detail mismatch: %+v", detailBody)
		}
		if errRes := admin.Do("GET", "/api/inventory/ERR1", ""); errRes.Status != http.StatusNotFound {
			t.Errorf("GET /api/inventory/ERR1: %d %s, want 404", errRes.Status, errRes.Body)
		}
	})
}
