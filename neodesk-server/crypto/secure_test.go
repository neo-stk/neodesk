package crypto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"golang.org/x/crypto/nacl/secretbox"
	"google.golang.org/protobuf/proto"
)

func TestSecureTCPUsesAFreshServerKeyPerConnection(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	hello, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_Hc{Hc: &pb.HealthCheck{Token: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	version0 := uint32(0)
	var seen [][]byte
	for i := 0; i < 2; i++ {
		server, client := net.Pipe()
		c := &kxClient{force: &version0}
		sent := make(chan error, 1)
		go func() {
			err := c.handshake(t, client, pub)
			if err == nil {
				nonce := makeNonce(1)
				err = codec.WriteRawBytes(client, secretbox.Seal(nil, hello, &nonce, &c.sendKey))
			}
			sent <- err
		}()

		result, err := NegotiateSecureTCP(server, priv)
		if err != nil {
			t.Fatalf("handshake %d: %v", i+1, err)
		}
		if !result.Secure {
			t.Fatalf("handshake %d was not secure", i+1)
		}
		msg, err := result.SecureConn.ReadMessage(5 * time.Second)
		if err != nil {
			t.Fatalf("handshake %d: read encrypted message: %v", i+1, err)
		}
		if msg.GetHc().GetToken() != "hello" {
			t.Fatalf("handshake %d: decrypted %+v", i+1, msg)
		}
		if err := <-sent; err != nil {
			t.Fatalf("handshake %d: the client: %v", i+1, err)
		}
		seen = append(seen, c.serverKey)
		server.Close()
		client.Close()
	}
	if bytes.Equal(seen[0], seen[1]) {
		t.Fatal("two connections got the same server key; a leaked signing key would open every recorded session")
	}
}
