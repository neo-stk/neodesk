package console

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/discovery"
	"github.com/neodeskapp/neodesk/neodesk-server/console/listen"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// listeners are what the console listens on, as the old console's
// startServer and startRustDeskApiServer set them up:
//
//   - HTTP mode: the console on Port.
//   - HTTPS mode (HTTPS_ENABLED) with a certificate: the console with TLS
//     on HTTPSPort, and on Port a redirect to it unless
//     HTTP_REDIRECT_HTTPS is false. Ports below 1024 the process may not
//     bind become 5443 and 3375.
//   - HTTPS mode whose certificate files are missing or unreadable: the
//     console on Port with plain HTTP. Its session, CSRF and guest cookies
//     keep their HTTPS names without Secure (server.go).
//   - The client API port (API_ENABLED) on API_HOST:API_PORT, with TLS
//     when the certificate loads and RUSTDESK_API_TLS does not turn it
//     off.
//
// Certificate files that are there but do not make a certificate stop the
// start, for the console in HTTPS mode and for the client API port with
// TLS. A console port that is taken or may not be bound stops the start
// too; the client API port is then only logged.
type listeners struct {
	cert    *tls.Certificate
	apiCert *tls.Certificate

	servers      []*http.Server
	addr         string
	redirectAddr string
	clientAPI    *listen.ClientAPI
	// pathAPI answers the client API under ClientAPIPath: clientAPI, or
	// without that port one that never listens (as in Docker, where the
	// server's API has the port)
	pathAPI *listen.ClientAPI
	// deviceAPI answers the NeoDesk apps' calls on the console's port that
	// only the server's API can answer (deviceapi.go); it never listens
	deviceAPI *listen.ClientAPI
	// limits are the console listener's time limits; nil means
	// defaultConsoleLimits.
	limits *consoleLimits
}

// consoleLimits are the time limits of the listener that serves the
// console (HTTP or HTTPS), besides the 15 seconds for the headers.
type consoleLimits struct {
	// idle closes a kept-alive connection that sends no next request.
	idle      time.Duration
	deadlines listen.Deadlines
}

// defaultConsoleLimits keeps an idle connection 5 seconds, as Node did. A
// request body may pause for a minute and has to be complete after 5
// minutes (Node's limit for a whole request) plus one second for every KB
// it carries, so an upload of several hundred MB that keeps arriving at 1
// KB/s or more passes. Every 64 KB of an answer may take a minute to be
// read by the client, so downloads of any size pass as long as the client
// reads.
func defaultConsoleLimits() consoleLimits {
	return consoleLimits{
		idle:      5 * time.Second,
		deadlines: listen.Deadlines{BodyStall: time.Minute, BodyGrace: 5 * time.Minute, BodyRate: 1 << 10, WriteStall: time.Minute},
	}
}

// apiTLSOff are the RUSTDESK_API_TLS values that keep the client API port
// on plain HTTP.
var apiTLSOff = map[string]bool{"false": true, "0": true, "off": true, "http": true}

// loadCertificates reads and parses the certificate where the console or
// the client API port needs one, before anything listens.
func (s *Server) loadCertificates() error {
	cfg := s.cfg
	if !cfg.HTTPS && !cfg.APIEnabled {
		return nil
	}
	logf := func(format string, args ...any) { logging.Logf("console", "ERROR: "+format, args...) }
	files, ok := listen.ReadFiles(cfg.CertFile, cfg.KeyFile, cfg.CAFile, logf)
	var cert *tls.Certificate
	if ok && (cfg.HTTPS || (cfg.APIEnabled && !apiTLSOff[cfg.ClientAPITLS])) {
		var err error
		if cert, err = files.Certificate(); err != nil {
			return fmt.Errorf("certificate %s: %w", cfg.CertFile, err)
		}
	}
	if cfg.HTTPS {
		if cert != nil {
			s.net.cert = cert
		} else if cfg.Appliance {
			return fmt.Errorf("HTTPS is required on the VM appliance, but SSL certificates (%s, %s) were not found", cfg.CertFile, cfg.KeyFile)
		} else {
			logging.Logf("console", "WARN: HTTPS enabled but certificates not found/invalid")
			logging.Logf("console", "WARN: Falling back to HTTP mode")
			logging.Logf("console", "WARN:   → Session and CSRF cookies downgraded to non-Secure")
			logging.Logf("console", "WARN:   → Fix: check SSL_CERT_PATH and SSL_KEY_PATH in .env")
		}
	}
	if !cfg.APIEnabled {
		return nil
	}
	switch {
	case ok && !apiTLSOff[cfg.ClientAPITLS]:
		s.net.apiCert = cert
		logging.Logf("client-api", "API TLS: Enabled (HTTPS on :%d)", cfg.APIPort)
	case !ok && (cfg.CertFile != "" || cfg.KeyFile != "") && cfg.ClientAPITLS != "false":
		logging.Logf("client-api", "WARN: SSL certs configured but invalid — API running insecure HTTP on :%d", cfg.APIPort)
	}
	if ok && cfg.ClientAPITLS == "false" {
		logging.Logf("client-api", "WARN: RUSTDESK_API_TLS=false — RustDesk Client API is HTTP on :%d. Use only behind a trusted network/VPN or with a low-privilege account.", cfg.APIPort)
	}
	return nil
}

// newClientAPI builds the client API: for the port when API_ENABLED is
// on, and for ClientAPIPath on the console's port, there also without the
// port when the server's API runs in this process. In proxy mode it passes
// requests to that API (Options.APIListener), or without it at the scheme
// of NEODESK_API_URL and the host the console calls the API by.
func (s *Server) newClientAPI() {
	cfg := s.cfg
	if !cfg.APIEnabled && s.apiListener == nil {
		return
	}
	origin := &url.URL{Scheme: "http", Host: cfg.APIHost}
	if u, err := url.Parse(cfg.APIURL); err == nil && strings.EqualFold(u.Scheme, "https") {
		origin.Scheme = "https"
	}
	s.net.pathAPI = listen.NewClientAPI(listen.ClientAPIOptions{
		Deps:        s.deps,
		Local:       clientAPILocalRoutes,
		Shared:      clientAPISharedRoutes,
		Proxy:       cfg.ClientAPIProxy,
		APIOrigin:   origin,
		API:         s.apiListener,
		InsecureAPI: cfg.AllowSelfSignedCerts,
		TrustFor:    s.clientAPITrust,
		Console: func(w http.ResponseWriter, r *http.Request) bool {
			return s.serveDeviceChat(w, r, func() { api.DeviceChatDeadline(w, r) })
		},
	})
	if cfg.APIEnabled {
		s.net.clientAPI = s.net.pathAPI
	}
}

// openListeners opens the console's listeners.
func (s *Server) openListeners(ctx context.Context) error {
	cfg := s.cfg
	canBind := func() bool { return listen.CanBindLowPorts(cfg.Getenv) }
	warn := func(format string, args ...any) { logging.Logf("console", "WARN: "+format, args...) }
	// Port 0 (tests) asks the system for a free port
	resolve := func(port, fallback int, label string) int {
		if port == 0 {
			return 0
		}
		return listen.ResolvePort(port, fallback, label, canBind, warn)
	}
	plainPort := resolve(cfg.Port, config.DefaultConsolePort, "HTTP")
	if s.net.cert == nil {
		addr, err := s.serve(ctx, plainPort, "HTTP", s.measured(), nil)
		s.net.addr = addr
		return err
	}
	httpsPort := resolve(cfg.HTTPSPort, 5443, "HTTPS")
	addr, err := s.serve(ctx, httpsPort, "HTTPS", s.measured(), s.net.cert)
	if err != nil {
		return err
	}
	s.net.addr = addr
	if cfg.HTTPRedirect {
		if _, port, err := net.SplitHostPort(addr); err == nil {
			httpsPort, _ = strconv.Atoi(port)
		}
		// The host is chosen once: PANEL_PUBLIC_HOST, else the one address
		// the console binds. A console that binds every address has no host
		// to name, and the plain port answers a page that asks to set it
		configured := s.deps.ServerInfo.ReadPanelPublicHostValue()
		host, source := listen.RedirectHost(configured, cfg.Host)
		plain := listen.PublicHostPage(httpsPort)
		if source != "fallback" || cfg.Appliance {
			plain = listen.Redirect(host, httpsPort)
		}
		redirect, err := s.serve(ctx, plainPort, "HTTP redirect", plain, nil)
		if err != nil {
			return err
		}
		s.net.redirectAddr = redirect
		if _, port, err := net.SplitHostPort(redirect); err == nil && source == "fallback" && !cfg.Appliance {
			bound, _ := strconv.Atoi(port)
			warn("%s", listen.PublicHostWarning(configured, bound))
		}
	}
	return nil
}

// announced are LAN discovery settings with the port and scheme of the
// listener that serves the console, once it listens: the HTTPS listener
// with a certificate, the plain one otherwise (also in HTTPS mode without
// a usable certificate). Before that the configured plain port.
func (s *Server) announced(settings discovery.Settings) discovery.Settings {
	settings.HTTPS = s.net.cert != nil
	settings.Port = float64(s.cfg.Port)
	if _, port, err := net.SplitHostPort(s.net.addr); err == nil {
		if n, err := strconv.Atoi(port); err == nil {
			settings.Port = float64(n)
		}
	}
	return settings
}

// startClientAPI opens the client API port, if there is one.
func (s *Server) startClientAPI(ctx context.Context) error {
	if s.net.clientAPI == nil {
		return nil
	}
	return s.net.clientAPI.Start(ctx, s.cfg.ClientAPIHost, s.cfg.APIPort, s.net.apiCert)
}

// bindFailureLines are the log lines for a console port that cannot be
// bound: why, and what to do about it. Other errors have none; the
// start's own error names them.
func bindFailureLines(label string, port int, err error) []string {
	switch {
	case listen.Denied(err):
		return []string{
			fmt.Sprintf("ERROR: Cannot bind %s port %d — permission denied", label, port),
			"ERROR:   → Ports below 1024 require root or CAP_NET_BIND_SERVICE in the systemd unit",
			"ERROR:   → Or set HTTPS_PORT=5443 / CONSOLE_PORT=3375 and use a reverse proxy on :443",
		}
	case listen.Held(err):
		return []string{
			fmt.Sprintf("ERROR: %s port %d is held by another program or reserved by Windows", label, port),
			fmt.Sprintf("ERROR:   → Who holds it: Get-NetTCPConnection -LocalPort %d; reserved ranges: netsh interface ipv4 show excludedportrange protocol=tcp", port),
			"ERROR:   → Or set CONSOLE_PORT / HTTPS_PORT to a free port",
		}
	case listen.InUse(err):
		return []string{fmt.Sprintf("ERROR: %s port %d is already in use", label, port)}
	}
	return nil
}

// serve listens on the console's host and the port and serves h, with
// TLS when cert is set, and returns the address it listens on. A port that
// is taken or may not be bound is an error that ends the start.
func (s *Server) serve(ctx context.Context, port int, label string, h http.Handler, cert *tls.Certificate) (string, error) {
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		for _, line := range bindFailureLines(label, port, err) {
			logging.Logf("console", "%s", line)
		}
		return "", fmt.Errorf("console %s listen on %s: %w", label, addr, err)
	}
	bound := ln.Addr().String()
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 15 * time.Second,
		MaxHeaderBytes:    listen.MaxHeaderBytes,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          listen.ErrorLog("console"),
	}
	switch {
	case cert != nil:
		ln = listen.TLSListener(ln, listen.ServerTLS(cert))
		srv.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	case label == "HTTP redirect":
		// The redirect listener had Node's default limits
		ln = listen.PlainListener(ln)
		srv.ReadHeaderTimeout, srv.ReadTimeout, srv.IdleTimeout = 60*time.Second, 300*time.Second, 5*time.Second
		srv.DisableGeneralOptionsHandler = true
		srv.ConnContext = listen.ConnContext
	}
	if label != "HTTP redirect" {
		limits := defaultConsoleLimits()
		if s.net.limits != nil {
			limits = *s.net.limits
		}
		srv.IdleTimeout = limits.idle
		srv.Handler = keepAliveHint(limits.idle, limits.deadlines.Wrap(h))
		// A path with a broken percent escape gets the console's 400, not
		// net/http's own
		ln = listen.BrokenEscapes(ln, s.brokenEscape(), srv.ReadHeaderTimeout)
	}
	s.net.servers = append(s.net.servers, srv)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Logf("console", "%s server stopped: %v", label, err)
		}
	}()
	return bound, nil
}

// keepAliveHint tells clients how long an idle connection stays open,
// with "Keep-Alive: timeout=5" as Node sent it. Node's HTTP client, and
// others that read the hint, then stop using an idle connection a second
// before the server closes it. Without the hint they keep it as long as
// the server does, and a request sent just as the server closes the
// connection fails with ECONNRESET ("socket hang up"). An idle time below
// two seconds gets no hint: Node would read "timeout=1" as no limit.
func keepAliveHint(idle time.Duration, h http.Handler) http.Handler {
	secs := int(idle / time.Second)
	if secs < 2 {
		return h
	}
	value := "timeout=" + strconv.Itoa(secs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoAtLeast(1, 1) && !r.Close && r.Header.Get("Upgrade") == "" {
			w.Header().Set("Keep-Alive", value)
		}
		h.ServeHTTP(w, r)
	})
}

// closeListeners closes every listener and gives open requests ten
// seconds to finish.
func (s *Server) closeListeners() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range s.net.servers {
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
	}
	if s.net.clientAPI != nil {
		s.net.clientAPI.Stop()
	}
}

// ClientAPIAddr is the address of the client API port, "" when it does
// not listen.
func (s *Server) ClientAPIAddr() string {
	if s.net.clientAPI == nil {
		return ""
	}
	return s.net.clientAPI.Addr()
}

// ClientAPI is the client API port, nil when API_ENABLED is off.
func (s *Server) ClientAPI() *listen.ClientAPI { return s.net.clientAPI }

// ClientAPIHandler answers the client API as its port does, also when the
// console has no such port (API_ENABLED off, as in Docker). It is nil only
// without that port and without the server's API in this process.
func (s *Server) ClientAPIHandler() http.Handler {
	if s.net.pathAPI == nil {
		return nil
	}
	return s.net.pathAPI.Handler()
}
