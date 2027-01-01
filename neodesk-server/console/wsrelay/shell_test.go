package wsrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

func relayOrPunchRefusal(t *testing.T, frames []wstest.Frame) string {
	t.Helper()
	for _, f := range frames {
		payloads, err := (&frameDecoder{}).feed(f.Data)
		if err != nil || len(payloads) != 1 {
			t.Fatalf("the answer %x is no frame: %v", f.Data, err)
		}
		var msg pb.RendezvousMessage
		if err := proto.Unmarshal(payloads[0], &msg); err != nil {
			t.Fatal(err)
		}
		if why := msg.GetPunchHoleResponse().GetOtherFailure() + msg.GetRelayResponse().GetRefuseReason(); why != "" {
			return why
		}
	}
	return ""
}

// shellFiles decides as onboard.ShellRules would: TARGET01 has no desktop,
// OTHER01 has one, and the server can't tell for any other device.
func shellFiles(_ context.Context, userID int64, deviceID string) (string, error) {
	switch {
	case userID != 4:
		return "no_permission", nil
	case deviceID == "TARGET01":
		return "", nil
	case deviceID == "OTHER01":
		return "not_headless", nil
	case deviceID == "FEATUREOFF":
		return "feature_off", nil
	}
	return "", errors.New("lookup failed")
}

// TestFilesOfAShellAccount: an account with device.shell alone opens files
// only on a device where they are the shell account's, asked for each
// request. It is refused, before the signal server hears of it, where the
// device has a desktop or the server can't tell, and the page gets an
// answer it has words for.
func TestFilesOfAShellAccount(t *testing.T) {
	var words map[string]string
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "web-ui", "src", "lib", "remote", "server-refusals.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &words); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, device string
		kind         pb.ConnType
		unset        bool
		refused      string
	}{
		{name: "no desktop", device: "TARGET01", kind: pb.ConnType_FILE_TRANSFER},
		{name: "a desktop", device: "OTHER01", kind: pb.ConnType_FILE_TRANSFER, refused: refuseFiles},
		{name: "unknown", device: "UNKNOWN1", kind: pb.ConnType_FILE_TRANSFER, refused: refuseFiles},
		{name: "nobody to ask", device: "TARGET01", kind: pb.ConnType_FILE_TRANSFER, unset: true, refused: refuseFiles},
		{name: "file transfer off", device: "FEATUREOFF", kind: pb.ConnType_FILE_TRANSFER, refused: refuseFilesOff},
		{name: "no desktop, screen", device: "TARGET01", kind: pb.ConnType_DEFAULT_CONN, refused: refuseNotAuthorized},
		{name: "no desktop, port forward", device: "TARGET01", kind: pb.ConnType_PORT_FORWARD, refused: refuseNotAuthorized},
		{name: "no desktop, camera", device: "TARGET01", kind: pb.ConnType_VIEW_CAMERA, refused: refuseNotAuthorized},
	} {
		for _, relay := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, relay %v", c.name, relay), func(t *testing.T) {
				check := wstest.Goroutines(t)
				defer check()
				opts := scopedOptions()
				if !c.unset {
					opts.ShellFiles = shellFiles
				}
				h := newHarness(t, opts)
				defer h.close()
				client := h.dial("/ws/rendezvous", shellopHeader())
				waitFor(t, "the server's connection", func() bool { h.sig.mu.Lock(); defer h.sig.mu.Unlock(); return len(h.sig.conns) == 1 })
				_ = client.Binary(framedBytes(requestBytes(t, relay, c.device, c.kind)))
				if c.refused == "" {
					waitFor(t, "the message at the server", func() bool { return len(h.sig.received(1)) > 0 })
					client.Close(1000)
					return
				}
				var got []wstest.Frame
				if !client.Wait(5*time.Second, func(frames []wstest.Frame, closed bool) bool { got = frames; return closed }) {
					t.Fatal("the bridge stays open")
				}
				if why := relayOrPunchRefusal(t, got); why != c.refused {
					t.Errorf("the page hears %q, want %q", why, c.refused)
				}
				if words[c.refused] == "" {
					t.Errorf("the page has no words for %q", c.refused)
				}
				if sent := h.sig.received(1); len(sent) != 0 {
					t.Errorf("the server got %x", sent)
				}
				client.Drop()
			})
		}
	}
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
