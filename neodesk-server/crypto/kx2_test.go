package crypto

import (
	"crypto/ed25519"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// kx2Client answers the server's offer with version 2. change alters its
// answer before it goes out.
func kx2Client(t *testing.T, conn net.Conn, serverPub ed25519.PublicKey, change func(*pb.KeyExchange)) (*kxClient, error) {
	t.Helper()
	first, err := codec.ReadRawProto(conn, 5*time.Second)
	if err != nil {
		return nil, err
	}
	signed := first.GetKeyExchange().GetSignedParams()
	if !ed25519.Verify(serverPub, signed[64:], signed[:64]) {
		t.Fatal("signed_params do not verify")
	}
	var params pb.KxParams
	if err := proto.Unmarshal(signed[64+len(KxParamsDomain):], &params); err != nil {
		t.Fatal(err)
	}
	if first.GetKeyExchange().GetVersion() != 1 || params.GetVersion() != 1 {
		t.Fatal("version 2 went over the wire as a number")
	}
	ciphertext, secret, err := hybrid.Encapsulate(params.GetNdKemPk())
	if err != nil {
		t.Fatal(err)
	}
	c := &kxClient{}
	c.sendKey, c.recvKey, err = Kx2SessionKeys(secret, true, signed[64:], ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	answer := &pb.KeyExchange{NdKemCt: ciphertext}
	if change != nil {
		change(answer)
	}
	return c, codec.WriteRawProto(conn, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_KeyExchange{KeyExchange: answer}})
}

func runKx2(t *testing.T, change func(*pb.KeyExchange)) (*kxClient, *HandshakeResult, error, net.Conn) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	server, client := net.Pipe()
	t.Cleanup(func() { server.Close(); client.Close() })
	type result struct {
		r   *HandshakeResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := NegotiateSecureTCP(server, priv)
		done <- result{r, err}
	}()
	c, err := kx2Client(t, client, pub, change)
	if err != nil {
		t.Fatal(err)
	}
	got := <-done
	return c, got.r, got.err, client
}

func TestSecureTCPVersion2BothWays(t *testing.T) {
	c, r, err, conn := runKx2(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.SecureConn.KxVersion() != 2 || c.sendKey == c.recvKey {
		t.Fatalf("version %d, one key both ways: %v", r.SecureConn.KxVersion(), c.sendKey == c.recvKey)
	}
	if !exchange(t, c, r.SecureConn, conn) {
		t.Fatal("frames did not cross at version 2")
	}
}

func TestSecureTCPVersion2ChangedOnTheWay(t *testing.T) {
	for name, change := range map[string]func(*pb.KeyExchange){
		"another length":     func(k *pb.KeyExchange) { k.NdKemCt = k.NdKemCt[1:] },
		"both kinds of key":  func(k *pb.KeyExchange) { k.Keys = [][]byte{fill(1), fill(2)} },
		"a version number":   func(k *pb.KeyExchange) { k.Version = 1 },
		"signed params":      func(k *pb.KeyExchange) { k.SignedParams = []byte{1} },
		"neither kind of it": func(k *pb.KeyExchange) { k.NdKemCt = nil },
	} {
		if _, _, err, _ := runKx2(t, change); err == nil || !strings.Contains(err.Error(), "secure:") {
			t.Errorf("%s: %v, want the connection to end", name, err)
		}
	}
	// A changed ciphertext shows at the first frame
	c, r, err, conn := runKx2(t, func(k *pb.KeyExchange) { k.NdKemCt[3] ^= 1 })
	if err != nil {
		t.Fatal(err)
	}
	if exchange(t, c, r.SecureConn, conn) {
		t.Fatal("frames crossed after the ciphertext was changed")
	}
}
