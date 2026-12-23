package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

// The updater takes the stand-in's certificate and release as GitHub's
// (#1216).
func TestTheUpdaterFindsTheStandInsRelease(t *testing.T) {
	cert, text, err := githubCertificate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(githubHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(text) {
		t.Fatal("the certificate does not read")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Listener.Addr().String())
		}}
	defer transport.CloseIdleConnections()
	svc := updater.New(updater.Options{DataDir: t.TempDir(), Version: "4.2.1", Commit: "1111111111111111111111111111111111111111",
		Getenv: func(string) string { return "" }, Transport: transport})
	got, err := svc.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdateAvailable || got.LatestVersion != githubVersion || got.CommitsBehind != 1 || got.Components["server"].FileCount != 1 {
		t.Errorf("check %+v", got)
	}
}
