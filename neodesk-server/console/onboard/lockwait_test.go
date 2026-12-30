package onboard_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// A code is made while another connection holds the SQLite file longer
// than the API server's statements wait for it: the console waits for the
// API server's answer and makes the code once the file is free, and
// leaves no second code behind. Quick support failed here with "timeout
// of 5000ms exceeded" or store_failed after a commit that took seconds on
// a slow disk (#1123).
func TestACodeIsMadeWhileTheFileIsHeldPastTheAPIServersWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	path := filepath.Join(t.TempDir(), "server.sqlite3")
	sdb, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	apiSrv := api.New(config.DefaultConfig(), storetest.GoServer(t, sdb), peer.NewMap(), nil, "test")
	codes := onboard.NewCodes(goapi.New(apiSrv.InternalHandler()))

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
	const held = 6500 * time.Millisecond
	released := make(chan error, 1)
	go func() {
		time.Sleep(held)
		_, err := hold.ExecContext(context.Background(), `ROLLBACK`)
		_ = hold.Close()
		released <- err
	}()

	start := time.Now()
	code, record, err := codes.Create(ctx, onboard.NewCode{Kind: onboard.KindSupport, Name: "Quick support", TTLSeconds: 3600, MaxUses: 1})
	took := time.Since(start)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if err != nil || code == "" {
		t.Fatalf("Create under a lock held %s: %q, %v after %s; want a code once the file is free", held, code, err, took.Round(time.Millisecond))
	}
	open, err := codes.List(ctx, onboard.KindSupport)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != record.ID {
		t.Fatalf("open support codes %+v, want only %s", open, record.ID)
	}
}

// A code call waits for an API server that answers later than one lock
// wait: waiting out another write before its own still ends in an answer,
// not in "timeout of 5000ms exceeded" (#1123).
func TestACodeCallWaitsForASlowAnswer(t *testing.T) {
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(sqliteuri.LockWait + 700*time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"success":true,"code":"ABCD2345","record":{"id":"c1","kind":"support"}}`))
	})
	code, record, err := onboard.NewCodes(goapi.New(slow)).Create(context.Background(), onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1})
	if err != nil || code != "ABCD2345" || record.ID != "c1" {
		t.Fatalf("Create against a slow answer: %q %+v %v; want the code", code, record, err)
	}
}

// A create whose answer is lost after the API server stored the code (a
// failure it reports as store_failed, as when a PostgreSQL connection drops
// after the upsert committed, or no answer before the deadline) is tried
// once and isn't reported as busy: the code may exist, so "try again"
// would make a second one.
func TestALostAnswerIsNotRetriedNorBusy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter)
		within time.Duration
	}{
		{"store_failed", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"success":false,"error":"store_failed"}`))
		}, time.Minute},
		{"no answer in time", func(w http.ResponseWriter) {
			time.Sleep(time.Second)
			w.WriteHeader(http.StatusCreated)
		}, 300 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			stored := 0
			api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				stored++ // the upsert committed; the answer is what fails
				mu.Unlock()
				tc.answer(w)
			})
			ctx, cancel := context.WithTimeout(context.Background(), tc.within)
			defer cancel()
			_, _, err := onboard.NewCodes(goapi.New(api)).Create(ctx, onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1})
			time.Sleep(1200 * time.Millisecond) // a late handler ends
			mu.Lock()
			defer mu.Unlock()
			if err == nil || errors.Is(err, onboard.ErrBusy) || stored != 1 {
				t.Fatalf("Create with a lost answer: %v, %d codes stored; want a failure that isn't ErrBusy and one code", err, stored)
			}
		})
	}
}

// An explicit database_busy is tried once more, and a second one is ErrBusy.
func TestDatabaseBusyIsTriedOnceMore(t *testing.T) {
	calls := 0
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"success":false,"error":"database_busy"}`))
	})
	_, _, err := onboard.NewCodes(goapi.New(api)).Create(context.Background(), onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1})
	if !errors.Is(err, onboard.ErrBusy) || calls != 2 {
		t.Fatalf("Create against database_busy: %v after %d calls; want ErrBusy after 2", err, calls)
	}
}

// Old codes the creation of a code cleans up first don't take its time
// while another connection holds the SQLite file: the clean-up is one
// statement whose lock failure ends the creation with database_busy after
// one lock wait, instead of one wait per old code and then the code's own.
func TestOldCodesDontTakeTheCreatesWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	path := filepath.Join(t.TempDir(), "server.sqlite3")
	sdb, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	gdb := storetest.GoServer(t, sdb)
	for _, id := range []string{"old1", "old2", "old3"} {
		if err := gdb.SetConfig("pairing_code_"+id, `{"id":"`+id+`","kind":"support","created_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-01T01:00:00Z","uses_left":1}`); err != nil {
			t.Fatal(err)
		}
	}
	apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
	client := goapi.New(apiSrv.InternalHandler())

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
	resp, err := client.Request(ctx, http.MethodPost, "/onboard/codes",
		goapi.Body(onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1}),
		goapi.ValidateStatus(func(int) bool { return true }), goapi.Timeout(time.Minute))
	took := time.Since(start)
	if _, err := hold.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	_ = hold.Close()
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Error string `json:"error"`
	}
	_ = resp.Decode(&out)
	if resp.Status != http.StatusServiceUnavailable || out.Error != "database_busy" || took > sqliteuri.LockWait+2*time.Second {
		t.Fatalf("create under a held file with old codes: %d %q after %s; want 503 database_busy after one lock wait", resp.Status, out.Error, took.Round(time.Millisecond))
	}
	left, err := gdb.ListConfigByPrefix("pairing_code_")
	if err != nil || len(left) != 3 {
		t.Fatalf("old codes after the failed clean-up: %d %v; want all three for the next prune", len(left), err)
	}
}

// 40,000 expired codes (manyCodes) and no open one: making a code deletes
// them all in one statement and answers 201. On SQLite one parameter per
// key went past its limit, the clean-up failed, the old codes counted as
// open and every new code answered too_many_codes for good.
func TestManyExpiredCodesAreDeletedAndDontFillTheList(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		gdb := storetest.GoServer(t, sdb)
		value := `'{"kind":"support","created_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-01T01:00:00Z","uses_left":1}'`
		many := strconv.Itoa(manyCodes)
		fill := sdb.Pick(
			`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < `+many+`) INSERT INTO server_config (key, value) SELECT 'pairing_code_old' || i, `+value+` FROM n`,
			`INSERT INTO server_config (key, value) SELECT 'pairing_code_old' || i, `+value+` FROM generate_series(1, `+many+`) AS i`)
		if _, err := sdb.Exec(ctx, fill); err != nil {
			t.Fatal(err)
		}
		apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
		code, _, err := onboard.NewCodes(goapi.New(apiSrv.InternalHandler())).Create(ctx, onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1})
		if err != nil || code == "" {
			t.Fatalf("create with %d expired codes: %q %v; want a code", manyCodes, code, err)
		}
		left, err := gdb.ListConfigByPrefix("pairing_code_")
		if err != nil || len(left) != 1 {
			t.Fatalf("codes after the create: %d %v; want only the new one", len(left), err)
		}
	})
}

// failingCleanup is the API server's database whose clean-up of codes
// fails with an error that isn't a lock.
type failingCleanup struct{ db.Database }

func (failingCleanup) DeleteConfigKeys(context.Context, []string) error {
	return errors.New("disk I/O error")
}

// A clean-up that fails for another reason than a lock is the store error
// it is: the codes it couldn't delete don't count as open, and the answer
// isn't too_many_codes.
func TestAFailedCleanupIsNoFullList(t *testing.T) {
	sdb := storetest.Migrated(t)
	gdb := storetest.GoServer(t, sdb)
	ctx := context.Background()
	if _, err := sdb.Exec(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600) INSERT INTO server_config (key, value) SELECT 'pairing_code_old' || i, '{"kind":"support","created_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-01T01:00:00Z","uses_left":1}' FROM n`); err != nil {
		t.Fatal(err)
	}
	apiSrv := api.New(config.DefaultConfig(), failingCleanup{gdb}, peer.NewMap(), nil, "test")
	resp, err := goapi.New(apiSrv.InternalHandler()).Request(ctx, http.MethodPost, "/onboard/codes",
		goapi.Body(onboard.NewCode{Kind: onboard.KindSupport, TTLSeconds: 3600, MaxUses: 1}),
		goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Error string `json:"error"`
	}
	_ = resp.Decode(&out)
	if resp.Status != http.StatusInternalServerError || out.Error != "store_failed" {
		t.Fatalf("create after a failed clean-up: %d %q; want 500 store_failed, not too_many_codes", resp.Status, out.Error)
	}
}
