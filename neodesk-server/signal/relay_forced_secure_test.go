package signal

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	cryptopkg "github.com/neo-stk/neodesk/neodesk-server/crypto"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
)

// A punch hole request over UDP that the server turns into a relay
// session asks the device for the secure handshake whenever the
// controller got the device's signed key: the controller waits for the
// device's signed identity, and a device told secure=false would run the
// session unencrypted (#807). A device without a key stays as before.
func TestAForcedRelayKeepsTheSecureHandshake(t *testing.T) {
	for name, tc := range map[string]struct {
		pk     []byte
		secure bool
	}{
		"device with key":    {pk: make([]byte, 32), secure: true},
		"device without key": {pk: nil, secure: false},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.localIP.Store("198.51.100.20")
			kp, err := cryptopkg.GenerateKeyPair()
			if err != nil {
				t.Fatal(err)
			}
			srv.kp = kp
			recv, targetAddr := attachTestUDPPair(t, srv)
			putOnlinePeer(srv, "SECTGT001", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
			if tc.pk != nil {
				srv.peers.SetPKIfEmpty("SECTGT001", tc.pk)
			}
			putOnlinePeer(srv, "SECINIT01", "203.0.113.70", 51000, peer.ConnUDP)

			srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: "SECTGT001", ForceRelay: true, NatType: pb.NatType_ASYMMETRIC}, udpAddr("203.0.113.70", 51000))
			got := readUDPRendezvous(t, recv).GetRequestRelay()
			if got == nil {
				t.Fatal("the device got no relay request")
			}
			if got.GetSecure() != tc.secure {
				t.Fatalf("secure = %v, want %v", got.GetSecure(), tc.secure)
			}
		})
	}
}
