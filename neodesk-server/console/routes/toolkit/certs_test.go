package toolkit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The certificates of testdata/certs are what the TLS servers of the Node
// recording showed (testdata/ssl-vectors-*.json) and what the Go test
// hands to the certificate check, so both describe the same certificates.
// Only the certificates are kept: their keys were needed for the
// recording alone. New ones would not match the recordings, which can't be
// made again.

// testServer is a TLS server of the recording: the certificates it sent,
// in order.
type testServer struct {
	Name  string
	Chain []string
}

var testServers = []testServer{
	{"full", []string{"leaf-full", "inter", "root"}},
	{"no-root", []string{"leaf-full", "inter"}},
	{"leaf-only", []string{"leaf-full"}},
	{"shuffled", []string{"leaf-full", "root", "inter"}},
	{"with-a-stranger", []string{"leaf-full", "leaf-selfsigned", "inter"}},
	{"selfsigned", []string{"leaf-selfsigned"}},
	{"multi-cn", []string{"leaf-multicn"}},
	{"expired", []string{"leaf-expired", "inter", "root"}},
	{"unknown-issuer", []string{"leaf-unknown"}},
	{"no-cert-sign", []string{"leaf-nocertsign"}},
	{"empty-cn", []string{"leaf-emptycn"}},
}

// issued is a certificate with its key.
type issuedCert struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// issue makes a certificate from a template, signed by parent or by
// itself. A template without dates is valid from 2026 to 2036.
func issue(t testing.TB, template *x509.Certificate, parent *issuedCert) *issuedCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if template.NotBefore.IsZero() {
		template.NotBefore = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		template.NotAfter = time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &issuedCert{cert, key}
}

func authority(cn string, serial int64) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: cn, Organization: []string{"NeoDesk Test"}},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
}

// loadCert reads a certificate of testdata/certs.
func loadCert(t testing.TB, name string) *x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "certs", name+".crt"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// sentBy is the certificates a test server of the recording sent.
func sentBy(t testing.TB, name string) []*x509.Certificate {
	t.Helper()
	for _, s := range testServers {
		if s.Name == name {
			var chain []*x509.Certificate
			for _, cert := range s.Chain {
				chain = append(chain, loadCert(t, cert))
			}
			return chain
		}
	}
	t.Fatalf("no test server %q", name)
	return nil
}

// rootsOf is a pool with the test root, or an empty one.
func rootsOf(t testing.TB, trusted bool) *x509.CertPool {
	pool := x509.NewCertPool()
	if trusted {
		pool.AddCert(loadCert(t, "root"))
	}
	return pool
}

// liveChain is a root, an intermediate and a server certificate for
// live.test made for one test, with the key a TLS server needs.
type liveChain struct {
	root   *issuedCert
	server tls.Certificate
}

func newLiveChain(t testing.TB) *liveChain {
	t.Helper()
	root := issue(t, authority("Live Test Root", 0x0A0B0C), nil)
	inter := issue(t, authority("Live Test Intermediate", 0x1001), root)
	leaf := issue(t, &x509.Certificate{
		SerialNumber: big.NewInt(0xF1A2B3), Subject: pkix.Name{CommonName: "live.test", Organization: []string{"Leaf Org"}},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"live.test", "*.live.test"},
	}, inter)
	return &liveChain{root: root, server: tls.Certificate{Certificate: [][]byte{leaf.cert.Raw, inter.cert.Raw}, PrivateKey: leaf.key}}
}

func (c *liveChain) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(c.root.cert)
	return pool
}

// serve starts a TLS server that shows the chain and returns its port.
func (c *liveChain) serve(t testing.TB, config *tls.Config) int {
	t.Helper()
	config.Certificates = []tls.Certificate{c.server}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.(*tls.Conn).Handshake()
				buf := make([]byte, 1)
				_, _ = conn.Read(buf)
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}
