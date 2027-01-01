package db

import (
	"testing"
)

// TestHeadlessShellUserFollowsTheDevice (A283): the shell user the
// console sets is read back, replaced, listed and removed with "", moves
// with an ID change and goes with a permanent delete, on SQLite and
// PostgreSQL.
func TestHeadlessShellUserFollowsTheDevice(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, id := range []string{"SHELL001", "SHELL002", "SHELL003"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := database.HeadlessShellUser("SHELL001"); err != nil || got != "" {
			t.Fatalf("before a set: %q %v", got, err)
		}
		for _, user := range []string{"ops", "deploy"} {
			if err := database.SetHeadlessShellUser("SHELL001", user, "admin", "2026-11-29T10:00:00Z"); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := database.HeadlessShellUser("SHELL001"); err != nil || got != "deploy" {
			t.Fatalf("after a replace: %q %v", got, err)
		}
		if err := database.SetHeadlessShellUser("SHELL002", "root", "admin", "2026-11-29T10:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if err := database.SetHeadlessShellUser("SHELL003", "web", "admin", "2026-11-29T10:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if err := database.SetHeadlessShellUser("SHELL001", "", "admin", "2026-11-29T11:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if got, _ := database.HeadlessShellUser("SHELL001"); got != "" {
			t.Errorf("after a clear: %q", got)
		}
		if err := database.HardDeletePeer("SHELL002"); err != nil {
			t.Fatal(err)
		}
		if got, _ := database.HeadlessShellUser("SHELL002"); got != "" {
			t.Errorf("a permanently deleted device keeps its shell user %q", got)
		}
		if err := database.ChangePeerID("SHELL003", "SHELL009", "test"); err != nil {
			t.Fatal(err)
		}
		if got, _ := database.HeadlessShellUser("SHELL009"); got != "web" {
			t.Errorf("after an ID change the new ID has %q", got)
		}
		if got, _ := database.HeadlessShellUser("SHELL003"); got != "" {
			t.Errorf("after an ID change the old ID keeps %q", got)
		}
	})
}

// TestConnectionSessionKind (A284): marking a relay session sets the kind
// and the account on its row, or adds a row for the device when signal
// wrote none; the list carries the kind.
func TestConnectionSessionKind(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		if _, err := database.StartPeerConnectionSession(&PeerConnectionSession{
			HostID: "SRV00001", PeerID: "panel-web-remote", Username: "web_remote", Transport: "request_relay", RelayUUID: "relay-1",
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.MarkConnectionSessionKind("relay-1", "SRV00001", "terminal", "anna"); err != nil {
			t.Fatal(err)
		}
		if err := database.MarkConnectionSessionKind("relay-2", "SRV00002", "files", "ben"); err != nil {
			t.Fatal(err)
		}
		if err := database.MarkConnectionSessionKind("", "SRV00002", "files", "ben"); err == nil {
			t.Error("a mark without a relay uuid passed")
		}
		one, err := database.ListPeerConnectionSessions("SRV00001", 10)
		if err != nil || len(one) != 1 || one[0].Kind != "terminal" || one[0].Username != "anna" || one[0].RelayUUID != "relay-1" {
			t.Fatalf("marked row: %+v %v", one, err)
		}
		two, err := database.ListPeerConnectionSessions("SRV00002", 10)
		if err != nil || len(two) != 1 || two[0].Kind != "files" || two[0].Username != "ben" || two[0].Source != "shell" || !two[0].Active {
			t.Fatalf("added row: %+v %v", two, err)
		}
		if err := database.EndPeerConnectionSessionByRelay("relay-2"); err != nil {
			t.Fatal(err)
		}
		if two, _ = database.ListPeerConnectionSessions("SRV00002", 10); len(two) != 1 || two[0].Active {
			t.Errorf("the added row did not end with its relay session: %+v", two)
		}
	})
}
