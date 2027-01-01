package settings

import (
	"math"
	"net/http"
	"runtime"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/console/servermgmt"
)

// noAPIKey stands in for the masked API key when there is none: eight
// bullets.
const noAPIKey = "••••••••"

type infoData struct {
	App      appInfo     `json:"app"`
	Server   processInfo `json:"server"`
	GoServer any         `json:"go_server"`
	Backend  string      `json:"backend"`
	Paths    pathsInfo   `json:"paths"`
	Stats    any         `json:"stats"`
}

type appInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// NodeVersion names the runtime of the console: the Go version.
	NodeVersion string `json:"node_version"`
	Env         string `json:"env"`
}

type processInfo struct {
	Hostname      string `json:"hostname"`
	Platform      string `json:"platform"`
	Arch          string `json:"arch"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	HeapUsedBytes uint64 `json:"heap_used_bytes"`
}

type pathsInfo struct {
	Database  string `json:"database"`
	PublicKey string `json:"public_key"`
	APIKey    string `json:"api_key"`
}

// shortInfo is what an account without server.config reads of the
// server information: the versions and whether the server answers.
type shortInfo struct {
	App      shortApp    `json:"app"`
	GoServer shortServer `json:"go_server"`
}

type shortApp struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type shortServer struct {
	Status  any `json:"status"`
	Version any `json:"version,omitempty"`
}

// info answers GET /api/settings/info: the console's version and process,
// the server's health, the database and key files, and the device counts.
// Every account reads the two versions and the server's status; the host
// name, the paths, the server's health detail with its connection
// settings and the device counts of the whole server are for an account
// with server.config.
func (g *general) info(w http.ResponseWriter, r *http.Request) {
	health := g.d.Backend.GetHealth(r.Context())
	if !kit.HasPermission(r, "server.config") {
		kit.OK(w, r, shortInfo{
			App:      shortApp{Name: branding.ConsoleName, Version: g.version},
			GoServer: shortServer{Status: health.Get("status"), Version: health.Get("version")},
		})
		return
	}
	stats, err := g.d.DeviceGroups.PeerStats(r.Context())
	if err != nil {
		g.serverError(w, r, "Get server info error", err)
		return
	}
	cfg := g.d.Config
	kit.OK(w, r, infoData{
		App: appInfo{Name: branding.ConsoleName, Version: g.version, NodeVersion: runtime.Version(), Env: cfg.NodeEnv},
		Server: processInfo{
			Hostname: hostname(), Platform: servermgmt.NodePlatform(runtime.GOOS), Arch: servermgmt.Arch(),
			UptimeSeconds: int64(time.Since(g.started) / time.Second), HeapUsedBytes: heapUsed(),
		},
		GoServer: health,
		Backend:  g.d.Backend.GetActiveBackend(),
		Paths:    pathsInfo{Database: cfg.DBPath, PublicKey: cfg.PubKeyPath, APIKey: cfg.APIKeyPath},
		Stats:    stats,
	})
}

type serverInfoData struct {
	ServerID          string                     `json:"server_id"`
	RelayServer       string                     `json:"relay_server"`
	APIURL            string                     `json:"api_url"`
	APIKeyMasked      string                     `json:"api_key_masked"`
	EndpointSources   serverinfo.EndpointSources `json:"endpoint_sources"`
	EnvOverrideActive bool                       `json:"env_override_active"`
}

// serverInfo answers GET /api/settings/server-info: the addresses a
// client is given for the host of the request (a ?host= is not read),
// where each came from, and the masked API key.
func (g *general) serverInfo(w http.ResponseWriter, r *http.Request) {
	endpoints := g.d.ServerInfo.ResolveRustDeskEndpoints(serverinfo.RequestHostOf(r), "")
	key, _ := g.d.ServerInfo.GetAPIKey(true)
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

// audit answers GET /api/settings/audit?limit=&offset=: the newest
// entries of the audit log with the account's name, limit held between 1
// and 500, 100 when it is no number or 0. offset skips that many of the
// newest entries, so that a page can read past the first 500; it is 0
// when it is no number or below 0. An account limited to some devices gets
// the entries it may read (auditView).
func (g *general) audit(w http.ResponseWriter, r *http.Request) {
	limit := jsreq.ClampedInt(jsreq.Query(r, "limit"), 100, 1, 500)
	offset := jsreq.ClampedInt(jsreq.Query(r, "offset"), 0, 0, math.MaxInt32)
	view, ok := g.auditView(w, r)
	if !ok {
		return
	}
	logs, err := auditLogs(r.Context(), g.d.Store, view, limit, offset)
	if err != nil {
		g.serverError(w, r, "Get audit logs error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, answer{Success: true, Data: logs})
}
