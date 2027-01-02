package timesync

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/internal/sqliteuri"
)

// The check every minute writes its status only when the state changed,
// so on SQLite it doesn't wait for a file another connection holds, with
// every API request behind it (#1123). A change of state is still kept.
func TestCheckWithTheSameStateDoesNotWaitForTheFile(t *testing.T) {
	old := osClockSyncedReader
	defer func() { osClockSyncedReader = old }()
	synced := true
	osClockSyncedReader = func() *bool { v := synced; return &v }

	path := filepath.Join(t.TempDir(), "api.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(database, Config{Servers: []string{"127.0.0.1:9"}, QueryTimeout: 100 * time.Millisecond, TrustOSNTP: true})
	if st := svc.CheckNow(); !st.Synced {
		t.Fatalf("first check: %+v", st)
	}

	ctx := context.Background()
	other, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	hold, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	svc.CheckNow()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("a check with the same state under a held lock took %s; want it at once", took.Round(time.Millisecond))
	}
	if _, err := hold.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	_ = hold.Close()

	synced = false
	svc.CheckNow()
	stored, err := database.GetConfig("timesync_last_status")
	var st Status
	if err != nil || json.Unmarshal([]byte(stored), &st) != nil || st.Synced || st.LastError == "" {
		t.Fatalf("stored after the clock lost its sync: %s, %v", stored, err)
	}
}
