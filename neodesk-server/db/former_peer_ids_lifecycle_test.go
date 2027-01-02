package db

import (
	"errors"
	"testing"
)

// TestHardDeleteReservesOnlyADeviceThatExisted: a reserving hard delete of an
// ID that never had a peers row keeps nothing, and a second delete of an ID
// already gone finds no row and leaves the first reservation's time as it was.
func TestHardDeleteReservesOnlyADeviceThatExisted(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		// An ID that never was a device: reserving delete keeps nothing.
		if err := store.HardDeletePeerReserving("NEVER1"); err != nil {
			t.Fatal(err)
		}
		if f, err := store.GetFormerPeerID("NEVER1"); err != nil || f != nil {
			t.Fatalf("a delete of an unknown ID reserved it: %+v, %v", f, err)
		}

		// A real device: the delete reserves its ID once.
		if err := store.UpsertPeer(&Peer{ID: "DUP1", UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := store.HardDeletePeerReserving("DUP1"); err != nil {
			t.Fatal(err)
		}
		first, err := store.GetFormerPeerID("DUP1")
		if err != nil || first == nil {
			t.Fatalf("the deleted device's ID was not reserved: %v", err)
		}

		// A second delete finds no row and must not move the reservation's time.
		if err := store.HardDeletePeerReserving("DUP1"); err != nil {
			t.Fatal(err)
		}
		again, err := store.GetFormerPeerID("DUP1")
		if err != nil || again == nil {
			t.Fatalf("the reservation went on a second delete: %v", err)
		}
		if !again.GivenUpAt.Equal(first.GivenUpAt.Time) {
			t.Errorf("a second delete moved the reservation time: %s -> %s", first.GivenUpAt, again.GivenUpAt)
		}
	})
}

// TestUpsertUnderFormerIDNeedsPermission: a plain UpsertPeer of a new device
// under an ID another device had fails with ErrPeerIDFormer and leaves the
// reservation, so no caller can take a former ID by writing a row. Only
// UpsertPeerTakingID (an administrator's approval, MeshAgent) takes it, and
// that clears the reservation. The rule lives in the write transaction, so it
// holds on both databases.
func TestUpsertUnderFormerIDNeedsPermission(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.UpsertPeer(&Peer{ID: "GONE1", UUID: "u1", PK: []byte("k1"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := store.HardDeletePeerReserving("GONE1"); err != nil {
			t.Fatal(err)
		}

		// A new device under the former ID: refused, reservation kept, no row.
		err := store.UpsertPeer(&Peer{ID: "GONE1", UUID: "u2", PK: []byte("k2"), Status: "ONLINE"})
		if !errors.Is(err, ErrPeerIDFormer) {
			t.Fatalf("plain upsert under a former ID = %v, want ErrPeerIDFormer", err)
		}
		if f, _ := store.GetFormerPeerID("GONE1"); f == nil {
			t.Error("a refused upsert cleared the reservation")
		}
		if p, _ := store.GetPeer("GONE1"); p != nil {
			t.Errorf("a refused upsert wrote a row: %+v", p)
		}

		// The same write when the caller may take the ID succeeds and frees it.
		if err := store.UpsertPeerTakingID(&Peer{ID: "GONE1", UUID: "u2", PK: []byte("k2"), Status: "ONLINE"}); err != nil {
			t.Fatalf("UpsertPeerTakingID under a former ID = %v, want success", err)
		}
		if f, _ := store.GetFormerPeerID("GONE1"); f != nil {
			t.Errorf("taking the ID did not clear the reservation: %+v", f)
		}
		if st, err := store.GetPeerIDState("GONE1"); err != nil || st != PeerIDActive {
			t.Fatalf("after taking the ID its state is %q, %v; want active", st, err)
		}
	})
}

// TestBinDeviceIDIsInUseNotFormer: a device in the bin (a soft delete) keeps
// its ID in use, so the ID is soft-deleted, never a former one, and no
// former_peer_ids row is written. Only an administrator's permanent delete
// keeps the ID as a former one.
func TestBinDeviceIDIsInUseNotFormer(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.UpsertPeer(&Peer{ID: "BIN1", UUID: "u1", PK: []byte("k1"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeletePeer("BIN1"); err != nil {
			t.Fatal(err)
		}
		if st, err := store.GetPeerIDState("BIN1"); err != nil || st != PeerIDSoftDeleted {
			t.Fatalf("a binned device's ID is %q, %v; want %q", st, err, PeerIDSoftDeleted)
		}
		if f, err := store.GetFormerPeerID("BIN1"); err != nil || f != nil {
			t.Fatalf("a binned device left a former row: %+v, %v", f, err)
		}
	})
}

// TestRestoreRemovesTheFormerRow: an administrator's permanent delete keeps the
// ID as a former one; restoring the device (as from a backup) removes that row,
// so the device holds its ID again without waiting.
func TestRestoreRemovesTheFormerRow(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.UpsertPeer(&Peer{ID: "DEL2", UUID: "u2", PK: []byte("k2"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := store.HardDeletePeerReserving("DEL2"); err != nil {
			t.Fatal(err)
		}
		if st, err := store.GetPeerIDState("DEL2"); err != nil || st != PeerIDFormer {
			t.Fatalf("a permanently deleted ID is %q, %v; want %q", st, err, PeerIDFormer)
		}
		if err := store.RestorePeer("DEL2"); err != nil {
			t.Fatal(err)
		}
		if f, err := store.GetFormerPeerID("DEL2"); err != nil || f != nil {
			t.Fatalf("restore left the former row: %+v, %v", f, err)
		}
	})
}
