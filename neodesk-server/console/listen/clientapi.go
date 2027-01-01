package listen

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

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/binderr"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The client API port's connection limits: the headers and the body of a
// request within 10 seconds, a kept-alive connection idle for at most 5,
// and a request line with headers of 16 KB at most.
const (
	clientRequestTimeout = limits.WANRequestTimeout
	clientIdleTimeout    = limits.WANKeepAliveTimeout
	// MaxHeaderBytes plus the 4 KB net/http allows on top is 16 KB, Node's
	// limit for the request line and headers.
	MaxHeaderBytes = 16<<10 - 4<<10
	// jsonLimit is the JSON parser of the port in local mode: 64 KB.
	jsonLimit = 64 << 10
	// clientWriteStall is how long every 64 KB of an answer may take to
	// reach a client that does not read.
	clientWriteStall = time.Minute
)

// ClientAPIOptions configure the client API port.
type ClientAPIOptions struct {
	// Deps are the console's. The port registers routes on a copy whose
	// Early is a router of its own.
	Deps *kit.Deps
	// Local are the route groups the port answers itself in local mode
	// (Proxy false): rustdeskapi.Register.
	Local []func(d *kit.Deps)
	// Shared are the route groups the port answers in both modes.
	Shared []func(d *kit.Deps)
	// Proxy passes every request the port lets through to the server's
	// API (RUSTDESK_API_PROXY): to API in this process when it is set,
	// else to APIOrigin over a connection.
	Proxy     bool
	APIOrigin *url.URL
	// API is the handler the server's API listener serves
	// (api.Server.ListenerHandler). It gets each request with the client's
	// address as RemoteAddr, so the API's limits per address count each
	// client.
	API http.Handler
	// InsecureAPI accepts any certificate of an https APIOrigin
	// (ALLOW_SELF_SIGNED_CERTS).
	InsecureAPI bool
	// TrustProxy decides the client's address, as TRUST_PROXY did there.
	TrustProxy httpx.TrustProxy
	// TrustFor, when set, is the rule for one request, in place of
	// TrustProxy: the port and the console's own port, which answers the
	// client API too, stand behind different proxies.
	TrustFor func(r *http.Request) httpx.TrustProxy
	// ClientIP, when set, is the client's address for the rate limits and
	// the address the API gets, in place of TrustProxy's rule.
	ClientIP func(r *http.Request) string
	// Console, when set, answers what the console itself has for the apps
	// (a computer's chat and tickets) and returns true, before the path
	// list. It gets the request as FromClient settles it.
	Console func(w http.ResponseWriter, r *http.Request) bool
	// Now is the clock of the rate limiters. nil means time.Now.
	Now func() time.Time
	// WriteStall is how long every 64 KB of an answer may take to reach
	// the client (Deadlines.WriteStall); zero means a minute.
	WriteStall time.Duration
}

// ClientAPI is the listener for RustDesk clients (API_PORT, 21121), facing
// the internet: everything passes limits.WANStack (the path list, the
// rate limits, the body limits, the headers), then
//
//   - in proxy mode the registration routes, then the server's API;
//   - in local mode the JSON parser (64 KB, objects and arrays only), the
//     console's client API routes, the registration routes, then an empty
//     404.
//
// A request whose JSON does not parse gets 400 {"error":"Invalid JSON"},
// one over 64 KB 413, any other body error 500. CONNECT is closed without
// an answer, a request target with bytes above 0x7f gets 400.
type ClientAPI struct {
	handler http.Handler
	router  *kit.Router
	forward *apiForward
	proxy   bool
	srv     *http.Server
	addr    string
	// writeStall is Deadlines.WriteStall of the port's server
	writeStall time.Duration
}

// NewClientAPI builds the port's handler and registers its routes.
func NewClientAPI(opts ClientAPIOptions) *ClientAPI {
	c := &ClientAPI{router: kit.NewRouter(), proxy: opts.Proxy, writeStall: opts.WriteStall}
	if c.writeStall == 0 {
		c.writeStall = clientWriteStall
	}
	d := *opts.Deps
	trustFor := opts.TrustFor
	if trustFor == nil {
		trustFor = func(*http.Request) httpx.TrustProxy { return opts.TrustProxy }
	}
	clientIP := opts.ClientIP
	if clientIP == nil {
		clientIP = func(r *http.Request) string { return trustFor(r).ClientIP(r) }
	}
	d.Early = c.router
	d.Router = kit.NewRouter()
	if !opts.Proxy {
		for _, register := range opts.Local {
			register(&d)
		}
	}
	for _, register := range opts.Shared {
		register(&d)
	}
	if opts.Proxy {
		c.forward = newAPIForward(opts.APIOrigin, opts.InsecureAPI, clientIP)
		c.forward.api = opts.API
	}
	var bundle = d.I18n
	routes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bundle != nil {
			r = kit.Begin(r, trustFor(r), bundle.Bundle)
		} else {
			r = kit.Begin(r, trustFor(r), nil)
		}
		if c.router.Serve(w, r) {
			return
		}
		if c.forward != nil {
			c.forward.ServeHTTP(w, r)
			return
		}
		notFound(w, r)
	})
	parsed := middleware.RouteJSON(middleware.BodyOptions{Limit: jsonLimit, OnError: jsonError})(routes)
	inner := parsed
	if opts.Proxy {
		// The forward passes the body on as it came; the port's own routes
		// read it as JSON, as in local mode
		inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.router.Match(r) {
				parsed.ServeHTTP(w, r)
				return
			}
			routes.ServeHTTP(w, r)
		})
	}
	// In proxy mode a request still waiting for the server's API when the
	// port's time is up gets 504, as the forward's own timeout answers
	wan := limits.WANOptions{ClientIP: clientIP, Now: opts.Now, GatewayTimeout: opts.Proxy}
	if d.Limits != nil {
		wan.Uploads = d.Limits.Uploads
	}
	if d.Authn != nil {
		wan.LiveToken = d.LiveDeviceToken
		wan.UploadToken = func(w http.ResponseWriter, r *http.Request) (device string, ok bool) {
			d.RequireDeviceToken(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { device, ok = kit.Device(r).DeviceID, true })).
				ServeHTTP(w, kit.Begin(r, trustFor(r), nil))
			return device, ok
		}
	}
	stack := limits.WANStack(wan)(inner)
	c.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Served(r)
		if r.Method == http.MethodConnect {
			closeUnanswered(w)
			return
		}
		if nonASCII(r.RequestURI) || r.ProtoMajor != 1 {
			badRequest(w)
			return
		}
		r = withoutFragment(r)
		if opts.Console != nil && opts.Console(w, FromClient(r, trustFor(r))) {
			return
		}
		stack.ServeHTTP(w, r)
	})
	return c
}

// FromClient is the request as trust, the port's rule, settles it: RemoteAddr
// is the client's address, TLS says whether the client came over https, Host is
// the host it asked for, and no forwarded header is left. So whoever answers it
// needs no rule of its own for the proxies in front of this port.
func FromClient(r *http.Request, trust httpx.TrustProxy) *http.Request {
	out := r.WithContext(r.Context())
	if ip := trust.ClientIP(r); ip != "" && ip != httpx.SocketIP(r) {
		out.RemoteAddr = net.JoinHostPort(ip, "0")
	}
	if r.TLS == nil && trust.Scheme(r) == "https" {
		out.TLS = &tls.ConnectionState{}
	}
	out.Host = trust.Host(r)
	out.Header = r.Header.Clone()
	for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "X-Forwarded-Proto", "X-Forwarded-Host"} {
		out.Header.Del(name)
	}
	return out
}

// withoutFragment is the request with the path and query that come before
// a "#" in the target. net/http keeps "#x" in the path the route table
// reads, while the path list and the forward read the target up to the
// "#"; Node cut it there for both.
func withoutFragment(r *http.Request) *http.Request {
	before, _, cut := strings.Cut(r.RequestURI, "#")
	if !cut {
		return r
	}
	u, err := url.ParseRequestURI(before)
	if err != nil {
		return r
	}
	clean := *r.URL
	clean.Path, clean.RawPath, clean.RawQuery, clean.ForceQuery = u.Path, u.RawPath, u.RawQuery, u.ForceQuery
	out := r.WithContext(r.Context())
	out.URL = &clean
	return out
}

// Handler is what the port answers with.
func (c *ClientAPI) Handler() http.Handler { return c.handler }

// Router is the port's own route table.
func (c *ClientAPI) Router() *kit.Router { return c.router }

// jsonError answers a body the JSON parser refused, as the port's error
// handler did.
func jsonError(w http.ResponseWriter, r *http.Request, _ int, err error) {
	var bodyErr *middleware.BodyError
	errors.As(err, &bodyErr)
	switch {
	case bodyErr != nil && bodyErr.Type == middleware.ErrTypeParseFailed:
		logging.Logf("client-api", "WARN: RustDesk API: JSON parse error from %s", httpx.SocketIP(r))
		httpx.WriteJSON(w, r, http.StatusBadRequest, errorBody{"Invalid JSON"})
	case bodyErr != nil && bodyErr.Type == middleware.ErrTypeTooLarge:
		httpx.WriteJSON(w, r, http.StatusRequestEntityTooLarge, errorBody{"Request too large"})
	default:
		logging.Logf("client-api", "ERROR: RustDesk API error: %v", err)
		httpx.WriteJSON(w, r, http.StatusInternalServerError, errorBody{"Server error"})
	}
}

// notFound is the port's answer to what no route took: 404 without a
// body, and a log line with the address and the user agent.
func notFound(w http.ResponseWriter, r *http.Request) {
	address := strings.Join(r.Header.Values("X-Forwarded-For"), ", ")
	if address == "" {
		address = httpx.SocketIP(r)
	}
	if address == "" {
		address = "unknown"
	}
	agent := r.UserAgent()
	if len(agent) > 80 {
		agent = agent[:80]
	}
	logging.Logf("client-api", "WARN: [rustdesk-api] 404 %s %s from %s ua=%q", r.Method, httpx.OriginalURL(r), address, agent)
	w.WriteHeader(http.StatusNotFound)
}

// apiBindFailureLines are the log lines for a client API port that is
// taken or may not be bound; nil for any other listen error.
func apiBindFailureLines(port int, err error) []string {
	switch {
	case binderr.InUse(err):
		return []string{
			fmt.Sprintf("ERROR: API Port: %d FAILED (port in use)", port),
			"ERROR: Hint: Check if hbbs uses the same port, or set API_PORT env var (default: 21121)",
			fmt.Sprintf("ERROR: WARNING: RustDesk Client API could not start on port %d", port),
			"ERROR: Likely cause: hbbs API is on the same port. Client API default is 21121.",
			"ERROR: The console keeps running",
		}
	case binderr.Held(err):
		return []string{
			fmt.Sprintf("ERROR: WARNING: RustDesk Client API could not start on port %d: another program holds it or Windows has reserved it", port),
			fmt.Sprintf("ERROR: Hint: Get-NetTCPConnection -LocalPort %d shows who holds it, netsh interface ipv4 show excludedportrange protocol=tcp the reserved ranges; or set API_PORT to a free port", port),
			"ERROR: The console keeps running",
		}
	case binderr.Denied(err):
		return []string{
			fmt.Sprintf("ERROR: WARNING: RustDesk Client API could not bind port %d (permission denied)", port),
			"ERROR: Ports below 1024 require root or CAP_NET_BIND_SERVICE — set API_PORT to a high port.",
		}
	}
	return nil
}

// Start listens on host:port, with TLS when cert is not nil, and serves
// until ctx ends or Stop is called. A port that is taken or may not be
// bound is logged and left alone, and the console runs on without it;
// any other listen error is returned.
func (c *ClientAPI) Start(ctx context.Context, host string, port int, cert *tls.Certificate) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		lines := apiBindFailureLines(port, err)
		if lines == nil {
			return fmt.Errorf("client API listen on %s: %w", addr, err)
		}
		for _, line := range lines {
			logging.Logf("client-api", "%s", line)
		}
		return nil
	}
	if cert != nil {
		ln = ClientAPITLSListener(ln, ServerTLS(cert))
	} else {
		ln = PlainListener(ln)
	}
	c.addr = ln.Addr().String()
	c.srv = &http.Server{
		Handler:                      Deadlines{WriteStall: c.writeStall}.Wrap(c.handler),
		ReadHeaderTimeout:            clientRequestTimeout,
		ReadTimeout:                  clientRequestTimeout,
		IdleTimeout:                  clientIdleTimeout,
		MaxHeaderBytes:               MaxHeaderBytes,
		DisableGeneralOptionsHandler: true,
		TLSNextProto:                 map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:                     ErrorLog("client-api"),
		BaseContext:                  func(net.Listener) context.Context { return ctx },
		ConnContext:                  ConnContext,
	}
	go func() {
		if err := c.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Logf("client-api", "server stopped: %v", err)
		}
	}()
	target := "answered here"
	if c.proxy {
		target = "passed on to the server's API"
	}
	scheme := "HTTP"
	if cert != nil {
		scheme = "HTTPS"
	}
	logging.Logf("client-api", "listening on %s (%s, %s)", ln.Addr(), scheme, target)
	return nil
}

// Addr is the address the port listens on, "" when it does not.
func (c *ClientAPI) Addr() string {
	return c.addr
}

// Stop closes the listener, gives open requests ten seconds and drops
// the connections to the server's API.
func (c *ClientAPI) Stop() {
	if c.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.srv.Shutdown(ctx); err != nil {
			_ = c.srv.Close()
		}
	}
	if c.forward != nil {
		c.forward.close()
	}
}
