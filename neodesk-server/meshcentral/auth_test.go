package meshcentral

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCookieCodecRoundTrip(t *testing.T) {
	c, err := NewCookieCodec("test-secret-key-for-mesh-cookies")
	if err != nil {
		t.Fatal(err)
	}
	data := &RelayCookieData{
		RUserID:   "user/admin",
		NodeID:    "node@test",
		Rights:    0xFFFFFFFF,
		ExpireMin: 60,
	}
	cookie, err := c.Encode(data, 60)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Decode(cookie, 60)
	if err != nil {
		t.Fatal(err)
	}
	if out.RUserID != data.RUserID || out.NodeID != data.NodeID {
		t.Fatalf("mismatch: %+v", out)
	}
}

func TestAgentCredentialsServerID(t *testing.T) {
	cred, err := LoadOrCreateAgentCredentials("")
	if err != nil {
		t.Fatal(err)
	}
	if len(cred.ServerID) != 96 { // hex sha384
		t.Fatalf("server id len %d", len(cred.ServerID))
	}
	if len(cred.ServerIDBin) != sha384Size {
		t.Fatalf("server id bin len %d", len(cred.ServerIDBin))
	}
}

func TestWebCertHashPEMAndDERMatch(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	hDER := WebCertHash(der)
	hPEM := WebCertHash(pemBytes)
	if len(hDER) != sha384Size || len(hPEM) != sha384Size {
		t.Fatalf("hash lengths der=%d pem=%d", len(hDER), len(hPEM))
	}
	if !bytes.Equal(hDER, hPEM) {
		t.Fatal("PEM and DER web cert hashes must match")
	}
	// Raw PEM bytes must NOT be hashed as opaque (legacy bug)
	if bytes.Equal(hPEM, sha384Raw(pemBytes)) {
		t.Fatal("WebCertHash must not hash raw PEM bytes")
	}
}

func TestWebCertHashFullchainUsesLeaf(t *testing.T) {
	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := x509.Certificate{
		SerialNumber:          big.NewInt(2),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, &caTmpl, &caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := x509.Certificate{
		SerialNumber: big.NewInt(3),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &leafTmpl, &caTmpl, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	fullchain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	hFull := WebCertHash(fullchain)
	hLeaf := WebCertHash(leafDER)
	hCA := WebCertHash(caDER)
	if !bytes.Equal(hFull, hLeaf) {
		t.Fatal("fullchain must hash leaf (first CERTIFICATE)")
	}
	if bytes.Equal(hFull, hCA) {
		t.Fatal("fullchain must not hash CA")
	}
}

func TestWebCertHashInvalidReturnsNil(t *testing.T) {
	if WebCertHash(nil) != nil {
		t.Fatal("nil input")
	}
	if WebCertHash([]byte{}) != nil {
		t.Fatal("empty input")
	}
	if WebCertHash([]byte("not-a-cert")) != nil {
		t.Fatal("garbage must return nil (no opaque hash fallback)")
	}
	onlyKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte{1, 2, 3}})
	if WebCertHash(onlyKey) != nil {
		t.Fatal("PEM without CERTIFICATE must return nil")
	}
}

func sha384Raw(b []byte) []byte {
	h := sha512.Sum384(b)
	return h[:]
}

func TestBuildCoreModulePacket(t *testing.T) {
	core := []byte("console.log('test');")
	pkt := BuildCoreModulePacket(core)
	if readU16(pkt, 0) != cmdCoreModule {
		t.Fatalf("cmd %d", readU16(pkt, 0))
	}
	// The agent stores what follows the hash, checks it against the hash and
	// runs it from the fifth byte on
	hash, image := pkt[4:4+sha384Size], pkt[4+sha384Size:]
	if string(image) != "\x00\x00\x00\x00"+string(core) {
		t.Fatalf("core image %q", image)
	}
	if string(hash) != string(sha384Raw(image)) {
		t.Fatal("the hash isn't the image's")
	}
}

// An agent that keeps refusing the core gets it once, then after growing
// pauses.
func TestCoreRetryPausesGrow(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}
	for i, w := range want {
		if got := coreRetry(i + 1); got != w {
			t.Errorf("pause after %d sends: %v, want %v", i+1, got, w)
		}
	}
	if got := coreRetry(1000); got != time.Hour {
		t.Errorf("longest pause %v, want an hour", got)
	}
}

func TestMeshPeerIDSanitize(t *testing.T) {
	id := meshPeerID("abc@def$ghi")
	if id == "" || len(id) < 6 {
		t.Fatalf("bad id %s", id)
	}
}

// TestWindowsAgentSignature: an agent on Windows signs with the system's
// crypto, which wraps the signature in PKCS #7 (testdata made with openssl
// smime -sign -binary -noattr -nodetach -md sha384).
func TestWindowsAgentSignature(t *testing.T) {
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	cert, signature := read("windows-agent-cert.der"), read("windows-agent-signature.der")
	nonce := func(b byte) []byte { return bytes.Repeat([]byte{b}, sha384Size) }
	if _, err := VerifyAgentSignature(cert, signature, nonce(1), nonce(2), nonce(3)); err != nil {
		t.Fatal(err)
	}
	// The message carries the data it signed; only the server's own counts
	if _, err := VerifyAgentSignature(cert, signature, nonce(1), nonce(9), nonce(3)); err == nil {
		t.Error("a signature over another nonce is taken")
	}
	for n := range signature {
		_, _ = VerifyAgentSignature(cert, signature[:n], nonce(1), nonce(2), nonce(3))
	}
	if _, err := VerifyAgentSignature(cert, signature[:len(signature)-1], nonce(1), nonce(2), nonce(3)); err == nil {
		t.Error("a cut message is taken")
	}
}

// Only a missing key file is made. One that is there is never written to: a
// good one is read, and a damaged one is an error.
func TestAgentKeyFileIsLeftAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "mesh_agent_server.pem")
	made, err := LoadOrCreateAgentCredentials(path)
	if err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(made.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file []byte
		ok   bool
	}{
		"good":              {good, true},
		"good, as PKCS #8":  {pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), true},
		"cut short":         {good[:len(good)/2], false},
		"empty":             {nil, false},
		"a damaged content": {pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: pkcs8[:40]}), false},
	} {
		if err := os.WriteFile(path, tc.file, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadOrCreateAgentCredentials(path)
		if tc.ok && (err != nil || got.ServerID != made.ServerID) || !tc.ok && err == nil {
			t.Errorf("%s: %v", name, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, tc.file) {
			t.Errorf("%s: the file was written to (%v)", name, err)
		}
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Errorf("files beside the key: %v, %v", left, err)
	}
}
