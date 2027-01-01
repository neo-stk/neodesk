package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

const checkUsage = "Usage: neodesk-server check [--api URL] [--panel URL] [--proxy URL] [--port HOST:PORT] [--timeout-ms MS] [--insecure]"

// checkOptions are what the check reads besides Env. Tests replace them.
type checkOptions struct {
	// roots are the certificate authorities HTTPS is checked against. Nil
	// means the system's.
	roots *x509.CertPool
	// getenv reads the install's settings: the environment, then the
	// console's env file (consoleEnv).
	getenv func(string) string
}

// Check is "check": it gets the health addresses of the API and the console
// (and a proxy's address when given), each with a 2xx answer, or a 3xx with
// a Location, and over HTTPS a certificate that is valid for the host, and
// connects to each --port HOST:PORT (a port alone means 127.0.0.1). It
// prints one line per check, "PASS <what> (<status>)" or "FAIL <what>
// (<status>): <reason>", and exits with 0 when every check passed and with
// 1 otherwise. --api, --panel and --proxy are also taken as --api-url,
// --panel-url and --proxy-url.
//
// Without --api and --panel the addresses are the install's: the client
// API port (API_PORT, over HTTPS with TLS_API and a certificate), the
// console's port (CONSOLE_PORT, else PORT, else 3375; none when it is 0)
// and, when HTTPS is on with a certificate, the HTTPS port (HTTPS_PORT,
// else 5443), all on 127.0.0.1, read from the environment and the env file
// NEODESK_ENV_FILE names (else the console's .env).
//
// HTTPS is checked against the system's certificate authorities and the
// install's own certificates (SSL_CERT_PATH, SSL_CA_PATH, TLS_CERT), so a
// self-signed certificate of the install passes. On the HTTPS address the
// check chose itself, the install's own certificate passes without naming
// 127.0.0.1: it is made for the server's domain. --insecure checks no
// certificate.
func Check(args []string, env Env) int {
	return check(args, env, checkOptions{getenv: consoleEnv(env.Getenv)})
}

type checkConfig struct {
	// api and panel are nil without the flag: then the install's own
	// addresses are checked. An empty one checks nothing.
	api, panel *string
	proxy      string
	ports      []string
	timeout    time.Duration
	insecure   bool
}

// errCheckHelp asks for the usage line.
var errCheckHelp = errors.New("help")

// parseCheckArgs reads the options: --name value or --name=value.
func parseCheckArgs(args []string) (checkConfig, error) {
	c := checkConfig{timeout: 5 * time.Second}
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(args[i], "=")
		switch name {
		case "--help", "-h":
			return c, errCheckHelp
		case "--insecure":
			c.insecure = true
			continue
		case "--api", "--api-url", "--panel", "--panel-url", "--proxy", "--proxy-url", "--port", "--timeout-ms":
		default:
			return c, fmt.Errorf("Unknown option: %s", args[i])
		}
		if !hasValue {
			if i++; i == len(args) {
				return c, fmt.Errorf("%s needs a value", name)
			}
			value = args[i]
		}
		switch name {
		case "--api", "--api-url":
			c.api = &value
		case "--panel", "--panel-url":
			c.panel = &value
		case "--proxy", "--proxy-url":
			c.proxy = value
		case "--port":
			c.ports = append(c.ports, value)
		case "--timeout-ms":
			ms, err := strconv.Atoi(value)
			if err != nil {
				return c, fmt.Errorf("--timeout-ms needs a whole number of milliseconds, not %q", value)
			}
			if ms < 250 {
				return c, errors.New("--timeout-ms must be at least 250")
			}
			c.timeout = time.Duration(ms) * time.Millisecond
		}
	}
	return c, nil
}

// endpoint is an address to get. own is the certificate that is set up for
// one of the install's own HTTPS addresses.
type endpoint struct {
	url string
	own *x509.Certificate
}

// endpoints are the addresses to check: the given ones, and the install's
// for --api and --panel when they weren't. It adds the install's
// certificates to the authorities HTTPS is checked against.
func endpoints(cfg checkConfig, opts *checkOptions) []endpoint {
	value := func(key string) string { return strings.TrimSpace(opts.getenv(key)) }
	local := func(scheme, port, path string) string {
		return scheme + "://" + net.JoinHostPort("127.0.0.1", port) + path
	}
	var list []endpoint
	add := func(url string, own *x509.Certificate) {
		if url != "" {
			list = append(list, endpoint{url, own})
		}
	}
	if cfg.api != nil {
		add(*cfg.api, nil)
	} else if port := orElse(value("API_PORT"), "21121"); port != "0" {
		if cert := value("TLS_CERT"); envvar.SwitchOr(value("TLS_API"), false) && cert != "" && value("TLS_KEY") != "" {
			add(local("https", port, "/api/health"), trustCertificates(opts, cert))
		} else {
			add(local("http", port, "/api/health"), nil)
		}
	}
	if cfg.panel != nil {
		add(*cfg.panel, nil)
	} else if port := orElse(value("CONSOLE_PORT"), orElse(value("PORT"), "3375")); port != "0" {
		add(local("http", port, "/health"), nil)
		if cert := value("SSL_CERT_PATH"); envvar.SwitchOr(value("HTTPS_ENABLED"), false) && cert != "" && value("SSL_KEY_PATH") != "" {
			own := trustCertificates(opts, cert)
			trustCertificates(opts, value("SSL_CA_PATH"))
			add(local("https", orElse(value("HTTPS_PORT"), "5443"), "/health"), own)
		}
	}
	add(cfg.proxy, nil)
	return list
}

// trustCertificates adds the certificates of a PEM file to the authorities
// HTTPS is checked against (the system's when none were set) and returns
// the first one, the server's own in a chain. A file that cannot be read
// adds nothing.
func trustCertificates(opts *checkOptions, file string) *x509.Certificate {
	if opts.roots == nil {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		opts.roots = pool
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	opts.roots.AppendCertsFromPEM(data)
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
				return cert
			}
			return nil
		}
	}
	return nil
}

func check(args []string, env Env, opts checkOptions) int {
	cfg, err := parseCheckArgs(args)
	if errors.Is(err, errCheckHelp) {
		fmt.Fprintln(env.Stdout, checkUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "FAIL %s\n%s\n", err, checkUsage)
		return 1
	}
	code := 0
	report := func(what string, status int, err error) {
		if status != 0 {
			what += fmt.Sprintf(" (%d)", status)
		}
		if err != nil {
			code = 1
			fmt.Fprintf(env.Stdout, "FAIL %s: %s\n", what, err)
			return
		}
		fmt.Fprintln(env.Stdout, "PASS "+what)
	}
	for _, e := range endpoints(cfg, &opts) {
		status, err := checkEndpoint(e, cfg, opts)
		report(e.url, status, err)
	}
	for _, port := range cfg.ports {
		report(port, 0, checkPort(port, cfg.timeout))
	}
	return code
}

// checkEndpoint gets an address and returns the status of its answer, with
// an error when that is none of a server that works.
func checkEndpoint(e endpoint, cfg checkConfig, opts checkOptions) (int, error) {
	target, err := url.Parse(strings.TrimSpace(e.url))
	if err != nil || target.Scheme != "http" && target.Scheme != "https" || target.Hostname() == "" {
		return 0, errors.New("this is no address that starts with http:// or https://")
	}
	trust := &tls.Config{RootCAs: opts.roots, InsecureSkipVerify: cfg.insecure}
	if e.own != nil && !cfg.insecure {
		// Checked here instead: the install's own certificate passes
		// without naming 127.0.0.1, any other has to name it
		trust.InsecureSkipVerify = true
		trust.VerifyConnection = func(state tls.ConnectionState) error {
			served, chain := state.PeerCertificates[0], x509.NewCertPool()
			for _, c := range state.PeerCertificates[1:] {
				chain.AddCert(c)
			}
			rules := x509.VerifyOptions{Roots: opts.roots, Intermediates: chain}
			if !served.Equal(e.own) {
				rules.DNSName = target.Hostname()
			}
			if _, err := served.Verify(rules); err != nil {
				return &tls.CertificateVerificationError{UnverifiedCertificates: state.PeerCertificates, Err: err}
			}
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "NeoDesk-Installer-Protocol-Check/1")
	client := &http.Client{
		// No proxy of the environment: the check is about this address
		Transport:     &http.Transport{DisableKeepAlives: true, TLSClientConfig: trust},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err == nil {
		_, err = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}
	if err != nil {
		return 0, checkFailure(err, cfg.timeout)
	}
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
	case res.StatusCode >= 300 && res.StatusCode < 400:
		if res.Header.Get("Location") == "" {
			return res.StatusCode, errors.New("the answer redirects, but doesn't say where to")
		}
	default:
		return res.StatusCode, errors.New("something answers there, but not as it should")
	}
	return res.StatusCode, nil
}

// checkPort connects to a port and closes at once.
func checkPort(text string, timeout time.Duration) error {
	address := text
	if !strings.Contains(text, ":") {
		address = net.JoinHostPort("127.0.0.1", text)
	}
	conn, err := net.DialTimeout("tcp", address, timeout)
	if err != nil {
		return checkFailure(err, timeout)
	}
	return conn.Close()
}

// checkFailure is why an address didn't answer, without the address, which
// stands at the start of the line.
func checkFailure(err error, timeout time.Duration) error {
	var address *url.Error
	if errors.As(err, &address) {
		err = address.Err
	}
	var late net.Error
	var refused *tls.CertificateVerificationError
	switch {
	case errors.As(err, &refused) && len(refused.UnverifiedCertificates) > 0:
		return errors.New(certificateFailure(refused.Err, refused.UnverifiedCertificates))
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &late) && late.Timeout():
		return fmt.Errorf("no answer within %s", timeout)
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the connection was closed without an answer")
	}
	return err
}

// certificateFailure says what is wrong with the certificate a server sent
// (chain, its own first) and what to do about it, for the person whose
// certificate it is.
func certificateFailure(err error, chain []*x509.Certificate) string {
	served, now := chain[0], time.Now()
	var unknown x509.UnknownAuthorityError
	var name x509.HostnameError
	var invalid x509.CertificateInvalidError
	day := humanize.System(time.UTC).DateTimeZone
	selfSigned := bytes.Equal(served.RawIssuer, served.RawSubject)
	switch {
	case errors.As(err, &name):
		names := slices.Clone(served.DNSNames)
		for _, ip := range served.IPAddresses {
			names = append(names, ip.String())
		}
		if len(names) == 0 {
			return fmt.Sprintf("the certificate lists no name it is for (Subject Alternative Name), and its Common Name %q no longer counts", served.Subject.CommonName)
		}
		return fmt.Sprintf("the certificate is for %s, not for %s", strings.Join(names, ", "), name.Host)
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		which := "the certificate"
		if invalid.Cert != nil && !invalid.Cert.Equal(served) {
			which = fmt.Sprintf("the certificate of its issuer %q", invalid.Cert.Subject)
			served = invalid.Cert
		}
		if now.Before(served.NotBefore) {
			return fmt.Sprintf("%s is valid only from %s on, and this computer's clock says %s", which, day(served.NotBefore), day(now))
		}
		return fmt.Sprintf("%s expired on %s", which, day(served.NotAfter))
	case errors.As(err, &unknown) && selfSigned:
		return "the certificate is self-signed, so nobody vouches for it. Computers trust it only once it is installed on them"
	case errors.As(err, &unknown) && len(chain) == 1:
		return fmt.Sprintf("the certificate comes from %q, which this computer doesn't know, and the server doesn't send that issuer's certificate along. "+
			"With a public authority, set up the file with the full chain, such as fullchain.pem. With one of your own, install its certificate on this computer", served.Issuer)
	case errors.As(err, &unknown):
		return fmt.Sprintf("the certificate comes from %q, which this computer doesn't trust. Install that authority's certificate on it", chain[len(chain)-1].Issuer)
	}
	return "the certificate is not valid: " + err.Error()
}
