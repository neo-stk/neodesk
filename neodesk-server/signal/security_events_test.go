package signal

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
)

// collectEvents collects the events of a type on a server's bus.
func collectEvents(t *testing.T, srv *Server, eventType events.EventType) func() []map[string]string {
	t.Helper()
	sub := srv.EventBus().SubscribeBuffered("", 64)
	t.Cleanup(func() { srv.EventBus().Unsubscribe(sub) })
	return func() []map[string]string {
		var out []map[string]string
		deadline := time.After(300 * time.Millisecond)
		for {
			select {
			case ev := <-sub.Ch:
				if ev.Type == eventType {
					out = append(out, ev.Data)
				}
			case <-deadline:
				return out
			}
		}
	}
}

// TestRefusedRegistrationsReachTheBus: a registration from a blocked
// address, of a banned device (over UDP and over the WebSocket) and with
// another uuid than the device registered with goes to the bus as a security event with the address,
// the device and the reason.
func TestRefusedRegistrationsReachTheBus(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	bl := security.NewBlocklist()
	if err := bl.BlockIP("192.0.2.66", "test"); err != nil {
		t.Fatal(err)
	}
	srv.SetBlocklist(bl)
	got := collectEvents(t, srv, events.EventSecurity)

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "SECBLK01"}, udpAddr("192.0.2.66", 40000))

	dev := udpAddr("198.51.100.41", 40001)
	srv.processRegisterPk(newRegisterPk("SECUUID1"), dev.String())
	other := newRegisterPk("SECUUID1")
	other.Uuid = []byte("other-device-uuid")
	if r := registerPkResult(srv.processRegisterPk(other, "203.0.113.70:40002")); r != pb.RegisterPkResponse_UUID_MISMATCH {
		t.Fatalf("RegisterPk with another uuid = %v", r)
	}

	if err := database.BanPeer("SECUUID1", "test ban"); err != nil {
		t.Fatal(err)
	}
	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "SECUUID1"}, udpAddr("198.51.100.42", 40003))
	// the same banned device over the WebSocket
	if _, ok := srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: "SECUUID1"}, "198.51.100.43:40004"); ok {
		t.Error("a banned device registered over the WebSocket")
	}

	want := []map[string]string{
		{"kind": "address_blocked", "ip": "192.0.2.66", "device_id": "SECBLK01", "reason": "ip_blocked"},
		{"kind": "key_mismatch", "ip": "203.0.113.70", "device_id": "SECUUID1", "reason": "uuid_mismatch"},
		{"kind": "banned_device", "ip": "198.51.100.42", "device_id": "SECUUID1", "reason": "banned"},
		{"kind": "banned_device", "ip": "198.51.100.43", "device_id": "SECUUID1", "reason": "banned"},
	}
	list := got()
	if len(list) != len(want) {
		t.Fatalf("security events %v, want %v", list, want)
	}
	for i, w := range want {
		for k, v := range w {
			if list[i][k] != v {
				t.Errorf("event %d: %s is %q, want %q (%v)", i, k, list[i][k], v, list[i])
			}
		}
		if len(list[i]) != len(w) {
			t.Errorf("event %d: %v", i, list[i])
		}
	}
}

// TestRefusedRegistrationsAreInTheAuditLogOnEveryTransport: a device the
// enrollment policy refuses and a banned one leave the same entries over
// UDP and over the WebSocket.
func TestRefusedRegistrationsAreInTheAuditLogOnEveryTransport(t *testing.T) {
	const ip = "198.51.100.47"
	for name, register := range map[string]func(srv *Server, id string){
		"UDP": func(srv *Server, id string) { srv.handleRegisterPeer(&pb.RegisterPeer{Id: id}, udpAddr(ip, 40000)) },
		"WebSocket": func(srv *Server, id string) {
			if _, ok := srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: id}, ip+":40000"); ok {
				t.Errorf("%s registered", id)
			}
		},
	} {
		srv, database := newTestSignalServer(t, config.EnrollmentModeLocked)
		srv.SetAuditLogger(audit.NewLogger(""))
		if err := database.UpsertPeer(&db.Peer{ID: "AUDBANNED"}); err != nil {
			t.Fatal(err)
		}
		if err := database.BanPeer("AUDBANNED", "test ban"); err != nil {
			t.Fatal(err)
		}
		register(srv, "AUDUNKNOWN")
		register(srv, "AUDBANNED")
		got := map[string]string{}
		for _, e := range srv.auditLog.RecentByAction(audit.ActionPeerRegistrationRejected, 10) {
			got[e.Target] = e.Details["reason"] + " " + e.Actor
		}
		if len(got) != 2 || got["AUDUNKNOWN"] != "enrollment_policy "+ip || got["AUDBANNED"] != "banned "+ip {
			t.Errorf("over %s: %v", name, got)
		}
	}
}
