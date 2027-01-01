package signal

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/serverkey"
)

// keyCheckServer is a signal server with a key pair and the server key
// check, on (a new install) or off (an upgraded one), with an online
// initiator INITKEY1 and target TGTKEY1.
func keyCheckServer(t *testing.T, enforced bool) (*Server, string) {
	t.Helper()
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	kp, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	srv.kp = kp
	srv.cfg.SetServerKeyCheck(enforced)
	srv.SetServerKeyCheck(serverkey.New(kp.PublicKeyBase64(), srv.cfg.ServerKeyCheck))
	putOnlinePeer(srv, "INITKEY1", "203.0.113.70", 51000, peer.ConnTCP)
	putOnlinePeer(srv, "TGTKEY1", "198.51.100.70", 52000, peer.ConnUDP)
	return srv, kp.PublicKeyBase64()
}

func punchFailure(resp *pb.RendezvousMessage) (pb.PunchHoleResponse_Failure, bool) {
	phr := resp.GetPunchHoleResponse()
	if phr == nil || len(phr.GetSocketAddr()) > 0 {
		return 0, false
	}
	return phr.GetFailure(), true
}

func keyedPunch(key string) *pb.PunchHoleRequest {
	return &pb.PunchHoleRequest{Id: "TGTKEY1", LicenceKey: key, ForceRelay: true}
}

// typoIn is the key with its first character changed: another key every
// time, where a changed last character is the same key once in 16.
func typoIn(key string) string {
	if key[0] == 'A' {
		return "B" + key[1:]
	}
	return "A" + key[1:]
}

// The RustDesk client shows "Key mismatch" for LICENSE_MISMATCH: a new
// install refuses a punch-hole request with another key or none, over
// TCP and UDP, as hbbs does.
func TestPunchHoleWithoutTheServerKeyIsRefused(t *testing.T) {
	srv, key := keyCheckServer(t, true)
	from := udpAddr("203.0.113.70", 51000)
	for name, licence := range map[string]string{
		"another server's key": "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw=",
		"no key":               "",
		"the key with a typo":  typoIn(key),
	} {
		resp := srv.handlePunchHoleRequestTCPWithHint(keyedPunch(licence), from, peer.ConnTCP)
		if failure, ok := punchFailure(resp); !ok || failure != pb.PunchHoleResponse_LICENSE_MISMATCH {
			t.Errorf("%s over TCP: %+v, want LICENSE_MISMATCH", name, resp)
		}
	}

	recv, udpFrom := attachTestUDPPair(t, srv)
	srv.handlePunchHoleRequest(keyedPunch(""), udpFrom)
	if failure, ok := punchFailure(readUDPRendezvous(t, recv)); !ok || failure != pb.PunchHoleResponse_LICENSE_MISMATCH {
		t.Error("no key over UDP is not answered LICENSE_MISMATCH")
	}
	if n, _ := srv.keyCheck.Recent(); n != 0 {
		t.Errorf("refused requests counted as accepted: %d", n)
	}
}

// The server's key passes the check and the session goes on.
func TestPunchHoleWithTheServerKeyGoesThrough(t *testing.T) {
	srv, key := keyCheckServer(t, true)
	for _, licence := range []string{key, " " + key + "\n"} {
		resp := srv.handlePunchHoleRequestTCPWithHint(keyedPunch(licence), udpAddr("203.0.113.70", 51000), peer.ConnTCP)
		if failure, ok := punchFailure(resp); ok && failure == pb.PunchHoleResponse_LICENSE_MISMATCH {
			t.Fatalf("the server's key %q is refused", licence)
		}
	}
}

// An install that had devices before this version keeps accepting them
// without the key, or with the RustDesk key a stock client sends when its
// Key field is empty, and counts them for the console's hint. Turning the
// check on refuses them from the next request.
func TestAnUpgradedInstallKeepsItsKeylessDevices(t *testing.T) {
	srv, _ := keyCheckServer(t, false)
	from := udpAddr("203.0.113.70", 51000)
	for _, licence := range []string{"", "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw="} {
		resp := srv.handlePunchHoleRequestTCPWithHint(keyedPunch(licence), from, peer.ConnTCP)
		if failure, ok := punchFailure(resp); ok && failure == pb.PunchHoleResponse_LICENSE_MISMATCH {
			t.Fatalf("key %q refused on an upgraded install", licence)
		}
	}
	if n, since := srv.keyCheck.Recent(); n != 1 || time.Since(since) > time.Minute {
		t.Errorf("devices without the key = %d since %v, want INITKEY1 once", n, since)
	}

	srv.cfg.SetServerKeyCheck(true)
	if failure, ok := punchFailure(srv.handlePunchHoleRequestTCPWithHint(keyedPunch(""), from, peer.ConnTCP)); !ok || failure != pb.PunchHoleResponse_LICENSE_MISMATCH {
		t.Error("turned on, a request without the key still goes through")
	}
}

// The console's web client on its proven connection is signed in at the
// console; it is not refused for its key.
func TestTheConsoleWebClientIsNotCheckedForTheKey(t *testing.T) {
	srv, _ := keyCheckServer(t, true)
	resp := srv.punchHoleRequestTCP(keyedPunch(""), udpAddr("127.0.0.1", 51000), peer.ConnTCP, &tcpPunchConn{panel: true})
	if failure, ok := punchFailure(resp); ok && (failure == pb.PunchHoleResponse_LICENSE_MISMATCH || failure == pb.PunchHoleResponse_ID_NOT_EXIST) {
		t.Fatalf("the panel's punch-hole request is refused: %v", failure)
	}
	// Without the proof the same request is refused
	if failure, ok := punchFailure(srv.handlePunchHoleRequestTCPWithHint(keyedPunch(""), udpAddr("127.0.0.1", 51000), peer.ConnTCP)); !ok || failure != pb.PunchHoleResponse_LICENSE_MISMATCH {
		t.Error("a loopback request without the panel proof is not checked")
	}
}
