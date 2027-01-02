// Package keys answers the server's public key and API key, the
// addresses a client is given, and the QR code a mobile client scans to
// configure itself.
package keys

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/access"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/serverinfo"
)

// noAPIKey stands in for the masked API key when there is none: eight
// bullets.
const noAPIKey = "\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022"

type handlers struct {
	info *serverinfo.Service
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{info: d.ServerInfo}
	r := d.Router
	// Manage › Install › Manual setup: the accounts that let
	// computers join, as the menu shows the page. Overview's Client setup
	// reads its values from GET /api/dashboard/client-config instead
	join := d.RequireAnyPermission("enrollment.approve", "enrollment.manage")
	// The server's API key, also shortened: server.config or an admin role
	key := d.RequireAnyPermissionOrAdmin("server.config")
	r.Get("/api/keys/public", h.publicKey, d.RequireAuth, join)
	r.Get("/api/keys/public/qr", h.configQR, d.RequireAuth, join)
	r.Get("/api/keys/public/download", h.download, d.RequireAuth, join)
	r.Get("/api/keys/api", h.apiKey, d.RequireAuth, key)
	r.Get("/api/keys/server-info", h.serverInfo, d.RequireAuth, key)
	r.Get("/api/keys/qr", h.configQR, d.RequireAuth, join)
}

// endpoints are the addresses for the client that sent r: the host it
// asks for with ?host= when it is a valid one, else what the console is
// configured with.
func (h *handlers) endpoints(r *http.Request) serverinfo.ResolvedEndpoints {
	return h.info.ResolveRustDeskEndpoints(serverinfo.RequestHostOf(r), serverinfo.QueryString(r, "host"))
}

type keyData struct {
	Key string `json:"key"`
}

// publicKey answers GET /api/keys/public: the server's public key.
func (h *handlers) publicKey(w http.ResponseWriter, r *http.Request) {
	key := h.info.ResolvePublicKey(r.Context())
	if key == "" {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "keys.not_found", nil))
		return
	}
	kit.OK(w, r, keyData{Key: string(key)})
}

type configQRData struct {
	QR                   string `json:"qr"`
	ServerID             string `json:"server_id"`
	RelayServer          string `json:"relay_server"`
	APIURL               string `json:"api_url"`
	PhoneUnreachableHost bool   `json:"phone_unreachable_host"`
}

// configQR answers GET /api/keys/public/qr and GET /api/keys/qr: the
// client configuration as a QR code, with the addresses it holds.
func (h *handlers) configQR(w http.ResponseWriter, r *http.Request) {
	endpoints := h.endpoints(r)
	code := h.info.GetServerConfigQR(r.Context(), endpoints.Endpoints())
	if code == "" {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "keys.not_found", nil))
		return
	}
	kit.OK(w, r, configQRData{
		QR:                   string(code),
		ServerID:             endpoints.Host,
		RelayServer:          endpoints.Relay,
		APIURL:               endpoints.API,
		PhoneUnreachableHost: serverinfo.IsPhoneUnreachableHost(endpoints.Host),
	})
}

// download answers GET /api/keys/public/download: the public key as the
// file id_ed25519.pub.
func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	key := h.info.ResolvePublicKey(r.Context())
	if key == "" {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "keys.not_found", nil))
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="id_ed25519.pub"`)
	httpx.WriteBody(w, r, http.StatusOK, "text/plain; charset=utf-8", []byte(key))
}

type apiKeyData struct {
	Key    string `json:"key"`
	Masked bool   `json:"masked"`
}

// apiKey answers GET /api/keys/api: the API key with its middle masked.
// ?show=true asks for the whole key, which acts as an administrator on
// the server's API, so only the roles that already hold every permission
// see it whole: a key that does more than the account reading it would
// lift the account above its role (L387).
func (h *handlers) apiKey(w http.ResponseWriter, r *http.Request) {
	show := serverinfo.QueryString(r, "show") == "true"
	if show && !mayReadWholeKey(r) {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "api_errors.permission_denied_only_super_admin_see", nil))
		return
	}
	key, _ := h.info.GetAPIKey(!show)
	if key == "" {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "keys.api_not_found", nil))
		return
	}
	kit.OK(w, r, apiKeyData{Key: key, Masked: !show})
}

// mayReadWholeKey reports whether the signed-in account holds every
// permission: super_admin or the older admin.
func mayReadWholeKey(r *http.Request) bool {
	return access.IsSuperAdminRole(kit.Access(r).Role)
}

type serverInfoData struct {
	ServerID          string                     `json:"server_id"`
	RelayServer       string                     `json:"relay_server"`
	APIURL            string                     `json:"api_url"`
	APIKeyMasked      string                     `json:"api_key_masked"`
	EndpointSources   serverinfo.EndpointSources `json:"endpoint_sources"`
	EnvOverrideActive bool                       `json:"env_override_active"`
}

// serverInfo answers GET /api/keys/server-info: the addresses a client is
// given, where each came from, and the masked API key.
func (h *handlers) serverInfo(w http.ResponseWriter, r *http.Request) {
	endpoints := h.endpoints(r)
	key, _ := h.info.GetAPIKey(true)
	if key == "" {
		key = noAPIKey
	}
	kit.OK(w, r, serverInfoData{
		ServerID:          endpoints.Host,
		RelayServer:       endpoints.Relay,
		APIURL:            endpoints.API,
		APIKeyMasked:      key,
		EndpointSources:   endpoints.Sources,
		EnvOverrideActive: endpoints.EnvOverrideActive,
	})
}
