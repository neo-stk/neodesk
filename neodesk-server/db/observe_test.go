package db

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/metrics"
)

// dbMetricValue reads one sample of the collector's output, -1 when it
// is missing.
func dbMetricValue(t *testing.T, mc *metrics.Collector, series string) float64 {
	t.Helper()
	var out bytes.Buffer
	if err := mc.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, series+" "); ok {
			v, err := strconv.ParseFloat(rest, 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	return -1
}

// TestMain runs the package's tests with statement metrics on, as the
// server runs by default, so every test goes through the timing wrapper.
func TestMain(m *testing.M) {
	SetMetrics(metrics.New(metrics.Settings{DB: true}).DB())
	os.Exit(m.Run())
}

// withDBMetrics turns statement metrics on for the databases the test
// opens.
func withDBMetrics(t *testing.T) *metrics.Collector {
	t.Helper()
	mc := metrics.New(metrics.Settings{DB: true})
	prev := queryMetrics.Load()
	SetMetrics(mc.DB())
	t.Cleanup(func() { SetMetrics(prev) })
	return mc
}

func checkStatementMetrics(t *testing.T, mc *metrics.Collector, store Database, driver string) {
	t.Helper()
	before := dbMetricValue(t, mc, `neodesk_db_query_duration_seconds_count{driver="`+driver+`",op="query"}`)
	if _, err := store.GetBannedPeerCount(); err != nil {
		t.Fatal(err)
	}
	after := dbMetricValue(t, mc, `neodesk_db_query_duration_seconds_count{driver="`+driver+`",op="query"}`)
	if after < before+1 || after < 1 {
		t.Errorf("%s: query count %v -> %v after a query", driver, before, after)
	}
	if v := dbMetricValue(t, mc, `neodesk_db_query_duration_seconds_count{driver="`+driver+`",op="exec"}`); v < 1 {
		t.Errorf("%s: Migrate's statements are not counted as exec (%v)", driver, v)
	}
	ps, ok := store.(PoolStatser)
	if !ok {
		t.Fatalf("%s has no pool stats", driver)
	}
	mc.DB().AddPool(ps.PoolStats)
	if v := dbMetricValue(t, mc, `neodesk_db_pool_max_connections{driver="`+driver+`"}`); v < 1 {
		t.Errorf("%s: pool max %v", driver, v)
	}
	if v := dbMetricValue(t, mc, `neodesk_db_pool_connections{driver="`+driver+`",state="idle"}`); v < 0 {
		t.Errorf("%s: no idle gauge", driver)
	}
}

// The server's SQLite database times its statements while metrics are on.
func TestSQLiteStatementMetrics(t *testing.T) {
	mc := withDBMetrics(t)
	checkStatementMetrics(t, mc, newTestDB(t), "sqlite")
}

// The server's PostgreSQL database times its statements while metrics are on.
func TestPostgresStatementMetrics(t *testing.T) {
	dsn := pgTestDSN(t, pgFreshDatabase(t), nil)
	mc := withDBMetrics(t)
	checkStatementMetrics(t, mc, openTestPostgres(t, dsn), "postgres")
}

// With METRICS_DB off nothing is timed.
func TestDBMetricsOff(t *testing.T) {
	mc := metrics.New(metrics.Settings{DB: true})
	prev := queryMetrics.Load()
	SetMetrics(nil)
	t.Cleanup(func() { SetMetrics(prev) })
	store := newTestDB(t)
	if _, err := store.GetBannedPeerCount(); err != nil {
		t.Fatal(err)
	}
	if v := dbMetricValue(t, mc, `neodesk_db_query_duration_seconds_count{driver="sqlite",op="query"}`); v > 0 {
		t.Errorf("a database opened with metrics off was timed (%v)", v)
	}
}

func TestStatementOp(t *testing.T) {
	for q, want := range map[string]string{
		"SELECT 1": "query", "  select x": "query", "WITH a AS (SELECT 1) SELECT * FROM a": "query",
		"PRAGMA table_info(x)": "query", "INSERT INTO x VALUES (1)": "exec", "UPDATE x SET y=1": "exec",
		"CREATE TABLE x (a)": "exec", "": "exec",
	} {
		if got := statementOp(q); got != want {
			t.Errorf("statementOp(%q) = %q, want %q", q, got, want)
		}
	}
}
