package meshcentral

import (
	"context"
	"encoding/binary"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A proxy's certificate is renewed while the server runs: agents that see
// the new one come in without a restart, and the old one is refused. A file
// that is being written changes nothing.
func TestARenewedWebCertCountsWithoutARestart(t *testing.T) {
	gw, srv := newTestGateway(t)
	_, first, _ := generateAgentKeyAndCert(t)
	_, second, _ := generateAgentKeyAndCert(t)
	path := filepath.Join(t.TempDir(), "fullchain.pem")
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	certPEM := func(der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}) }
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Whether the gateway goes on with an agent that saw the certificate
	taken := func(der []byte) bool {
		t.Helper()
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/agent.ashx", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		req := binary.BigEndian.AppendUint16(nil, cmdAuthRequest)
		req = append(append(req, WebCertFullHash(der)...), random48()...)
		if err := conn.Write(ctx, websocket.MessageBinary, req); err != nil {
			t.Fatal(err)
		}
		_, _, err = conn.Read(ctx)
		if ctx.Err() != nil {
			t.Fatal("no answer from the gateway")
		}
		return err == nil
	}
	check := func(when string, wantFirst, wantSecond bool) {
		t.Helper()
		if a, b := taken(first), taken(second); a != wantFirst || b != wantSecond {
			t.Errorf("%s: the first certificate %v, the second %v; want %v and %v", when, a, b, wantFirst, wantSecond)
		}
	}

	write(certPEM(first))
	gw.SetWebCertFile(path)
	check("at the start", true, false)
	write(certPEM(second))
	check("after the renewal", false, true)
	write(certPEM(first)[:40])
	check("while the file is written", false, true)
}
