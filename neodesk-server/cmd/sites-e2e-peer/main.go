// sites-e2e-peer is a fake RustDesk peer that registers and relays like a real
// one. The website builds it for the docs pictures of sites and relay nodes,
// whose computers it plays (shots/console.sh there). It speaks the parts of
// the client protocol a relayed session needs.
//
// Usage:
//
//	sites-e2e-peer target -server H:P -id ID -key KEY
//	sites-e2e-peer connect -server H:P -id ID -target ID -key KEY [-bytes N]
//
// With PEER_KEY_DIR set, each id keeps its key in that folder, so a server in
// managed enrollment accepts the peer again after its first approval.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/neo-stk/neodesk/neodesk-server/codec"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
	"google.golang.org/protobuf/proto"
)

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	if len(os.Args) < 2 {
		log.Fatal("usage: sites-e2e-peer target|connect ...")
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	server := fs.String("server", "", "ID server host:port")
	id := fs.String("id", "", "this peer's id")
	target := fs.String("target", "", "the peer to connect to")
	key := fs.String("key", "", "the central server's public key (base64)")
	nbytes := fs.Int("bytes", 65536, "bytes to send through the relay")
	_ = fs.Parse(args)

	switch cmd {
	case "target":
		runTarget(*server, *id, *key)
	case "connect":
		os.Exit(runConnect(*server, *id, *target, *key, *nbytes))
	default:
		log.Fatalf("unknown command %q", cmd)
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// keyFor returns the peer's public key. With PEER_KEY_DIR set it is kept
// in PEER_KEY_DIR/<id>.pub, so the peer registers with the same key every
// run, as a real client does (a server in managed enrollment refuses a
// changed key); else every run makes a new one.
func keyFor(id string) ed25519.PublicKey {
	dir := os.Getenv("PEER_KEY_DIR")
	if dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, id+".pub")); err == nil && len(b) == ed25519.PublicKeySize {
			return b
		}
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	if dir != "" {
		must(os.MkdirAll(dir, 0o700))
		must(os.WriteFile(filepath.Join(dir, id+".pub"), pub, 0o600))
	}
	return pub
}

func registerPk(id string, pk []byte) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{Id: id, Uuid: []byte("e2e-" + id), Pk: pk}}}
}

// runTarget registers over UDP as a controlled client, heartbeats, and
// answers every RequestRelay by dialing the named relay and echoing.
func runTarget(server, id, key string) {
	pk := keyFor(id)
	c, err := net.ListenUDP("udp4", nil)
	must(err)
	srv, err := net.ResolveUDPAddr("udp4", server)
	must(err)
	send := func(m *pb.RendezvousMessage) {
		b, _ := proto.Marshal(m)
		_, _ = c.WriteToUDP(b, srv)
	}
	go func() {
		for {
			send(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPeer{RegisterPeer: &pb.RegisterPeer{Id: id, Serial: 1}}})
			time.Sleep(3 * time.Second)
		}
	}()
	seen := map[string]bool{}
	registered := false
	buf := make([]byte, 65535)
	for {
		n, _, err := c.ReadFromUDP(buf)
		must(err)
		m := &pb.RendezvousMessage{}
		if proto.Unmarshal(buf[:n], m) != nil {
			continue
		}
		switch {
		case m.GetRegisterPeerResponse() != nil:
			if m.GetRegisterPeerResponse().GetRequestPk() {
				send(registerPk(id, pk))
			}
		case m.GetRegisterPkResponse() != nil:
			if !registered {
				log.Printf("target %s registered at %s (%v)", id, server, m.GetRegisterPkResponse().GetResult())
				registered = true
			}
		case m.GetRequestRelay() != nil:
			rr := m.GetRequestRelay()
			if seen[rr.Uuid] {
				continue
			}
			seen[rr.Uuid] = true
			log.Printf("target %s RequestRelay uuid=%s relay=%s", id, rr.Uuid, rr.RelayServer)
			go echoRelay(rr.RelayServer, rr.Uuid, key)
		case m.GetPunchHole() != nil:
			log.Printf("target %s got a PunchHole (relay %s)", id, m.GetPunchHole().GetRelayServer())
		}
	}
}

func dialRelay(addr, id, key string) (net.Conn, error) {
	// A relay without a port is on 21117, as the client's check_port has it
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "21117")
	}
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if err := codec.WriteRawProto(c, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{RequestRelay: &pb.RequestRelay{Uuid: id, LicenceKey: key}}}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func echoRelay(addr, id, key string) {
	c, err := dialRelay(addr, id, key)
	if err != nil {
		log.Printf("target relay %s: %v", addr, err)
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	_, _ = io.Copy(c, c)
}

type result struct {
	OK       bool   `json:"ok"`
	From     string `json:"from"`
	To       string `json:"to"`
	UUID     string `json:"uuid,omitempty"`
	Relay    string `json:"relay,omitempty"`
	Refuse   string `json:"refuse,omitempty"`
	SignedPK bool   `json:"signed_by_central"`
	Bytes    int    `json:"bytes,omitempty"`
	Millis   int64  `json:"ms"`
	Error    string `json:"error,omitempty"`
}

// runConnect starts a relayed session as a controlling client does and
// prints one JSON line; exit status 0 only when bytes went through.
func runConnect(server, id, target, key string, n int) int {
	start := time.Now()
	res := result{From: id, To: target}
	out := func() int {
		res.Millis = time.Since(start).Milliseconds()
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
		if res.OK {
			return 0
		}
		return 1
	}
	fail := func(err error) int { res.Error = err.Error(); return out() }
	sig, err := net.DialTimeout("tcp", server, 5*time.Second)
	if err != nil {
		return fail(err)
	}
	defer sig.Close()
	if m, err := codec.ReadRawProto(sig, 5*time.Second); err != nil || m.GetKeyExchange() == nil {
		return fail(fmt.Errorf("want KeyExchange first: %v %v", m, err))
	}
	if err := codec.WriteRawProto(sig, registerPk(id, keyFor(id))); err != nil {
		return fail(err)
	}
	if m, err := codec.ReadRawProto(sig, 5*time.Second); err != nil || m.GetRegisterPkResponse().GetResult() != pb.RegisterPkResponse_OK {
		return fail(fmt.Errorf("RegisterPk: %v %v", m, err))
	}
	res.UUID = uuid.NewString()
	if err := codec.WriteRawProto(sig, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{RequestRelay: &pb.RequestRelay{Id: target, Uuid: res.UUID, LicenceKey: key}}}); err != nil {
		return fail(err)
	}
	m, err := codec.ReadRawProto(sig, 10*time.Second)
	if err != nil {
		return fail(err)
	}
	rr := m.GetRelayResponse()
	if rr == nil {
		return fail(fmt.Errorf("want RelayResponse, got %v", m))
	}
	res.Relay, res.Refuse = rr.GetRelayServer(), rr.GetRefuseReason()
	res.SignedPK = signedByCentral(rr.GetPk(), key, target)
	if res.Refuse != "" {
		return out()
	}
	c, err := dialRelay(res.Relay, res.UUID, key)
	if err != nil {
		return fail(err)
	}
	defer c.Close()
	payload := make([]byte, n)
	_, _ = rand.Read(payload)
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	go func() { _, _ = c.Write(payload) }()
	got := make([]byte, n)
	if _, err := io.ReadFull(c, got); err != nil {
		return fail(fmt.Errorf("echo: %w", err))
	}
	if !bytes.Equal(got, payload) {
		return fail(fmt.Errorf("echo differs"))
	}
	res.OK, res.Bytes = true, n
	return out()
}

func signedByCentral(signed []byte, key, id string) bool {
	pub, err := wire.DecodePublicKey(key)
	if err != nil || len(signed) <= ed25519.SignatureSize {
		return false
	}
	if !ed25519.Verify(pub, signed[ed25519.SignatureSize:], signed[:ed25519.SignatureSize]) {
		return false
	}
	var idpk pb.IdPk
	return proto.Unmarshal(signed[ed25519.SignatureSize:], &idpk) == nil && idpk.Id == id
}
