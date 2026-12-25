package signal

import (
	"errors"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// unreadRemoval can't say whether a device was removed.
type unreadRemoval struct{ db.Database }

func (unreadRemoval) IsPeerSoftDeleted(string) (bool, error) {
	return false, errors.New("database is locked")
}

// TestRegistrationWaitsWhileARemovalCannotBeRead: a device registers, by
// key or heartbeat, only when the server knows that it was not removed, and
// again as soon as the database answers.
func TestRegistrationWaitsWhileARemovalCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.db = unreadRemoval{database}
	if got := registerPkResult(srv.processRegisterPk(newRegisterPk("UNREAD01"), "203.0.113.11:50123")); got != pb.RegisterPkResponse_SERVER_ERROR {
		t.Errorf("key registration: %v, want SERVER_ERROR", got)
	}
	if !srv.rejectIfPeerSoftDeleted("UNREAD01", "203.0.113.11") {
		t.Error("the heartbeat goes on")
	}
	if p, err := database.GetPeer("UNREAD01"); err != nil || p != nil {
		t.Errorf("the device was stored: %+v (%v)", p, err)
	}
	srv.db = database
	if got := registerPkResult(srv.processRegisterPk(newRegisterPk("UNREAD01"), "203.0.113.11:50123")); got != pb.RegisterPkResponse_OK {
		t.Errorf("key registration once the database answers: %v, want OK", got)
	}
}
