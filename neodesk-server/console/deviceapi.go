package console

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/listen"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/heartbeatsize"
)

// The NeoDesk apps' calls to the server's API that arrive at the console's
// port. An app installed with API=https://<console host> (the console behind
// a TLS proxy) sends every call there instead of the API port. The console
// answers most of them itself: sign-in, address book, plain heartbeats and
// system information (package rustdeskapi), the chat, the tickets, the
// device policy, joining and quick support. The calls below only the
// server's API can answer, so the console's port hands them to it, the way
// the API port answers a caller from outside (listen.ClientAPI in proxy
// mode: its path list, rate limits per address and body limits), before
// the console's pipeline. The client's address is the one the server's API
// takes (Options.ClientIP): a forwarded address counts only from a proxy
// in TRUSTED_PROXIES, also when TRUST_PROXY trusts any hop for the
// console's own pages, so a caller that reaches the console's port without
// the proxy cannot name a new address for each try at registration or
// pairing:
//
//   - POST /api/devices/register: enrollment. A new device proves its key
//     with a signed request or carries an enrollment token, rollout token
//     or admission in the body.
//   - GET /api/devices/register/status: the device's enrollment state. A
//     device token is only issued with the device's credential or a signed
//     proof.
//   - POST /api/devices/deploy: enrollment of a stock client with a deploy
//     token and its rendezvous key.
//   - POST /api/pairing/redeem: a pairing code and the device's signed
//     proof.
//   - GET /api/branding: the company name and logo the app shows; public,
//     as on the API port.
//   - POST /api/billing/activity: a controlled device's stretches without
//     input, which the billing in the API leaves out; checked against the
//     device's id and uuid there.
//   - POST /api/heartbeat whose body carries neodesk_envelope: the
//     heartbeat sealed with the device's key. Only the API holds the key
//     that opens it, and only its answer is sealed for the device, with the
//     access policy, commands, resources and the unread tickets. A plain
//     heartbeat, which stock RustDesk clients send, stays with the console.
//   - POST /api/audit/conn, /api/audit/file and /api/audit/alarm with
//     X-NeoDesk-Envelope: 1: audit records sealed with the device's key,
//     which the console cannot read.
//
// None of these passes the console's CSRF gate, and none needs it. The gate
// keeps another site from using the browser's console session; the API
// signs nobody in by cookie, so a request another site makes the browser
// send carries nothing the site could not send itself, and each call is
// checked by its own proof above. The console's session, permissions and
// panel access play no part in them either. Everything else on the
// console's port, also under these paths with other methods, goes through
// the pipeline as before.

// deviceAPIPaths are the calls the console's port hands to the API in any
// case, by method and path.
var deviceAPIPaths = map[string]string{
	"/api/devices/register":        http.MethodPost,
	"/api/devices/register/status": http.MethodGet,
	"/api/devices/deploy":          http.MethodPost,
	"/api/pairing/redeem":          http.MethodPost,
	"/api/branding":                http.MethodGet,
	"/api/billing/activity":        http.MethodPost,
}

// sealedAuditPaths are the audit uploads the console's port hands to the
// API when they are sealed (X-NeoDesk-Envelope: 1).
var sealedAuditPaths = map[string]bool{
	"/api/audit/conn":  true,
	"/api/audit/file":  true,
	"/api/audit/alarm": true,
}

// sealedHeartbeatPeek is the most of a heartbeat's body the console reads
// to look for neodesk_envelope. Of a longer one these first bytes say
// whether there is one; the client API reads the rest and has the limits.
const sealedHeartbeatPeek = heartbeatsize.Plain

// newDeviceAPI builds the handler the console's port hands those calls to:
// a client API in proxy mode, without routes of its own, that passes them
// to the server's API in this process. It is never started; only its
// handler serves. Without the API in this process there is none, and the
// calls stay with the console's pipeline.
func (s *Server) newDeviceAPI() {
	if s.apiListener == nil {
		return
	}
	cfg := s.cfg
	clientIP := s.apiClientIP
	if clientIP == nil {
		clientIP = httpx.SocketIP
	}
	origin := &url.URL{Scheme: "http", Host: cfg.APIHost}
	if u, err := url.Parse(cfg.APIURL); err == nil && strings.EqualFold(u.Scheme, "https") {
		origin.Scheme = "https"
	}
	s.net.deviceAPI = listen.NewClientAPI(listen.ClientAPIOptions{
		Deps:        s.deps,
		Proxy:       true,
		APIOrigin:   origin,
		API:         s.apiListener,
		InsecureAPI: cfg.AllowSelfSignedCerts,
		TrustProxy:  cfg.TrustProxy,
		ClientIP:    clientIP,
	})
}

// serveDeviceAPI answers a call of a NeoDesk app that only the server's
// API can answer with the API, and returns false for any other request.
func (s *Server) serveDeviceAPI(w http.ResponseWriter, r *http.Request) bool {
	if s.net.deviceAPI == nil || !forDeviceAPI(r) {
		return false
	}
	s.net.deviceAPI.Handler().ServeHTTP(w, r)
	return true
}

// forDeviceAPI reports whether r is one of the calls the console's port
// hands to the API. The path counts as it was sent: an escaped slash or
// letter makes another path.
func forDeviceAPI(r *http.Request) bool {
	path := r.URL.EscapedPath()
	if method, ok := deviceAPIPaths[path]; ok {
		return r.Method == method
	}
	if r.Method != http.MethodPost {
		return false
	}
	if sealedAuditPaths[path] {
		return r.Header.Get("X-NeoDesk-Envelope") == "1"
	}
	return path == "/api/heartbeat" && sealedHeartbeat(r)
}

// sealedHeartbeat reports whether the heartbeat's body is a JSON object
// with a neodesk_envelope. It reads at most sealedHeartbeatPeek+1 bytes and
// puts them back in front of the rest of the body, so whoever answers reads
// the body as it came.
func sealedHeartbeat(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, sealedHeartbeatPeek+1))
	r.Body = readBack{Reader: io.MultiReader(bytes.NewReader(head), r.Body), Closer: r.Body}
	if err != nil {
		return false
	}
	if len(head) > sealedHeartbeatPeek {
		_, _, sealed := heartbeatsize.Head(head)
		return sealed
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(head, &top) != nil {
		return false
	}
	envelope := bytes.TrimSpace(top["neodesk_envelope"])
	return len(envelope) > 0 && !bytes.Equal(envelope, []byte("null"))
}

// readBack is a body whose first bytes were read and put back.
type readBack struct {
	io.Reader
	io.Closer
}
