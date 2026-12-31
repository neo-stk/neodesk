package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPairingAnswersGiveTheAPIWithTheRequestsScheme: the API address of
// the pairing answers is http:// for a plain request and https:// for one
// over TLS (L147).
func TestPairingAnswersGiveTheAPIWithTheRequestsScheme(t *testing.T) {
	srv := newPairingTestServer(t)
	plain := httptest.NewRequest(http.MethodPost, "/api/pairing/config", nil)
	plain.Host = "bd.example.org"
	if got := srv.connectionEndpoints(plain)["api"].(string); !strings.HasPrefix(got, "http://bd.example.org:") {
		t.Errorf("plain request: api %s, want http://bd.example.org:...", got)
	}
	secure := httptest.NewRequest(http.MethodPost, "/api/pairing/config", nil)
	secure.Host = "bd.example.org"
	secure.TLS = &tls.ConnectionState{}
	if got := srv.connectionEndpoints(secure)["api"].(string); !strings.HasPrefix(got, "https://bd.example.org:") {
		t.Errorf("request over TLS: api %s, want https://bd.example.org:...", got)
	}
}

// TestPairingNamesAnIPv6ServerInBrackets: an address written without
// brackets keeps its last group and gets the ports behind brackets.
func TestPairingNamesAnIPv6ServerInBrackets(t *testing.T) {
	srv := newPairingTestServer(t)
	for server, want := range map[string]string{
		"2001:db8::1":           "[2001:db8::1]",
		"2001:db8::a":           "[2001:db8::a]",
		"[2001:db8::1]:21116":   "[2001:db8::1]",
		"desk.example.org:2222": "desk.example.org",
	} {
		srv.cfg.RendezvousServers = server
		got := srv.connectionEndpoints(nil)
		if got["host"] != want || got["signal"] != hostPort(want, srv.cfg.SignalPort) {
			t.Errorf("%s: host %v, signal %v, want %s", server, got["host"], got["signal"], want)
		}
	}
}
