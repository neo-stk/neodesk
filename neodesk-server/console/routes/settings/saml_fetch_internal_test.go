package settings

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/ssrfguard"
)

// metadataWorld serves the paths of mux as the identity provider
// idp.example.test (10.0.0.5, a private address the guard lets through)
// and resolves meta.example.test to the cloud metadata address. dialed
// records the addresses the fetch connected to.
func metadataWorld(t *testing.T, mux *http.ServeMux) (metadataFetcher, *[]string) {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	real, _ := url.Parse(srv.URL)
	var dialed []string
	f := metadataFetcher{
		guard: &ssrfguard.Guard{Lookup: func(_ context.Context, host string) ([]string, error) {
			switch host {
			case "idp.example.test":
				return []string{"10.0.0.5"}, nil
			case "meta.example.test":
				return []string{"169.254.169.254"}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}},
		dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			host, _, _ := net.SplitHostPort(addr)
			if host != "10.0.0.5" {
				t.Errorf("dialed %s, an address the guard did not pass", addr)
			}
			var d net.Dialer
			return d.DialContext(ctx, network, real.Host)
		},
	}
	return f, &dialed
}

// The metadata address of authentik answers 302 to its download address
// on the same host; the fetch follows it and gets the metadata (#668).
// A redirect to an address the guard refuses, a loop and a redirect
// without an address are refused, each with a reason that names the
// address.
func TestMetadataFetchFollowsRedirects(t *testing.T) {
	const metadata = `<EntityDescriptor entityID="https://idp.example.test"/>`
	mux := http.NewServeMux()
	mux.HandleFunc("/application/saml/neodesk/metadata/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/v3/providers/saml/10/metadata/?download", http.StatusFound)
	})
	mux.HandleFunc("/api/v3/providers/saml/10/metadata/", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.URL.Query()["download"]; !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(metadata))
	})
	mux.HandleFunc("/to-cloud", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://meta.example.test/latest/meta-data/", http.StatusFound)
	})
	mux.HandleFunc("/to-loopback", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/metadata", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/nowhere", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFound)
	})
	f, dialed := metadataWorld(t, mux)
	ctx := context.Background()

	got, err := f.fetch(ctx, "http://idp.example.test/application/saml/neodesk/metadata/")
	if err != nil || string(got) != metadata {
		t.Fatalf("authentik's address: %q, %v", got, err)
	}
	if len(*dialed) != 2 {
		t.Errorf("connections %q, want one per hop", *dialed)
	}
	for path, want := range map[string]string{
		"/to-cloud":    "the redirect to http://meta.example.test/latest/meta-data/",
		"/to-loopback": "the redirect to http://127.0.0.1/metadata",
		"/loop":        "redirects more than 5 times",
		"/nowhere":     "answered 302 without an address to go to",
	} {
		_, err := f.fetch(ctx, "http://idp.example.test"+path)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %q", path, err, want)
		}
	}
}
