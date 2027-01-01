package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// checkServers starts servers for the check and answers their ports by
// name: HTTP, one HTTPS server per certificate of testdata/certs, TCP,
// which closes each connection, GARBAGE, which answers with something that
// is no HTTP, and CLOSED, where nothing listens.
func checkServers(t *testing.T) map[string]string {
	t.Helper()
	ports := map[string]string{}
	listen := func(name string) net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		ports[name] = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		return l
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/health", http.StatusFound)
		case "/redirect-nolocation":
			w.WriteHeader(http.StatusMovedPermanently)
		case "/error":
			w.WriteHeader(http.StatusInternalServerError)
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/hang":
			<-r.Context().Done()
		case "/close":
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	})
	serve := func(l net.Listener) {
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	serve(listen("HTTP"))
	for _, name := range []string{"good", "wronghost", "expired", "self", "cnonly"} {
		cert, err := tls.LoadX509KeyPair(filepath.Join("testdata", "certs", name+".pem"), filepath.Join("testdata", "certs", name+"-key.pem"))
		if err != nil {
			t.Fatal(err)
		}
		serve(tls.NewListener(listen(strings.ToUpper(name)), &tls.Config{Certificates: []tls.Certificate{cert}}))
	}
	accept := func(l net.Listener, answer string) {
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				if answer != "" {
					_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
					_, _ = conn.Read(make([]byte, 4096))
					_, _ = conn.Write([]byte(answer))
				}
				_ = conn.Close()
			}
		}()
	}
	accept(listen("TCP"), "")
	accept(listen("GARBAGE"), "NOT HTTP\r\n\r\n")
	_ = listen("CLOSED").Close()
	return ports
}

// install is the settings of an install, for checkOptions.getenv.
type install map[string]string

func (i install) get(key string) string { return i[key] }

var certsFolder = filepath.Join("testdata", "certs")

func TestCheckEachAddress(t *testing.T) {
	ports := checkServers(t)
	placeholder := regexp.MustCompile(`\{[A-Z]+\}`)
	fill := func(s string) string {
		return placeholder.ReplaceAllStringFunc(s, func(m string) string { return ports[strings.Trim(m, "{}")] })
	}
	for _, c := range []struct {
		args string
		code int
		want string // what the line says, with the address
	}{
		{"--proxy http://127.0.0.1:{HTTP}/health", 0, "PASS http://127.0.0.1:{HTTP}/health (200)"},
		{"--proxy-url http://localhost:{HTTP}/nocontent", 0, "PASS http://localhost:{HTTP}/nocontent (204)"},
		{"--proxy http://127.0.0.1:{HTTP}/redirect", 0, "PASS http://127.0.0.1:{HTTP}/redirect (302)"},
		{"--proxy http://127.0.0.1:{HTTP}/redirect-nolocation", 1, "FAIL http://127.0.0.1:{HTTP}/redirect-nolocation (301): the answer redirects"},
		{"--proxy http://127.0.0.1:{HTTP}/error", 1, "FAIL http://127.0.0.1:{HTTP}/error (500): something answers there"},
		{"--timeout-ms 250 --proxy http://127.0.0.1:{HTTP}/hang", 1, "FAIL http://127.0.0.1:{HTTP}/hang: no answer within 250ms"},
		{"--proxy http://127.0.0.1:{HTTP}/close", 1, "FAIL http://127.0.0.1:{HTTP}/close: the connection was closed without an answer"},
		{"--proxy http://127.0.0.1:{GARBAGE}/", 1, "FAIL http://127.0.0.1:{GARBAGE}/: "},
		{"--proxy http://127.0.0.1:{CLOSED}/", 1, "FAIL http://127.0.0.1:{CLOSED}/: dial tcp 127.0.0.1:{CLOSED}"},
		{"--proxy https://127.0.0.1:{HTTP}/health", 1, "FAIL https://127.0.0.1:{HTTP}/health: http: server gave HTTP response to HTTPS client"},
		{"--proxy 127.0.0.1:{HTTP}", 1, "FAIL 127.0.0.1:{HTTP}: this is no address that starts with http"},
		{"--proxy ftp://127.0.0.1/", 1, "FAIL ftp://127.0.0.1/: this is no address that starts with http"},
		{"--proxy http://", 1, "FAIL http://: this is no address that starts with http"},

		{"--proxy https://localhost:{GOOD}/health", 0, "PASS https://localhost:{GOOD}/health (200)"},
		{"--proxy https://127.0.0.1:{GOOD}/health", 0, "PASS https://127.0.0.1:{GOOD}/health (200)"},
		{"--proxy https://localhost:{WRONGHOST}/health", 1, "FAIL https://localhost:{WRONGHOST}/health: the certificate is for other.example, *.other.example, 10.9.9.9, ::1, not for localhost"},
		{"--proxy https://localhost:{EXPIRED}/health", 1, "FAIL https://localhost:{EXPIRED}/health: the certificate expired on 1 Jan 2021, 00:00 UTC"},
		{"--proxy https://localhost:{SELF}/health", 1, "FAIL https://localhost:{SELF}/health: the certificate is self-signed"},
		{"--proxy https://localhost:{CNONLY}/health", 1, "FAIL https://localhost:{CNONLY}/health: the certificate lists no name it is for"},
		{"--insecure --proxy https://localhost:{WRONGHOST}/health", 0, "PASS https://localhost:{WRONGHOST}/health (200)"},
		{"--insecure --proxy https://localhost:{EXPIRED}/health", 0, "PASS https://localhost:{EXPIRED}/health (200)"},
		{"--insecure --proxy https://localhost:{SELF}/health", 0, "PASS https://localhost:{SELF}/health (200)"},

		{"--port 127.0.0.1:{TCP}", 0, "PASS 127.0.0.1:{TCP}"},
		{"--port {TCP}", 0, "PASS {TCP}"},
		{"--port 127.0.0.1:{CLOSED}", 1, "FAIL 127.0.0.1:{CLOSED}: dial tcp 127.0.0.1:{CLOSED}"},
		{"--port 127.0.0.1:70000", 1, "FAIL 127.0.0.1:70000: dial tcp: address 70000: invalid port"},
		{"--port abc", 1, "FAIL abc: "},
		// One that fails doesn't keep the others from being checked
		{"--port 127.0.0.1:{CLOSED} --port {TCP}", 1, "\nPASS {TCP}\n"},
	} {
		env, out, errOut := testEnv(nil)
		settings := install{"SSL_CA_PATH": filepath.Join(certsFolder, "ca.pem"), "HTTPS_ENABLED": "true", "HTTPS_PORT": ports["GOOD"],
			"SSL_CERT_PATH": filepath.Join(certsFolder, "good.pem"), "SSL_KEY_PATH": "key.pem", "CONSOLE_PORT": ports["HTTP"], "API_PORT": "0"}
		began := time.Now()
		code := check(strings.Fields(fill(c.args)), env, checkOptions{getenv: settings.get})
		if took := time.Since(began); took > 4*time.Second {
			t.Errorf("%s: took %s", fill(c.args), took)
		}
		if code != c.code || !strings.Contains(out.String(), fill(c.want)) || errOut.Len() > 0 {
			t.Errorf("%s: exit %d, want %d\n%s%swant %s", fill(c.args), code, c.code, out, errOut, fill(c.want))
		}
	}
}

func TestCheckArguments(t *testing.T) {
	run := func(args ...string) (int, string, string) {
		env, out, errOut := testEnv(nil)
		code := check(args, env, checkOptions{getenv: install{"API_PORT": "0", "CONSOLE_PORT": "0"}.get})
		return code, out.String(), errOut.String()
	}
	for _, args := range [][]string{{"--help"}, {"-h"}, {"--insecure", "--help"}} {
		if code, out, errOut := run(args...); code != 0 || out != checkUsage+"\n" || errOut != "" {
			t.Errorf("%q: exit %d, %q, %q", args, code, out, errOut)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--bogus"}, "Unknown option: --bogus"},
		{[]string{"check"}, "Unknown option: check"},
		{[]string{"--bogus=1"}, "Unknown option: --bogus=1"},
		{[]string{"--api"}, "--api needs a value"},
		{[]string{"--insecure", "--port"}, "--port needs a value"},
		{[]string{"--timeout-ms", "249"}, "--timeout-ms must be at least 250"},
		{[]string{"--timeout-ms=-1"}, "--timeout-ms must be at least 250"},
		{[]string{"--timeout-ms", "soon"}, `--timeout-ms needs a whole number of milliseconds, not "soon"`},
		{[]string{"--timeout-ms", "1.5"}, `--timeout-ms needs a whole number of milliseconds, not "1.5"`},
	} {
		if code, out, errOut := run(c.args...); code != 1 || out != "" || errOut != "FAIL "+c.want+"\n"+checkUsage+"\n" {
			t.Errorf("%q: exit %d, %q, %q, want %q", c.args, code, out, errOut, c.want)
		}
	}
	// A value may stand behind an equals sign, and hold one itself
	address := "http://127.0.0.1:1/?a=b=c"
	if code, out, _ := run("--panel="+address, "--timeout-ms=250"); code != 1 || !strings.HasPrefix(out, "FAIL "+address+": ") {
		t.Errorf("%s: exit %d, %q", address, code, out)
	}
	// An empty address checks nothing
	if code, out, errOut := run("--api", "", "--panel-url", "", "--proxy", ""); code != 0 || out != "" || errOut != "" {
		t.Errorf("empty addresses: exit %d, %q, %q", code, out, errOut)
	}
}

// On the HTTPS address the check chose itself, the certificate that is set
// up passes although it names only the server's domain. Another certificate
// there, an expired one, and the same one on an address someone gave fail.
func TestCheckTakesTheInstallsOwnCertificate(t *testing.T) {
	ports := checkServers(t)
	run := func(served, cert string, args ...string) (int, string) {
		env, out, _ := testEnv(nil)
		settings := install{
			"API_PORT": "0", "CONSOLE_PORT": ports["HTTP"], "HTTPS_ENABLED": "true", "HTTPS_PORT": ports[served],
			"SSL_CERT_PATH": filepath.Join(certsFolder, cert+".pem"), "SSL_KEY_PATH": "key.pem", "SSL_CA_PATH": filepath.Join(certsFolder, "ca.pem"),
		}
		return check(args, env, checkOptions{getenv: settings.get}), out.String()
	}
	for _, name := range []string{"wronghost", "self", "cnonly"} {
		if code, out := run(strings.ToUpper(name), name); code != 0 {
			t.Errorf("%s is set up and served: exit %d\n%s", name, code, out)
		}
	}
	for _, c := range []struct{ served, cert, want string }{
		{"WRONGHOST", "good", "the certificate is for other.example"},
		{"EXPIRED", "expired", "the certificate expired on"},
		{"SELF", "good", "the certificate is self-signed"},
	} {
		if code, out := run(c.served, c.cert); code != 1 || !strings.Contains(out, c.want) {
			t.Errorf("%s served, %s set up: exit %d\n%s", c.served, c.cert, code, out)
		}
		if code, out := run(c.served, c.cert, "--insecure"); code != 0 {
			t.Errorf("%s served with --insecure: exit %d\n%s", c.served, code, out)
		}
	}
	given := "https://localhost:" + ports["WRONGHOST"] + "/health"
	if code, out := run("WRONGHOST", "wronghost", "--proxy", given); code != 1 || !strings.Contains(out, "FAIL "+given) {
		t.Errorf("an address someone gave: exit %d\n%s", code, out)
	}

	// The API port with TLS_API speaks HTTPS alone
	settings := install{
		"API_PORT": ports["SELF"], "TLS_API": "Y", "TLS_CERT": filepath.Join(certsFolder, "self.pem"), "TLS_KEY": "key.pem", "CONSOLE_PORT": "0",
	}
	env, out, _ := testEnv(nil)
	if code := check(nil, env, checkOptions{getenv: settings.get}); code != 0 || !strings.Contains(out.String(), "PASS https://") {
		t.Errorf("the API with TLS_API: exit %d\n%s", code, out)
	}
}

// What is wrong with a certificate has a message of its own each, as the
// person who reads it has something else to do about each.
func TestCheckSaysWhatIsWrongWithACertificate(t *testing.T) {
	type signed struct {
		cert *x509.Certificate
		key  *ecdsa.PrivateKey
	}
	now := time.Now()
	issue := func(name string, by *signed, change func(*x509.Certificate)) *signed {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: name},
			NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: name != "leaf", KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
		if name == "leaf" {
			template.DNSNames = []string{"localhost"}
		}
		if change != nil {
			change(template)
		}
		parent, signer := template, key
		if by != nil {
			parent, signer = by.cert, by.key
		}
		raw, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &signed{cert, key}
	}
	expired := func(c *x509.Certificate) { c.NotBefore, c.NotAfter = now.Add(-48*time.Hour), now.Add(-24*time.Hour) }
	early := func(c *x509.Certificate) { c.NotBefore, c.NotAfter = now.Add(24*time.Hour), now.Add(48*time.Hour) }
	root := issue("Known root", nil, nil)
	middle := issue("Middle", root, nil)
	old := issue("Old middle", root, expired)
	other := issue("Other root", nil, nil)
	otherMiddle := issue("Other middle", other, nil)
	leaf := issue("leaf", middle, nil)
	for _, c := range []struct {
		what  string
		chain []*signed
		want  string // "" for a certificate that passes
	}{
		{"the full chain", []*signed{leaf, middle}, ""},
		{"no intermediate certificate", []*signed{leaf}, `the certificate comes from "CN=Middle", which this computer doesn't know, and the server doesn't send that issuer's certificate along`},
		{"an unknown authority", []*signed{issue("leaf", otherMiddle, nil), otherMiddle}, `the certificate comes from "CN=Other root", which this computer doesn't trust`},
		{"self-signed", []*signed{issue("leaf", nil, nil)}, "the certificate is self-signed"},
		{"not valid yet", []*signed{issue("leaf", middle, early), middle}, "the certificate is valid only from " + humanize.System(time.UTC).DateTimeZone(now.Add(24*time.Hour))},
		{"expired", []*signed{issue("leaf", middle, expired), middle}, "the certificate expired on " + humanize.System(time.UTC).DateTimeZone(now.Add(-24*time.Hour))},
		{"an expired intermediate certificate", []*signed{issue("leaf", old, nil), old}, `the certificate of its issuer "CN=Old middle" expired on `},
	} {
		served := tls.Certificate{PrivateKey: c.chain[0].key}
		for _, s := range c.chain {
			served.Certificate = append(served.Certificate, s.cert.Raw)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		server.TLS = &tls.Config{Certificates: []tls.Certificate{served}}
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
		roots := x509.NewCertPool()
		roots.AddCert(root.cert)
		address := "https://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port) + "/"
		env, out, _ := testEnv(nil)
		code := check([]string{"--api", "", "--panel", "", "--proxy", address}, env, checkOptions{roots: roots, getenv: install{}.get})
		want, wantCode := "PASS "+address+" (200)\n", 0
		if c.want != "" {
			want, wantCode = "FAIL "+address+": "+c.want, 1
		}
		if code != wantCode || !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: exit %d\n got %swant %s", c.what, code, out, want)
		}
		server.Close()
	}
}

// #739: without --api and --panel, check takes the install's ports from
// its settings (the console's .env here): the client API port, the
// console's port and, with HTTPS on, the HTTPS port, whose self-signed
// certificate of the install passes. Flags still win, and a console that
// is off (CONSOLE_PORT=0) is not checked.
func TestCheckTakesTheInstallsPorts(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://127.0.0.1/health", http.StatusTemporaryRedirect)
	})
	api := httptest.NewServer(ok)
	defer api.Close()
	console := httptest.NewServer(redirect)
	defer console.Close()
	tlsConsole := httptest.NewTLSServer(ok)
	defer tlsConsole.Close()
	port := func(s *httptest.Server) string { return strconv.Itoa(s.Listener.Addr().(*net.TCPAddr).Port) }

	dir := t.TempDir()
	cert := filepath.Join(dir, "neodesk.crt")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsConsole.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	writeEnv := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (int, string) {
		env, out, _ := testEnv(map[string]string{"CONSOLE_DIR": dir})
		return Check(args, env), out.String()
	}
	apiURL := "http://127.0.0.1:" + port(api) + "/api/health"
	httpURL := "http://127.0.0.1:" + port(console) + "/health"
	httpsURL := "https://127.0.0.1:" + port(tlsConsole) + "/health"

	writeEnv("API_PORT="+port(api), "PORT="+port(console), "HTTPS_ENABLED=true", "HTTPS_PORT="+port(tlsConsole),
		"SSL_CERT_PATH="+cert, "SSL_KEY_PATH="+filepath.Join(dir, "neodesk.key"))
	status, out := run()
	want := "PASS " + apiURL + " (200)\nPASS " + httpURL + " (307)\nPASS " + httpsURL + " (200)\n"
	if status != 0 || out != want {
		t.Fatalf("an install on its own ports: exit %d\n%s\nwant\n%s", status, out, want)
	}

	// CONSOLE_PORT before PORT; the HTTPS port down fails the check
	tlsConsole.Close()
	writeEnv("API_PORT="+port(api), "CONSOLE_PORT="+port(console), "PORT=1", "HTTPS_ENABLED=true", "HTTPS_PORT="+port(tlsConsole),
		"SSL_CERT_PATH="+cert, "SSL_KEY_PATH="+filepath.Join(dir, "neodesk.key"))
	status, out = run()
	if status != 1 || !strings.Contains(out, "PASS "+httpURL+" (307)") || !strings.Contains(out, "FAIL "+httpsURL) {
		t.Errorf("an install whose HTTPS port is down: exit %d\n%s", status, out)
	}

	// HTTPS off: the console's port only
	writeEnv("API_PORT="+port(api), "CONSOLE_PORT="+port(console), "HTTPS_ENABLED=false", "HTTPS_PORT="+port(tlsConsole))
	status, out = run()
	if want := "PASS " + apiURL + " (200)\nPASS " + httpURL + " (307)\n"; status != 0 || out != want {
		t.Errorf("an install without HTTPS: exit %d\n%s", status, out)
	}

	// The console off: the API only
	writeEnv("API_PORT="+port(api), "CONSOLE_PORT=0")
	if status, out = run(); status != 0 || out != "PASS "+apiURL+" (200)\n" {
		t.Errorf("an install without a console: exit %d\n%s", status, out)
	}

	// Flags win over the install's addresses
	writeEnv("API_PORT=1", "CONSOLE_PORT=1")
	status, out = run("--api", apiURL, "--panel", httpURL)
	if want := "PASS " + apiURL + " (200)\nPASS " + httpURL + " (307)\n"; status != 0 || out != want {
		t.Errorf("--api and --panel: exit %d\n%s", status, out)
	}
}
