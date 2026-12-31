package signal

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"
	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// kxTestClient is an app on the signal server's secure channel that runs
// the key exchange version it is given: 0 as apps from before versions
// (no version, one key both ways), 1 as apps with one key per direction, 2
// with the hybrid key.
type kxTestClient struct {
	conn       net.Conn // nil on a WebSocket
	frames     kxFrames
	send, recv [32]byte
	sent, got  uint64
	plain      bool // no key exchange ran
}

// kxFrames is the app's connection, TCP or WebSocket (ws_kx_test.go).
type kxFrames interface {
	writeFrame([]byte) error
	readFrame(timeout time.Duration) ([]byte, error)
}

type tcpFrames struct{ net.Conn }

func (c tcpFrames) writeFrame(b []byte) error { return codec.WriteRawBytes(c.Conn, b) }
func (c tcpFrames) readFrame(timeout time.Duration) ([]byte, error) {
	return codec.ReadRawBytes(c.Conn, timeout)
}

func dialKx(t *testing.T, addr string, serverPub ed25519.PublicKey, version uint32) *kxTestClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := runKx(t, tcpFrames{conn}, serverPub, version)
	c.conn = conn
	return c
}

// runKx answers the server's KeyExchange, the first message on conn.
func runKx(t *testing.T, conn kxFrames, serverPub ed25519.PublicKey, version uint32) *kxTestClient {
	t.Helper()
	first := &pb.RendezvousMessage{}
	frame, err := conn.readFrame(5 * time.Second)
	if err == nil {
		err = proto.Unmarshal(frame, first)
	}
	if err != nil || first.GetKeyExchange() == nil {
		t.Fatalf("server KeyExchange: %v %v", first, err)
	}
	ex := first.GetKeyExchange()
	signed := ex.GetKeys()[0]
	if !ed25519.Verify(serverPub, signed[64:], signed[:64]) {
		t.Fatal("server key signature does not verify")
	}
	var theirs [32]byte
	copy(theirs[:], signed[64:])
	if version == crypto.KxVersion2 {
		return runKx2(t, conn, serverPub, ex.GetSignedParams())
	}
	ourPub, ourPriv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var sym [32]byte
	if _, err := rand.Read(sym[:]); err != nil {
		t.Fatal(err)
	}
	var zero [24]byte
	sealed := box.Seal(nil, sym[:], &zero, &theirs, ourPriv)
	answer, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_KeyExchange{
		KeyExchange: &pb.KeyExchange{Keys: [][]byte{ourPub[:], sealed}, Version: version},
	}})
	if err == nil {
		err = conn.writeFrame(answer)
	}
	if err != nil {
		t.Fatal(err)
	}
	c := &kxTestClient{frames: conn}
	c.send, c.recv, err = crypto.SplitSessionKeys(sym, true, crypto.KxTranscript{
		InitiatorPK: ourPub[:], ResponderPK: signed[64:], Advertised: ex.GetVersion(), Picked: version,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func runKx2(t *testing.T, conn kxFrames, serverPub ed25519.PublicKey, signed []byte) *kxTestClient {
	t.Helper()
	if len(signed) < 64 || !ed25519.Verify(serverPub, signed[64:], signed[:64]) {
		t.Fatal("signed_params do not verify")
	}
	var params pb.KxParams
	if err := proto.Unmarshal(signed[64+len(crypto.KxParamsDomain):], &params); err != nil {
		t.Fatal(err)
	}
	ciphertext, secret, err := hybrid.Encapsulate(params.GetNdKemPk())
	if err != nil {
		t.Fatal(err)
	}
	c := &kxTestClient{frames: conn}
	if c.send, c.recv, err = crypto.Kx2SessionKeys(secret, true, signed[64:], ciphertext); err != nil {
		t.Fatal(err)
	}
	answer, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_KeyExchange{KeyExchange: &pb.KeyExchange{NdKemCt: ciphertext}}})
	if err == nil {
		err = conn.writeFrame(answer)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func kxNonce(n uint64) *[24]byte {
	var b [24]byte
	for i := 0; i < 8; i++ {
		b[i] = byte(n >> (8 * i))
	}
	return &b
}

func (c *kxTestClient) write(t *testing.T, msg *pb.RendezvousMessage) {
	t.Helper()
	plain, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if c.plain {
		if err := c.frames.writeFrame(plain); err != nil {
			t.Fatal(err)
		}
		return
	}
	c.sent++
	if err := c.frames.writeFrame(secretbox.Seal(nil, plain, kxNonce(c.sent), &c.send)); err != nil {
		t.Fatal(err)
	}
}

// read returns the server's next message, or nil when the server closed
// the channel or said nothing within two seconds.
func (c *kxTestClient) read(t *testing.T) *pb.RendezvousMessage {
	t.Helper()
	sealed, err := c.frames.readFrame(2 * time.Second)
	if err != nil {
		return nil
	}
	c.got++
	plain, ok := secretbox.Open(nil, sealed, kxNonce(c.got), &c.recv)
	if c.plain {
		plain, ok = sealed, true
	}
	if !ok {
		t.Fatal("the server's answer does not open under the client's key")
	}
	msg := &pb.RendezvousMessage{}
	if err := proto.Unmarshal(plain, msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func punchRequest(id string, udpPort int) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleRequest{
		PunchHoleRequest: &pb.PunchHoleRequest{Id: id, UdpPort: int32(udpPort)},
	}}
}

func relayRequest(id, uuid string) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Id: id, Uuid: uuid},
	}}
}

// At minimum 1 an app that runs version 0 on the secure channel gets the
// refusal for its punch-hole and its relay request, as text the apps
// show; one that runs version 1 is not refused; at minimum 0 nothing
// changes for either.
func TestTheMinimumKeyExchangeVersionRefusesOlderApps(t *testing.T) {
	for _, tc := range []struct {
		min, client uint32
		refused     bool
	}{
		{min: 1, client: 0, refused: true},
		{min: 1, client: 1, refused: false},
		{min: 0, client: 0, refused: false},
		{min: 0, client: 1, refused: false},
		// No RustDesk app gets to version 2 by an update
		{min: 2, client: 1, refused: true},
	} {
		text := refuseAppTooOld
		if tc.min == 2 {
			text = refuseNeedsNeoDesk
		}
		if !strings.Contains(text, "not allowed") {
			t.Errorf("%q: the apps would try again and again", text)
		}
		t.Run("min "+strconv.Itoa(int(tc.min))+" app "+strconv.Itoa(int(tc.client)), func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.cfg.SetMinKxVersion(tc.min)
			addr := serveTCPOnLoopback(t, srv)

			c := dialKx(t, addr, srv.kp.PublicKey, tc.client)
			c.write(t, punchRequest("KXNOBODY1", 0))
			ph := c.read(t).GetPunchHoleResponse()
			if ph == nil {
				t.Fatal("no PunchHoleResponse")
			}
			if got := ph.GetOtherFailure() == text; got != tc.refused {
				t.Fatalf("punch hole answer %v, refused %v, want %v", ph, got, tc.refused)
			}

			c = dialKx(t, addr, srv.kp.PublicKey, tc.client)
			c.write(t, relayRequest("KXNOBODY1", "kx-relay-uuid"))
			rr := c.read(t).GetRelayResponse()
			if rr == nil {
				t.Fatal("no RelayResponse")
			}
			if got := rr.GetRefuseReason() == text; got != tc.refused {
				t.Fatalf("relay answer %v, refused %v, want %v", rr, got, tc.refused)
			}
			if tc.refused && rr.GetUuid() != "kx-relay-uuid" {
				t.Fatalf("the refusal names uuid %q", rr.GetUuid())
			}
		})
	}
}

// A refused channel closes after the refusal: the old app learns nothing
// more from the server on it, and a message it has no refusal for (here
// a RegisterPk) only closes it.
func TestARefusedChannelCloses(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.SetMinKxVersion(1)
	addr := serveTCPOnLoopback(t, srv)
	c := dialKx(t, addr, srv.kp.PublicKey, 0)
	c.write(t, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{Id: "KXREG0001"}}})
	if _, err := codec.ReadRawBytes(c.conn, 2*time.Second); !errors.Is(err, io.EOF) {
		t.Fatalf("a refused channel did not close: %v", err)
	}
}

// The version each identified controller ran is noted for the list in
// Settings, Joining: the one it was authorized as, and the one the
// address names when it is refused.
func TestTheSecureChannelNotesTheControllersVersion(t *testing.T) {
	for _, tc := range []struct {
		min, client uint32
	}{{min: 0, client: 1}, {min: 0, client: 0}, {min: 1, client: 0}} {
		t.Run("min "+strconv.Itoa(int(tc.min))+" app "+strconv.Itoa(int(tc.client)), func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			book := kxseen.New(database)
			srv.SetKxBook(book)
			srv.cfg.SetMinKxVersion(tc.min)
			addr := serveTCPOnLoopback(t, srv)
			putOnlinePeer(srv, "KXCTRL001", "127.0.0.1", 41001, peer.ConnUDP)
			putOnlinePeer(srv, "KXTGT0001", "203.0.113.90", 52000, peer.ConnUDP)

			c := dialKx(t, addr, srv.kp.PublicKey, tc.client)
			c.write(t, punchRequest("KXTGT0001", 41001))
			c.read(t)
			got := seenVersion(t, book, "KXCTRL001")
			if got != int(tc.client) {
				t.Fatalf("noted version %d, want %d", got, tc.client)
			}
		})
	}
}

// seenVersion is the version the book holds for id, -1 for none.
func seenVersion(t *testing.T, book *kxseen.Book, id string) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		all, err := book.All()
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := all[id]; ok {
			if s.Source != kxseen.SourceSignal {
				t.Fatalf("source %q", s.Source)
			}
			return int(s.Version)
		}
		if time.Now().After(deadline) {
			return -1
		}
		time.Sleep(20 * time.Millisecond)
	}
}
