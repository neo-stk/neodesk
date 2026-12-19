package wazuh

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestEnsureAddsActionAndWaveToOldAgentJobs verifies that an install whose
// wazuh_agent_jobs table was created before action and wave existed gets both
// columns on Ensure, with their defaults, and that running Ensure again is a
// no-op (#1132).
func TestEnsureAddsActionAndWaveToOldAgentJobs(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, db.Pick(`CREATE TABLE wazuh_agent_jobs (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			device_key TEXT NOT NULL DEFAULT '',
			signing_fp TEXT NOT NULL DEFAULT '',
			conn_gen INTEGER NOT NULL DEFAULT 0,
			ref TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			registered_ms INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			fresh INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			task_id INTEGER NOT NULL DEFAULT 0,
			run_id INTEGER NOT NULL DEFAULT 0,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			PRIMARY KEY (connection_id, device_id)
		)`, `CREATE TABLE wazuh_agent_jobs (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			device_key TEXT NOT NULL DEFAULT '',
			signing_fp TEXT NOT NULL DEFAULT '',
			conn_gen BIGINT NOT NULL DEFAULT 0,
			ref TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			registered_ms BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			fresh INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			task_id BIGINT NOT NULL DEFAULT 0,
			run_id BIGINT NOT NULL DEFAULT 0,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL,
			PRIMARY KEY (connection_id, device_id)
		)`)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO wazuh_agent_jobs (connection_id, device_id, state, requested_ms, updated_ms)
			VALUES ('wzc_old', 'dev_1', 'installed', 1000, 2000)`); err != nil {
			t.Fatal(err)
		}

		if err := Ensure(ctx, db); err != nil {
			t.Fatalf("first Ensure: %v", err)
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatalf("second Ensure: %v", err)
		}

		for _, col := range []string{"action", "wave"} {
			n, err := columnCount(ctx, db, "wazuh_agent_jobs", col)
			if err != nil {
				t.Fatalf("columnCount(%s): %v", col, err)
			}
			if n != 1 {
				t.Fatalf("column %s count = %d, want 1", col, n)
			}
		}

		j, err := loadJob(ctx, db, "wzc_old", "dev_1")
		if err != nil {
			t.Fatalf("loadJob: %v", err)
		}
		if j == nil {
			t.Fatal("loadJob returned nil")
		}
		if j.Action != "ensure" || j.Wave != 0 {
			t.Fatalf("migrated job action=%q wave=%d, want ensure/0", j.Action, j.Wave)
		}
	})
}
