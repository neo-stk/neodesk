package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// rdpServer answers RDP negotiations with one X.224 answer and shows a
// self-signed certificate when the answer picks TLS or NLA.
func rdpServer(t *testing.T, answer []byte) (port int, fingerprint string) {
	t.Helper()
	https := httptest.NewUnstartedServer(nil)
	https.StartTLS()
	certificate := https.TLS.Certificates[0]
	https.Close()
	sum := sha256.Sum256(certificate.Certificate[0])
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := io.ReadFull(conn, make([]byte, 19)); err != nil {
					return
				}
				_, _ = conn.Write(answer)
				_ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}}).Handshake()
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, hex.EncodeToString(sum[:])
}

func negotiated(kind, protocol byte) []byte {
	return []byte{3, 0, 0, 19, 14, 0xd0, 0, 0, 0x12, 0x34, 0, kind, 0, 8, 0, protocol, 0, 0, 0}
}

// TestRemoteTargetCertificate: an RDP session starts only with a
// certificate the server could check. One nobody knows comes back with its
// fingerprint to trust, one that changed without.
func TestRemoteTargetCertificate(t *testing.T) {
	withNLA, fingerprint := rdpServer(t, negotiated(2, 2))
	withTLS, _ := rdpServer(t, negotiated(2, 1))
	plain, _ := rdpServer(t, negotiated(2, 0))
	old, _ := rdpServer(t, []byte{3, 0, 0, 11, 6, 0xd0, 0, 0, 0x12, 0x34, 0})
	trusted := strings.ToUpper(fingerprint[:2] + ":" + fingerprint[2:])
	for name, c := range map[string]struct {
		port        int
		mode, saved string
		want        remoteTargetSecurity
		refused     string // the reason code
		toTrust     bool
	}{
		"unknown certificate with NLA": {port: withNLA, mode: "preferred", refused: "rdp_untrusted_certificate", toTrust: true},
		"unknown certificate with TLS": {port: withTLS, mode: "required", refused: "rdp_untrusted_certificate", toTrust: true},
		"trusted certificate":          {port: withNLA, mode: "required", saved: trusted, want: remoteTargetSecurity{certificateChecked: true}},
		"another certificate":          {port: withNLA, mode: "preferred", saved: strings.Repeat("ab", 32), refused: "rdp_other_certificate"},
		"no TLS":                       {port: plain, mode: "preferred", want: remoteTargetSecurity{mode: "rdp"}},
		"no TLS, an old server":        {port: old, mode: "preferred", want: remoteTargetSecurity{mode: "rdp"}},
		"no TLS but required":          {port: old, mode: "required", refused: "rdp_no_tls"},
		"no TLS but a trusted one":     {port: old, mode: "preferred", saved: trusted, refused: "rdp_no_tls"},
		"TLS off":                      {port: withTLS, mode: "disabled", want: remoteTargetSecurity{mode: "rdp"}},
		"TLS off but a trusted one":    {port: withTLS, mode: "disabled", saved: trusted, refused: "rdp_tls_off"},
	} {
		t.Run(name, func(t *testing.T) {
			target := &db.RemoteTarget{Protocol: "rdp", Port: c.port, TLSMode: c.mode, CertFingerprint: c.saved}
			got, err := checkRemoteTargetSecurity(context.Background(), target, "127.0.0.1", "pc.example.com")
			var refusal *remoteTargetCertificateError
			if errors.As(err, &refusal); (err != nil) != (c.refused != "") || err != nil && (refusal == nil || refusal.code != c.refused) {
				t.Fatalf("refused with %v, want the reason %q", err, c.refused)
			}
			if err != nil && !strings.HasSuffix(string(guacError(err)), c.refused+";") {
				t.Errorf("the viewer gets %s, want the reason at its end", guacError(err))
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			if refusal != nil && (refusal.fingerprint == fingerprint || refusal.fingerprint != "") != c.toTrust {
				t.Errorf("fingerprint to trust %q, want one: %v", refusal.fingerprint, c.toTrust)
			}
		})
	}
}

// TestRemoteTargetIgnoresOnlyACheckedCertificate: guacd leaves the
// certificate alone only when the server checked it, whatever the browser
// asks for.
func TestRemoteTargetIgnoresOnlyACheckedCertificate(t *testing.T) {
	names := []string{"security", "ignore-cert"}
	for _, c := range []struct {
		security remoteTargetSecurity
		want     string
	}{
		{remoteTargetSecurity{}, "|false"},
		{remoteTargetSecurity{mode: "rdp"}, "rdp|false"},
		{remoteTargetSecurity{certificateChecked: true}, "|true"},
	} {
		got := rewriteRemoteTargetConnect([]string{"any", "true"}, names, &db.RemoteTarget{Protocol: "rdp"}, "", c.security, remoteTargetLimits{})
		if strings.Join(got, "|") != c.want {
			t.Errorf("%+v: got %q, want %q", c.security, strings.Join(got, "|"), c.want)
		}
	}
}
