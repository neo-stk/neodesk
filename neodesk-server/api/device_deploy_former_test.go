package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// reserveFormerDeploy makes id an ID another device had.
func reserveFormerDeploy(t *testing.T, srv *Server, id string) {
	t.Helper()
	if err := srv.db.UpsertPeer(&db.Peer{ID: id, UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.HardDeletePeerReserving(id); err != nil {
		t.Fatal(err)
	}
}

// listFails is a database whose ListConfigByPrefix fails, to stand for a
// waiting list the database could not read.
type listFails struct{ db.Database }

func (l listFails) ListConfigByPrefix(string) ([]db.ServerConfig, error) {
	return nil, errors.New("database is locked")
}

// A deploy of an ID another device had waits for approval, and when it cannot
// be queued it tells a full queue and a failed read apart instead of claiming
// another machine already waits — that conflict is caught earlier as ID_TAKEN,
// so it never reaches here.
func TestDeployFormerIDTellsErrorsApart(t *testing.T) {
	const id = "800800800"

	t.Run("waits without spending the token", func(t *testing.T) {
		srv, _ := deployFixture(t, config.EnrollmentModeManaged)
		token := addDeployToken(t, srv, nil)
		reserveFormerDeploy(t, srv, id)

		code, result := deploy(t, srv, token, id, newDeployMachine(3))
		if code != http.StatusAccepted || result != deployWaitsForApproval {
			t.Fatalf("deploy of a former ID = %d %q, want 202 waiting", code, result)
		}
		if raw, _ := srv.db.GetConfig(pendingDevicePrefix + id); raw == "" {
			t.Error("the waiting request was not kept in the list")
		}
		if f, _ := srv.db.GetFormerPeerID(id); f == nil {
			t.Error("the reservation was cleared by a waiting deploy")
		}
		tok, _ := srv.db.GetDeviceTokenByHash(hashToken(token))
		if tok.UseCount != 0 || tok.PeerID != "" {
			t.Errorf("the token was spent on a waiting deploy: uses %d, peer %q", tok.UseCount, tok.PeerID)
		}
	})

	t.Run("a full queue is 503, not a conflict", func(t *testing.T) {
		srv, _ := deployFixture(t, config.EnrollmentModeManaged)
		token := addDeployToken(t, srv, nil)
		reserveFormerDeploy(t, srv, id)
		srv.maxWaitingDevices = 0

		if code, _ := deploy(t, srv, token, id, newDeployMachine(3)); code != http.StatusServiceUnavailable {
			t.Fatalf("deploy of a former ID with a full queue = %d, want 503", code)
		}
	})

	t.Run("a failed read is 500, not a conflict", func(t *testing.T) {
		srv, _ := deployFixture(t, config.EnrollmentModeManaged)
		token := addDeployToken(t, srv, nil)
		reserveFormerDeploy(t, srv, id)
		srv.db = listFails{Database: srv.db}

		if code, _ := deploy(t, srv, token, id, newDeployMachine(3)); code != http.StatusInternalServerError {
			t.Fatalf("deploy of a former ID with an unreadable list = %d, want 500", code)
		}
	})
}
