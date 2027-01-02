package db

import "testing"

// TestTwoServersShareAFormerIDReservation: with two server instances on one
// PostgreSQL, an ID that one server keeps as a former one (after an ID change)
// is a former one on the other too. When the ID is in use again, both servers
// stop holding it. The reservation lives in the shared database, so both
// servers apply the rule the same way.
func TestTwoServersShareAFormerIDReservation(t *testing.T) {
	name := pgFreshDatabase(t)
	dsn := pgTestDSN(t, name, nil)
	serverA := openTestPostgres(t, dsn)
	serverB := openTestPostgres(t, dsn)

	const oldID, newID = "OLDID100", "NEWID200"
	uuid := "machine-uuid-aaaa"
	pk := []byte("device-public-key-aaaa")

	if err := serverA.UpsertPeer(&Peer{ID: oldID, UUID: uuid, PK: pk, Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	// The device changes its own ID on server A: OLDID100 becomes a former ID.
	if err := serverA.ChangePeerID(oldID, newID, "client"); err != nil {
		t.Fatal(err)
	}

	// Server B, another instance on the same database, sees the reservation.
	if state, err := serverB.GetPeerIDState(oldID); err != nil || state != PeerIDFormer {
		t.Fatalf("server B sees state %q, %v; want %q", state, err, PeerIDFormer)
	}
	former, err := serverB.GetFormerPeerID(oldID)
	if err != nil || former == nil {
		t.Fatalf("server B has no former row: %v", err)
	}

	// Once the ID is in use again on server A, server B no longer holds it.
	if err := serverA.ClearFormerPeerID(oldID); err != nil {
		t.Fatal(err)
	}
	if state, err := serverB.GetPeerIDState(oldID); err != nil || state == PeerIDFormer {
		t.Fatalf("server B still calls a freed ID former: %q, %v", state, err)
	}
	if former, err := serverB.GetFormerPeerID(oldID); err != nil || former != nil {
		t.Fatalf("server B still has the former row after release: %+v, %v", former, err)
	}
}
