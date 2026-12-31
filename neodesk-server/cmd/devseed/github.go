package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	goflag "flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

// github: the test stack's stand-in for GitHub. The stack points
// api.github.com and github.com at this machine, runs "devseed github" and
// trusts the certificate it writes, so the update check of a test instance
// finds the same release every time and never waits for GitHub (#1216).
// It knows one stable release (githubRelease) of whatever repository is
// asked for, with its manifest, and the comparison with its commit;
// everything else is 404. Flags --listen (default 127.0.0.1:443) and
// --cert, the file the certificate goes to.
func runGitHub(ctx context.Context, args []string, out io.Writer) error {
	fs := goflag.NewFlagSet("github", goflag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:443", "the address")
	file := fs.String("cert", "", "the file the certificate goes to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("--cert names the file the certificate goes to")
	}
	cert, text, err := githubCertificate(time.Now())
	if err != nil {
		return fmt.Errorf("make the certificate: %w", err)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen for GitHub: %w", err)
	}
	// Whoever waits for the file finds the address answering
	if err := os.WriteFile(*file, text, 0o644); err != nil {
		listener.Close()
		return fmt.Errorf("write the certificate: %w", err)
	}
	fmt.Fprintf(out, "github: answering on %s\n", listener.Addr())
	srv := &http.Server{Handler: logRequests(out, githubHandler()), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(out, "github: ", 0),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.ServeTLS(listener, "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// logRequests writes a line on out for each request.
func logRequests(out io.Writer, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(out, "github: %s %s%s\n", r.Method, r.Host, r.URL.Path)
		h.ServeHTTP(w, r)
	})
}

// The stand-in's release: newer than every build, so a check says that an
// update is available.
const (
	githubVersion = "99.0.0"
	githubTag     = "v" + githubVersion
	githubCommit  = "9900000000000000000000000000000000000099"
)

// githubHandler answers as api.github.com and github.com do.
func githubHandler() http.Handler {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	release := func(w http.ResponseWriter, r *http.Request) {
		address := "https://github.com/" + r.PathValue("owner") + "/" + r.PathValue("repo") + "/releases/download/" + githubTag + "/manifest.json"
		answer(w, map[string]any{"tag_name": githubTag, "name": "NeoDesk " + githubVersion, "draft": false, "prerelease": false,
			"published_at": "2026-12-01T10:00:00Z", "author": map[string]any{"login": "neodesk"},
			"assets": []any{map[string]any{"name": "manifest.json", "size": 0, "browser_download_url": address}}})
	}
	mux.HandleFunc("GET api.github.com/repos/{owner}/{repo}/releases/latest", release)
	mux.HandleFunc("GET api.github.com/repos/{owner}/{repo}/releases/tags/"+githubTag, release)
	mux.HandleFunc("GET api.github.com/repos/{owner}/{repo}/compare/{range}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.PathValue("range"), "..."+githubCommit) {
			http.NotFound(w, r)
			return
		}
		answer(w, map[string]any{"total_commits": 1,
			"commits": []any{map[string]any{"sha": githubCommit, "commit": map[string]any{"message": "feat: a newer server",
				"committer": map[string]any{"date": "2026-12-01T09:00:00Z"}, "author": map[string]any{"name": "NeoDesk"}}}},
			"files": []any{map[string]any{"filename": "neodesk-server/main.go", "status": "modified", "sha": githubCommit}}})
	})
	mux.HandleFunc("GET github.com/{owner}/{repo}/releases/download/"+githubTag+"/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"schema_version": 1, "product": updater.Product, "version": githubVersion, "channel": updater.ChannelOf(updater.BranchStable),
			"created": "2026-12-01T10:00:00Z", "owner": r.PathValue("owner"), "repo": r.PathValue("repo"), "branch": updater.BranchStable, "sha": githubCommit,
			"files": []any{map[string]any{"path": "neodesk-server-linux-amd64", "sha256": strings.Repeat("0", 64)}}})
	})
	return mux
}

// githubCertificate makes a self-signed certificate for GitHub's names and
// its text for the trust store. Its key stays in this process.
func githubCertificate(now time.Time) (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "devseed's stand-in for GitHub"},
		DNSNames: []string{"api.github.com", "github.com"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
