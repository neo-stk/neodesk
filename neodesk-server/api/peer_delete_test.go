package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestDeleteCascadeOnlyToTheNamedLinkedPeers: a delete with cascade and
// cascade_only deletes the linked peers named there and keeps a peer linked
// that the list leaves out, as one linked after the console checked the
// account's scope on the linked peers; without cascade_only every linked
// peer goes (BUGS DE13).
func TestDeleteCascadeOnlyToTheNamedLinkedPeers(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, id := range []string{"MAIN001", "LINKED1", "LATER01", "MAIN002", "LINKED2"} {
		if err := database.UpsertPeer(&db.Peer{ID: id, Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
	}
	for id, main := range map[string]string{"LINKED1": "MAIN001", "LATER01": "MAIN001", "LINKED2": "MAIN002"} {
		if err := database.UpdatePeerFields(id, map[string]string{"linked_peer_id": main}); err != nil {
			t.Fatal(err)
		}
	}
	present := func(id string) bool {
		t.Helper()
		p, err := database.GetPeer(id)
		if err != nil {
			t.Fatal(err)
		}
		return p != nil && !p.SoftDeleted
	}

	status, body := asConsole(t, srv, http.MethodDelete, "/api/peers/MAIN001?cascade=true&cascade_only=LINKED1,OTHER01", "")
	if status != http.StatusOK || body != `{"cascaded":["LINKED1"],"id":"MAIN001","revoked":false,"status":"deleted"}` {
		t.Errorf("delete with cascade_only: %d %s", status, body)
	}
	if present("LINKED1") || !present("LATER01") {
		t.Errorf("after the delete with cascade_only: LINKED1 present %v, LATER01 present %v", present("LINKED1"), present("LATER01"))
	}

	status, body = asConsole(t, srv, http.MethodDelete, "/api/peers/MAIN002?cascade=true", "")
	if status != http.StatusOK || present("LINKED2") {
		t.Errorf("delete with cascade and no list: %d %s, LINKED2 present %v", status, body, present("LINKED2"))
	}
}

// keepsLinked is a database that refuses one change of a linked peer.
type keepsLinked struct {
	db.Database
	refuse string
}

func (k keepsLinked) refused(what, id string) error {
	if what == k.refuse && id == "LINKED1" {
		return errors.New("database is locked")
	}
	return nil
}

func (k keepsLinked) DeletePeer(id string) error {
	if err := k.refused("delete", id); err != nil {
		return err
	}
	return k.Database.DeletePeer(id)
}

func (k keepsLinked) HardDeletePeer(id string) error {
	if err := k.refused("hard delete", id); err != nil {
		return err
	}
	return k.Database.HardDeletePeer(id)
}

func (k keepsLinked) HardDeletePeerReserving(id string) error {
	if err := k.refused("hard delete", id); err != nil {
		return err
	}
	return k.Database.HardDeletePeerReserving(id)
}

func (k keepsLinked) BanPeer(id, reason string) error {
	if err := k.refused("ban", id); err != nil {
		return err
	}
	return k.Database.BanPeer(id, reason)
}

func (k keepsLinked) GetLinkedPeers(id string) ([]*db.Peer, error) {
	if k.refuse == "read" {
		return nil, errors.New("database is locked")
	}
	return k.Database.GetLinkedPeers(id)
}

// A delete with cascade names a linked device it could not delete or ban as
// failed, in the answer and in the audit log, and deletes nothing while the
// linked devices can't be read.
func TestDeleteCascadeNamesWhatFailed(t *testing.T) {
	for _, c := range []struct{ refuse, query string }{
		{"delete", "?cascade=true"},
		{"hard delete", "?cascade=true&hard=true"},
		{"ban", "?cascade=true&revoke=true"},
		{"read", "?cascade=true"},
	} {
		t.Run(c.refuse, func(t *testing.T) {
			srv, database := newInternalServer(t, nil)
			for _, id := range []string{"MAIN001", "LINKED1", "LINKED2"} {
				if err := database.UpsertPeer(&db.Peer{ID: id, Status: "OFFLINE"}); err != nil {
					t.Fatal(err)
				}
				if id != "MAIN001" {
					if err := database.UpdatePeerFields(id, map[string]string{"linked_peer_id": "MAIN001"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			srv.db = keepsLinked{Database: database, refuse: c.refuse}
			status, body := asConsole(t, srv, http.MethodDelete, "/api/peers/MAIN001"+c.query, "")
			if c.refuse == "read" {
				if p, err := database.GetPeer("MAIN001"); status != http.StatusInternalServerError || err != nil || p == nil || p.SoftDeleted {
					t.Errorf("without the linked devices: %d %s, device %+v %v; want 500 and the device kept", status, body, p, err)
				}
				return
			}
			var out struct {
				Cascaded []string `json:"cascaded"`
				Failed   []string `json:"cascade_failed"`
			}
			if err := json.Unmarshal([]byte(body), &out); err != nil || status != http.StatusOK ||
				!slices.Equal(out.Cascaded, []string{"LINKED2"}) || !slices.Equal(out.Failed, []string{"LINKED1"}) {
				t.Errorf("answer: %d %s, want LINKED2 deleted and LINKED1 failed", status, body)
			}
			entry := srv.auditLog.Recent(1)
			if len(entry) != 1 || entry[0].Details["cascaded_ids"] != "[LINKED2]" || entry[0].Details["cascade_failed_ids"] != "[LINKED1]" {
				t.Errorf("audit entry: %+v", entry)
			}
		})
	}
}
