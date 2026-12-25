package signal

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// TestSessionsRecordTheOperatorsAddress: a session the console's web
// client opens records the browser's address its proof named, or none
// when the proof named none, never the console's own address, and the
// console account of the proof; a session of any other client records the
// address it came from. Each attempt gets a random reference of its own,
// which its messages carry.
func TestSessionsRecordTheOperatorsAddress(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	if err := database.CreateUser(&db.User{Username: "olga", PasswordHash: "x", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	olga, err := database.GetUser("olga")
	if err != nil || olga == nil {
		t.Fatal(err)
	}
	console := udpAddr("127.0.0.1", 51857)
	bare := udpAddr("127.0.0.1", 51858)
	srv.panelConns.Store(normalizeAddrKey(console.String()), &panelConn{userID: olga.ID, clientIP: "198.51.100.7"})
	srv.panelConns.Store(normalizeAddrKey(bare.String()), &panelConn{userID: 4242})

	attempts := map[string]sessionAttempt{
		"TGTADDR01": srv.recordConnectionSession(console, panelWebRemoteInitiatorID, "TGTADDR01", "", "punch_hole", "", 0),
		"TGTADDR02": srv.recordConnectionSession(bare, panelWebRemoteInitiatorID, "TGTADDR02", "", "punch_hole", "", 0),
		"TGTADDR03": srv.recordConnectionSession(udpAddr("203.0.113.9", 40000), "INIADDR01", "TGTADDR03", "", "punch_hole", "", 1),
	}
	for device, want := range map[string][2]string{"TGTADDR01": {"198.51.100.7", "olga"}, "TGTADDR02": {"", ""}, "TGTADDR03": {"203.0.113.9", ""}} {
		list, err := database.ListPeerConnectionSessions(device, 5)
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: %v %v", device, list, err)
		}
		if got := list[0].PeerIP; got != want[0] || net.ParseIP(got).IsLoopback() {
			t.Errorf("%s: operator address %q, want %q", device, got, want[0])
		}
		if got := list[0].Username; got != want[1] {
			t.Errorf("%s: account %q, want %q", device, got, want[1])
		}
		a := attempts[device]
		if a.id != list[0].ID || !strings.HasPrefix(a.ref, "nds:") || len(a.ref) != 36 || a.context().GetConnAuditRef() != a.ref {
			t.Errorf("%s: attempt %+v of session %d", device, a, list[0].ID)
		}
	}
	if attempts["TGTADDR01"].ref == attempts["TGTADDR02"].ref {
		t.Error("two attempts share a reference")
	}

	// The audit entry of an allowed session names the same address
	srv.SetAuditLogger(audit.NewLogger(""))
	srv.logAuthorizedInitiator(console, panelWebRemoteInitiatorID, "TGTADDR01", "", "punch_hole")
	if got := srv.auditLog.RecentByAction(audit.ActionConnectionAllowed, 5); len(got) != 1 || got[0].Actor != "198.51.100.7" {
		t.Errorf("audit entry %+v, want the address 198.51.100.7", got)
	}
}

// TestAForcedRelayIsRecordedOnItsAttempt: a punch request the server
// answers with its own relay records that relay on the attempt before the
// device hears of it, so the session is a relayed one and ends with its
// relay; the device's RequestRelay carries the attempt's reference.
func TestAForcedRelayIsRecordedOnItsAttempt(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	target, targetAddr := attachTestUDPPair(t, srv)
	srv.peers.Put(&peer.Entry{
		ID: "FRCTGT01", IP: targetAddr.String(), UDPAddr: targetAddr,
		ConnType: peer.ConnUDP, LastReg: time.Now(), StatusTier: peer.StatusOnline,
	})
	initiator, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { initiator.Close() })
	initiatorAddr := initiator.LocalAddr().(*net.UDPAddr)
	putOnlinePeer(srv, "FRCINI01", "127.0.0.1", initiatorAddr.Port, peer.ConnUDP)

	srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: "FRCTGT01", ForceRelay: true}, initiatorAddr)
	rr := readUDPRendezvous(t, initiator).GetRelayResponse()
	if rr == nil || rr.Uuid == "" {
		t.Fatalf("forced relay answered %+v", rr)
	}
	req := readUDPRendezvous(t, target).GetRequestRelay()
	if req == nil || req.Uuid != rr.Uuid {
		t.Fatalf("the device heard %+v", req)
	}
	list, err := database.ListPeerConnectionSessions("FRCTGT01", 5)
	if err != nil || len(list) != 1 {
		t.Fatalf("sessions %v %v", list, err)
	}
	if s := list[0]; s.RelayUUID != rr.Uuid || s.Transport != "request_relay" {
		t.Fatalf("the attempt records relay %q and transport %q, want %q and request_relay", s.RelayUUID, s.Transport, rr.Uuid)
	}
	if ref := req.GetControlledContext().GetConnAuditRef(); !strings.HasPrefix(ref, "nds:") || len(ref) != 36 {
		t.Errorf("the RequestRelay carries reference %q", ref)
	}
	if err := database.EndPeerConnectionSessionByRelay(rr.Uuid); err != nil {
		t.Fatal(err)
	}
	if list, _ = database.ListPeerConnectionSessions("FRCTGT01", 5); len(list) != 1 || list[0].EndedAt == nil {
		t.Fatalf("the relay's end didn't end the session: %+v", list)
	}
}
