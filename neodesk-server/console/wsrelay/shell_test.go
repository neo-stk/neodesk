package wsrelay

import (
	"net/http"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ws/wstest"
)

func operatorHeader() http.Header {
	return http.Header{"X-Oracle-Session": {`{"userId":3,"user":{"id":3,"username":"olga","role":"operator"}}`}}
}

func shellopHeader() http.Header {
	return http.Header{"X-Oracle-Session": {`{"userId":4,"user":{"id":4,"username":"sam","role":"shellop"}}`}}
}

// requestBytes is a punch_hole_request (relay false) or request_relay for
// id with the connection type.
func requestBytes(t *testing.T, relay bool, id string, kind pb.ConnType) []byte {
	t.Helper()
	msg := &pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleRequest{
		PunchHoleRequest: &pb.PunchHoleRequest{Id: id, ConnType: kind},
	}}
	if relay {
		msg = &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Id: id, ConnType: kind},
		}}
	}
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestTerminalSessionsNeedTheShellPermission (A281): a terminal session
// through the bridge needs device.shell, every other kind device.connect.
// On /ws/rendezvous an account with only one of them is read and ends on a
// request of the other kind before the signal server gets it; /ws/relay
// is not read for it. A guest never opens a terminal.
func TestTerminalSessionsNeedTheShellPermission(t *testing.T) {
	guest := "/ws/rendezvous?guest=tok&peer_id=TARGET01&guest_session=s1"
	for _, c := range []struct {
		name   string
		path   string
		header http.Header
		relay  bool
		kind   pb.ConnType
		passes bool
	}{
		{"connect only, screen", "/ws/rendezvous", operatorHeader(), false, pb.ConnType_DEFAULT_CONN, true},
		{"connect only, files", "/ws/rendezvous", operatorHeader(), false, pb.ConnType_FILE_TRANSFER, true},
		{"connect only, terminal", "/ws/rendezvous", operatorHeader(), false, pb.ConnType_TERMINAL, false},
		{"connect only, terminal relay request", "/ws/rendezvous", operatorHeader(), true, pb.ConnType_TERMINAL, false},
		{"shell only, terminal", "/ws/rendezvous", shellopHeader(), false, pb.ConnType_TERMINAL, true},
		{"shell only, screen", "/ws/rendezvous", shellopHeader(), false, pb.ConnType_DEFAULT_CONN, false},
		{"shell only, files", "/ws/rendezvous", shellopHeader(), false, pb.ConnType_FILE_TRANSFER, false},
		{"both, terminal", "/ws/rendezvous", adminHeader(), false, pb.ConnType_TERMINAL, true},
		// The relay pairs what signal announced: its socket isn't read
		{"connect only, relay request on the relay", "/ws/relay?transport=message", operatorHeader(), true, pb.ConnType_TERMINAL, true},
		{"guest, screen", guest, nil, false, pb.ConnType_DEFAULT_CONN, true},
		{"guest, terminal", guest, nil, false, pb.ConnType_TERMINAL, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := wstest.Goroutines(t)
			defer check()
			h := newHarness(t, scopedOptions())
			defer h.close()
			client := h.dial(c.path, c.header)
			waitFor(t, "the server's connection", func() bool { h.sig.mu.Lock(); defer h.sig.mu.Unlock(); return len(h.sig.conns) == 1 })
			payload := requestBytes(t, c.relay, "TARGET01", c.kind)
			if c.path == "/ws/rendezvous" || c.path == guest {
				payload = framedBytes(payload)
			}
			_ = client.Binary(payload)
			if c.passes {
				waitFor(t, "the message at the server", func() bool { return len(h.sig.received(1)) > 0 })
				if closed, _, _ := client.Closed(); closed {
					t.Error("the bridge ended")
				}
				client.Close(1000)
				return
			}
			if !client.Wait(5*time.Second, func(_ []wstest.Frame, closed bool) bool { return closed }) {
				t.Fatal("the bridge stays open")
			}
			time.Sleep(100 * time.Millisecond)
			if got := h.sig.received(1); len(got) != 0 {
				t.Errorf("the server got %x", got)
			}
			client.Drop()
		})
	}
}
