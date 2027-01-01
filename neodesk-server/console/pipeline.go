package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session/cookie"
)

// steps lists the pipeline in the order a request passes it. The numbers
// are those of the Node console's pipeline; what is missing here has no
// step of its own in Go:
//
//	 2  error pages   every step answers errors through webui directly
//	 5  cookies       each package reads the cookies it needs
//	 7  idle check    part of the session step
//	13  device API    shares the early stage with the client API
//	20  CSRF, 404     the CSRF error is answered by step 16, the 404 by end
func (s *Server) steps() []kit.Middleware {
	d := s.deps
	cfg := s.cfg
	onError := func(w http.ResponseWriter, r *http.Request, status int, err error) {
		d.WebUI.ServerError(w, r, err, status)
	}
	static := middleware.StaticFoldersOptions{PublicDir: cfg.PublicDir, FontsDir: cfg.FontsDir, ProtosDir: cfg.ProtosDir, UploadsDir: cfg.UploadsDir, WallpapersDir: cfg.WallpapersDir, Static: cfg.Static, Production: cfg.Production, OnError: onError}
	return []kit.Middleware{
		s.securityHeaders(), // 1: security headers
		middleware.CORS(),   // 3: CORS
		// Not in the Node console either: what follows reads the opened body,
		// and its answer is sealed as a whole
		s.sealedRequests, // 3: sealed requests
		middleware.Bodies(middleware.BodyOptions{RouteBodies: true, OnError: onError}), // 4: bodies
		s.tokenOrSession,                 // 6: session
		s.csrfProvider,                   // 8: CSRF token
		middleware.StaticFolders(static), // 9: static folders
		// Not in the Node console: "Sign in as" is read-only here, before
		// the panel access guard and either route table, so every refusal
		// of an impersonation has its one code (package impersonation)
		s.impersonation.Gate(s.early, s.router), // 10: impersonation
		s.loadAccess,                            // 10: permissions and panel access
		d.Limits.AppLevel(),                     // 11: rate limiters
		stage(s.early),                          // 12: client and device API routes
		s.language,                              // 14: request language
		middleware.NoStoreForNonFiles(),         // 15: cache header
		s.csrfGate,                              // 16: CSRF gate
		middleware.MarkAPICompression(nil),      // 17: compression mark
		middleware.RequireJSON(),                // 18: JSON content type
		stage(s.router),                         // 18: routes
		s.webApp,                                // 19: web app
	}
}

// securityHeaders is step 1.
func (s *Server) securityHeaders() kit.Middleware {
	cfg := s.cfg
	return middleware.SecurityHeaders(middleware.SecurityOptions{HTTPS: cfg.HTTPS, HSTS: middleware.HSTSEnabled(cfg.HTTPS, cfg.HSTSEnabled, cfg.AllowSelfSignedCerts)})
}

// sealedRequests is the second step 3: the API requests an app sealed
// (X-NeoDesk-Envelope: 1). The app takes no other answer to one than a
// sealed one. Those deviceapi.go names went to the server's API before.
func (s *Server) sealedRequests(next http.Handler) http.Handler {
	if s.sealed == nil {
		return next
	}
	opened := s.sealed(next)
	// Checking a signature costs work, so the address has a limit in front of
	// it. Step 11 counts the opened request as its sender's own
	limited := s.deps.Limits.Sealed.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, limits.SealedBody(httpx.RawPath(r)))
		opened.ServeHTTP(w, r)
	}))
	upload := s.sealedUpload(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-NeoDesk-Envelope") == "1" {
			if limits.IsRecordUpload(r) {
				upload.ServeHTTP(w, r)
				return
			}
			limited.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sealedUpload is sealedRequests for a recording upload: it has a budget of its
// own, shows its token before its body is read, and waits for its turn to be
// opened. The turn is over when next runs: the storage may be slow, and the
// others needn't wait for it. What is refused here isn't sealed, and means
// "later" to the app.
func (s *Server) sealedUpload(next http.Handler) http.Handler {
	d := s.deps
	type turnKey struct{}
	opened := s.sealed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if end, ok := r.Context().Value(turnKey{}).(func()); ok {
			end()
		}
		next.ServeHTTP(w, r)
	}))
	upload := d.RequireDeviceToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address, device, limit := kit.ClientIP(r), kit.Device(r).DeviceID, limits.SealedBody(httpx.RawPath(r))
		w.Header().Set("Connection", "close") // while the body is not read
		r, done, ok := d.Limits.Uploads.Hold(r, address, device, limit)
		if !ok {
			limits.RefuseBusy(w, r)
			return
		}
		defer done()
		body, err := httpx.ReadHeld(r.Body, r.ContentLength, limit+1)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Del("Connection")
		r.Body = httpx.Held(body)
		turn, ok := d.Limits.Openings.Turn(r.Context(), address, device)
		if !ok {
			limits.RefuseBusy(w, r)
			return
		}
		turn = sync.OnceFunc(turn)
		defer turn()
		opened.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), turnKey{}, turn)))
	}))
	// Without a live token it is refused, and counts as any sealed request
	refused := d.Limits.Sealed.Middleware(upload)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, own, ok := d.Limits.TakeRecording(w, r)
		switch {
		case own:
			upload.ServeHTTP(w, r)
		case ok:
			refused.ServeHTTP(w, r)
		}
	})
}

// brokenEscape answers a request whose path has a broken percent escape
// (/api/devices/%zz). net/http refuses such a request before any handler,
// and the console's listeners hand it here (listen.BrokenEscapes). The
// answer is the old console's: the security headers of step 1 and 400
// from the error handler, as its router refused a parameter it could not
// decode (JSON under /api/), for the path segment that holds the escape.
// The connection closes after it.
func (s *Server) brokenEscape() http.Handler {
	return s.securityHeaders()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segment := ""
		for _, part := range strings.Split(httpx.RawPath(r), "/") {
			if _, err := url.PathUnescape(part); err != nil {
				segment = part
				break
			}
		}
		s.deps.WebUI.ServerError(w, r, &kit.ParamError{Raw: segment}, http.StatusBadRequest)
	}))
}

// buildPipeline chains the steps in front of the end of the pipeline.
func (s *Server) buildPipeline() http.Handler {
	var handler http.Handler = http.HandlerFunc(s.end)
	steps := s.steps()
	for i := len(steps) - 1; i >= 0; i-- {
		handler = steps[i](handler)
	}
	return s.begin(handler)
}

// begin prepares a request for the pipeline: the accessors of package kit.
func (s *Server) begin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.proxyHint.note(r, s.cfg.TrustProxy)
		next.ServeHTTP(w, kit.NameDamagedTable(kit.Begin(r, s.cfg.TrustProxy, s.deps.I18n.Bundle), s.deps.Store))
	})
}

// stage answers from a route table and goes on when no route of the table
// takes the request.
func stage(routes *kit.Router) kit.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !routes.Serve(w, r) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// loadAccess is step 10: it loads the role's effective permissions and
// the account's panel access policy, then lets the panel access guard
// refuse a request to a section the account may not use. The section is
// the one the request's route declares, or the one the guard's path rules
// give the path when the route declares nothing.
func (s *Server) loadAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := access.Session{UserID: kit.UserID(r)}
		if user := kit.User(r); user != nil {
			who.HasUser, who.Role = true, user.Role
		}
		loaded := s.deps.Access.Load(r.Context(), who)
		kit.SetAccess(r, loaded)
		if !s.tokenAccess(w, r, loaded) {
			return
		}
		if verdict := loaded.GuardRoute(r.Method, httpx.RawPath(r), s.routeSection(r)); !verdict.Decision.Passed() {
			s.deps.Refuse(w, r, verdict.Decision)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// routeSection is what the route that answers the request declares about
// its panel section, nil when it declares nothing or no route fits. The
// early stage is asked first, as it answers first.
func (s *Server) routeSection(r *http.Request) *access.RouteSection {
	for _, table := range []*kit.Router{s.early, s.router} {
		if route, ok := table.Find(r); ok {
			return route.Section
		}
	}
	return nil
}

// language is step 14: it picks the request language and remembers a
// ?lang= choice in a cookie.
func (s *Server) language(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lang, err := s.deps.I18n.Language(w, r)
		if err != nil {
			s.deps.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
			return
		}
		kit.SetLanguage(r, lang)
		next.ServeHTTP(w, r)
	})
}

// webApp is step 19: the files and pages of the web app.
func (s *Server) webApp(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.deps.WebUI.Handle(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// end answers what no step answered: the 404 of step 20.
func (s *Server) end(w http.ResponseWriter, r *http.Request) {
	s.deps.WebUI.NotFound(w, r)
}

// csrfGate is step 16. The gate takes the token from the X-CSRF-Token
// header or, without one, from the _csrf field of the body, which it gets
// from csrfBodyToken. A request an API token signed in passes: it carries
// no cookie, and a browser cannot send the token's header to another
// site without asking first.
func (s *Server) csrfGate(next http.Handler) http.Handler {
	gate := s.deps.CSRF.Gate(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The identity provider posts the SAML response from its own site:
		// it carries no token. It must answer a request this browser
		// started (a one-time nonce) and be signed (console/saml)
		if r.Method == http.MethodPost && r.URL.Path == "/api/auth/saml/acs" {
			next.ServeHTTP(w, r)
			return
		}
		// Incoming ticket sync webhooks are authenticated by HMAC signature
		// over the raw body, not by a browser session cookie.
		if r.Method == http.MethodPost && strings.HasPrefix(httpx.LowerASCII(r.URL.Path), "/api/integrations/ticket-sync/webhook/") && !s.cookieAuth(r) {
			next.ServeHTTP(w, r)
			return
		}
		if admintoken.FromRequest(r) != nil {
			next.ServeHTTP(w, r)
			return
		}
		gate.ServeHTTP(w, r)
	})
}

// csrfProvider is step 8: the CSRF cookie and token for the page, but
// none for a request an API token signed in.
func (s *Server) csrfProvider(next http.Handler) http.Handler {
	provider := s.deps.CSRF.Provider(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if admintoken.FromRequest(r) != nil {
			next.ServeHTTP(w, r)
			return
		}
		provider.ServeHTTP(w, r)
	})
}

// cookieAuth reports whether a cookie authenticates a request, for the
// CSRF gate: the session cookie named a stored session (signed in or
// waiting for its second factor), or a guest link's cookie came along.
// The gate checks such a request whatever else it carries; only a request
// no cookie speaks for may pass on a bearer header or the device prefix.
func (s *Server) cookieAuth(r *http.Request) bool {
	if sess := session.From(r); sess != nil && sess.FromCookie() {
		return true
	}
	if guests := s.deps.GuestAccess; guests != nil {
		if _, found := cookie.Get(r, guests.CookieName()); found {
			return true
		}
	}
	return false
}

// csrfBodyToken is the _csrf field of the body the body step has read, for
// the CSRF protector.
func csrfBodyToken(r *http.Request) string {
	token, _ := middleware.Body(r).String("_csrf")
	return token
}
