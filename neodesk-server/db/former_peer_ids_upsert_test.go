package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestUpsertFailingInsertKeepsReservation: UpsertPeer clears a former-ID
// reservation and writes the peers row in one transaction, so an insert that
// fails leaves the reservation and writes no row. A BEFORE INSERT trigger on
// peers forces the failure, on both databases.
func TestUpsertFailingInsertKeepsReservation(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.UpsertPeer(&Peer{ID: "FAIL1", UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := store.HardDeletePeerReserving("FAIL1"); err != nil {
			t.Fatal(err)
		}

		// Make the next insert into peers fail.
		execEither(t, store,
			`CREATE TRIGGER peers_no_insert BEFORE INSERT ON peers BEGIN SELECT RAISE(ABORT, 'no insert'); END`,
			`CREATE FUNCTION peers_no_insert() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'no insert'; END; $$ LANGUAGE plpgsql;
			 CREATE TRIGGER peers_no_insert BEFORE INSERT ON peers FOR EACH ROW EXECUTE FUNCTION peers_no_insert()`)

		// A permitted caller would clear the reservation, but the insert fails.
		if err := store.UpsertPeerTakingID(&Peer{ID: "FAIL1", UUID: "u2", PK: []byte("k2"), Status: "ONLINE"}); err == nil {
			t.Fatal("UpsertPeerTakingID with a failing insert returned no error")
		}
		if f, _ := store.GetFormerPeerID("FAIL1"); f == nil {
			t.Error("a failing insert dropped the reservation")
		}
		if p, _ := store.GetPeer("FAIL1"); p != nil {
			t.Errorf("a failing insert left a peers row: %+v", p)
		}
	})
}

// TestUpsertPostgresRaceEndsInFormer: on PostgreSQL a device's ID can be
// changed on another connection between an upsert's count and its insert. The
// other connection renames the row and reserves the old ID and commits while
// the upsert waits on the row lock; the look after the insert then catches the
// reservation, so a plain caller ends in ErrPeerIDFormer and no new device
// stands on the former ID.
func TestUpsertPostgresRaceEndsInFormer(t *testing.T) {
	dsn := pgTestDSN(t, pgFreshDatabase(t), nil)
	store := openTestPostgres(t, dsn)
	ctx := context.Background()

	const oldID, newID = "RACEOLD1", "RACENEW1"
	if err := store.UpsertPeer(&Peer{ID: oldID, UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}

	// Another connection changes the ID oldID -> newID and reserves oldID, in a
	// transaction it holds open until the upsert below is waiting on the row.
	other, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	tx, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE peers SET id = $1 WHERE id = $2`, newID, oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO former_peer_ids (id, given_up_at) VALUES ($1, now())`, oldID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- store.UpsertPeer(&Peer{ID: oldID, UUID: "u2", PK: []byte("k2"), Status: "ONLINE"})
	}()

	// Wait until the upsert is blocked on the row lock the other tx holds, then
	// commit so it can proceed and meet the reservation.
	waitForBlocked(t, ctx, dsn)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, ErrPeerIDFormer) {
			t.Fatalf("the upsert that raced an ID change = %v, want ErrPeerIDFormer", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the upsert did not return after the ID change committed")
	}
	if f, _ := store.GetFormerPeerID(oldID); f == nil {
		t.Error("the reservation the ID change wrote was cleared")
	}
	if p, _ := store.GetPeer(oldID); p != nil {
		t.Errorf("a new device stood on the former ID: %+v", p)
	}
}

// waitForBlocked returns once a connection is waiting on a lock it has not been
// granted (the upsert blocked on the other transaction's row), or fails after a
// few seconds.
func waitForBlocked(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	mon, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Close(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := mon.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the upsert never blocked on the row lock")
}
