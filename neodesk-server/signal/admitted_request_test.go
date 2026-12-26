package signal

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A computer the ID server queued, then the API admitted by a token before
// anyone decided, has a peer row with its uuid. When it registers its key
// with that uuid, the request the ID server holds for it closes and it
// takes sessions. A request the API made (it names a uuid) or one another
// machine's key registration filled stays for an admin.
func TestAdmittedComputerClosesItsQueuedRequest(t *testing.T) {
	for _, c := range []struct {
		name    string
		request map[string]any
		closes  bool
	}{
		{"without a uuid", map[string]any{}, true},
		{"filled by this machine", map[string]any{"register_uuid": fmt.Sprintf("%x", normalizePeerUUIDBytes([]byte("test-uuid-ADMITTED1")))}, true},
		{"filled by another machine", map[string]any{"register_uuid": fmt.Sprintf("%x", []byte("another-machine"))}, false},
		{"made by the API", map[string]any{"uuid": "test-uuid-ADMITTED1"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
			c.request["device_id"], c.request["ip"] = "ADMITTED1", "198.51.100.7"
			raw, _ := json.Marshal(c.request)
			if err := database.SetConfig("pending_device_ADMITTED1", string(raw)); err != nil {
				t.Fatal(err)
			}
			// The API admitted it by a token: a peer row with its uuid, and
			// its key beside it
			if err := database.UpsertPeer(&db.Peer{ID: "ADMITTED1", UUID: "test-uuid-ADMITTED1", Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
			enrollWithKey(t, database, "ADMITTED1", newRegisterPk("ADMITTED1").Pk)
			if got := registerPkResult(srv.processRegisterPk(newRegisterPk("ADMITTED1"), "198.51.100.7:40000")); got != pb.RegisterPkResponse_OK {
				t.Fatalf("RegisterPk = %v, want OK", got)
			}
			pending, _ := database.GetConfig("pending_device_ADMITTED1")
			if closed := pending == ""; closed != c.closes {
				t.Errorf("request closed: %v, want %v", closed, c.closes)
			}
			if accepts := srv.targetAcceptsInboundSession("ADMITTED1"); accepts != c.closes {
				t.Errorf("takes sessions: %v, want %v", accepts, c.closes)
			}
		})
	}
}
