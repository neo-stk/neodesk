package meshcentral

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

func newTestGateway(t *testing.T) (*Gateway, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	database, err := db.OpenSQLite(filepath.Join(dir, "mesh.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.MeshCentralEnabled = true
	cfg.MeshCoreVersion = "1.2.0"
	cfg.MeshAgentCertFile = filepath.Join(dir, "mesh_agent.pem")
	cfg.MeshAssetsDir = filepath.Join(dir, "assets-empty")

	gw, err := NewGateway(cfg, database, events.NewBus(), "mesh-interop-test-secret-32b")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := gw.Start(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	gw.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close()
		gw.Stop()
		database.Close()
	})
	return gw, srv
}

func generateAgentKeyAndCert(t *testing.T) (*rsa.PrivateKey, []byte, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	nodeID, err := NodeIDFromCertDER(certDER)
	if err != nil {
		t.Fatal(err)
	}
	return key, certDER, nodeID
}

func random48() []byte {
	b := make([]byte, sha384Size)
	rand.Read(b)
	return b
}

func signAgent(key *rsa.PrivateKey, webHash, serverNonce, agentNonce []byte) []byte {
	data := make([]byte, 0, sha384Size*3)
	data = append(data, webHash...)
	data = append(data, serverNonce...)
	data = append(data, agentNonce...)
	sum := sha512.Sum384(data)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA384, sum[:])
	if err != nil {
		panic(err)
	}
	return sig
}

func buildAuthInfoPacket(meshRaw []byte, hostname string) []byte {
	if len(meshRaw) < 48 {
		padded := make([]byte, 48)
		copy(padded, meshRaw)
		meshRaw = padded
	}
	hn := []byte(hostname)
	pkt := make([]byte, 72+len(hn))
	binary.BigEndian.PutUint16(pkt[0:2], cmdAuthInfo)
	copy(pkt[18:66], meshRaw)
	binary.BigEndian.PutUint32(pkt[66:70], 0xffffffff)
	binary.BigEndian.PutUint16(pkt[70:72], uint16(len(hn)))
	copy(pkt[72:], hn)
	return pkt
}

func readWSBinaryCmd(ctx context.Context, conn *websocket.Conn, wantCmd uint16) []byte {
	return readWSBinaryCmdAny(ctx, conn, []uint16{wantCmd})
}

func readWSBinaryCmdAny(ctx context.Context, conn *websocket.Conn, cmds []uint16) []byte {
	want := make(map[uint16]bool)
	for _, c := range cmds {
		want[c] = true
	}
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			panic(err)
		}
		if typ == websocket.MessageBinary && len(data) >= 2 && want[readU16(data, 0)] {
			return data
		}
	}
}

// TestAgentHandshakeInterop simulates MeshAgent binary auth and NeoCore delivery.
func TestAgentHandshakeInterop(t *testing.T) {
	gw, srv := newTestGateway(t)
	agentKey, agentCert, nodeID := generateAgentKeyAndCert(t)
	approveAgent(t, gw, nodeID)

	wsURL := strings.Replace(srv.URL, "http://", "ws://", 1) + "/agent.ashx"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(-1) // the core is larger than the default takes

	webHash := make([]byte, sha384Size)
	agentNonce := random48()

	authReq := make([]byte, 98)
	binary.BigEndian.PutUint16(authReq[0:2], cmdAuthRequest)
	copy(authReq[2:50], webHash)
	copy(authReq[50:98], agentNonce)
	if err := conn.Write(ctx, websocket.MessageBinary, authReq); err != nil {
		t.Fatal(err)
	}

	resp1 := readWSBinaryCmd(ctx, conn, cmdAuthRequest)
	serverNonce := append([]byte(nil), resp1[50:98]...)

	// The server signs the agent's nonce too, as MeshCentral does; an agent
	// that doesn't find it there says nothing more
	proof := readWSBinaryCmd(ctx, conn, cmdAuthVerify)
	certEnd := 4 + int(binary.BigEndian.Uint16(proof[2:4]))
	serverCert, err := x509.ParseCertificate(proof[4:certEnd])
	if err != nil {
		t.Fatal(err)
	}
	signed := sha512.Sum384(append(append(append([]byte(nil), webHash...), agentNonce...), serverNonce...))
	if err := rsa.VerifyPKCS1v15(serverCert.PublicKey.(*rsa.PublicKey), crypto.SHA384, signed[:], proof[certEnd:]); err != nil {
		t.Fatalf("the server's signature: %v", err)
	}

	sig := signAgent(agentKey, webHash, serverNonce, agentNonce)
	agentVerify := make([]byte, 4+len(agentCert)+len(sig))
	binary.BigEndian.PutUint16(agentVerify[0:2], cmdAuthVerify)
	binary.BigEndian.PutUint16(agentVerify[2:4], uint16(len(agentCert)))
	copy(agentVerify[4:], agentCert)
	copy(agentVerify[4+len(agentCert):], sig)
	if err := conn.Write(ctx, websocket.MessageBinary, agentVerify); err != nil {
		t.Fatal(err)
	}

	meshHex := NewMeshIDHex()
	if err := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "Default", MeshID: meshHex}}); err != nil {
		t.Fatal(err)
	}
	meshRaw, _ := hex.DecodeString(meshHex)
	authInfo := buildAuthInfoPacket(meshRaw, "interop-host")
	if err := conn.Write(ctx, websocket.MessageBinary, authInfo); err != nil {
		t.Fatal(err)
	}

	_ = readWSBinaryCmd(ctx, conn, cmdAuthConfirm)
	_ = readWSBinaryCmd(ctx, conn, cmdCoreModuleHash)

	deadline := time.Now().Add(15 * time.Second)
	for gw.ActiveAgentCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if gw.ActiveAgentCount() != 1 {
		t.Fatalf("expected 1 active agent, got %d", gw.ActiveAgentCount())
	}

	peerID := ""
	gw.agents.Range(func(key, _ any) bool {
		peerID, _ = key.(string)
		return false
	})
	if peerID == "" {
		t.Fatal("missing peer id")
	}
	if gw.MeshNodeID(peerID) != nodeID {
		t.Fatalf("node id mismatch: got %s want %s", gw.MeshNodeID(peerID), nodeID)
	}

	// A message that is too short and one of an unknown kind are ignored: the
	// connection stays, and the next message is answered.
	for _, odd := range [][]byte{{0}, {0, 99, 1, 2, 3}} {
		if err := conn.Write(ctx, websocket.MessageBinary, odd); err != nil {
			t.Fatal(err)
		}
	}

	// An agent that reports another core gets the server's, and one that has
	// it is told so.
	coreHashPkt := make([]byte, 4+sha384Size)
	binary.BigEndian.PutUint16(coreHashPkt[0:2], cmdCoreModuleHash)
	copy(coreHashPkt[4:], gw.assets.CoreModuleHash)
	coreHashPkt[4]++
	if err := conn.Write(ctx, websocket.MessageBinary, coreHashPkt); err != nil {
		t.Fatal(err)
	}
	if core := readWSBinaryCmdAny(ctx, conn, []uint16{cmdCoreOk, cmdCoreModule}); string(core) != string(BuildCoreModulePacket(gw.assets.CoreModule)) {
		t.Fatalf("another core: the answer is command %d of %d bytes, want the server's core", readU16(core, 0), len(core))
	}
	coreHashPkt[4]--
	if err := conn.Write(ctx, websocket.MessageBinary, coreHashPkt); err != nil {
		t.Fatal(err)
	}
	if got := readU16(readWSBinaryCmdAny(ctx, conn, []uint16{cmdCoreOk, cmdCoreModule}), 0); got != cmdCoreOk {
		t.Fatalf("the server's own core: command %d, want %d", got, cmdCoreOk)
	}
}

// The agent MeshCentral ships for 64-bit Linux, from the release of
// Ylianst/MeshAgent that MeshCentral's agents/agent-defaults.json names.
const (
	meshAgentURL    = "https://github.com/Ylianst/MeshAgent/releases/download/legacy-1.2.6/meshagent_x86-64"
	meshAgentSHA256 = "891da8d32d0fbfec933b7ca5aa64b27650c05531a772f993601f20ae7c2c0a3b"
)

func downloadMeshAgentLinux64(dest string) error {
	resp, err := http.Get(meshAgentURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download meshagent: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(data)); sum != meshAgentSHA256 {
		return fmt.Errorf("download meshagent: SHA-256 %s, want %s", sum, meshAgentSHA256)
	}
	return os.WriteFile(dest, data, 0700)
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0700)
}

// TestNeoCoreAssetEmbedded ensures NeoCore ships in the binary.
func TestNeoCoreAssetEmbedded(t *testing.T) {
	assets, err := LoadCoreAssets("1.2.0", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(assets.CoreModule) < 100 {
		t.Fatal("neocore asset too small")
	}
	if !strings.Contains(string(assets.CoreModule), "NeoCore") {
		t.Fatal("neocore asset missing marker")
	}
	if len(assets.CoreModuleHash) != sha384Size {
		t.Fatalf("hash len %d", len(assets.CoreModuleHash))
	}
}
