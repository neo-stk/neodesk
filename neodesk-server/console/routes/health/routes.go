// Package health answers the console's health check.
package health

import (
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type handlers struct {
	now     func() time.Time
	version string
}

// Register adds the group's route.
func Register(d *kit.Deps) {
	version := ""
	if d.Config != nil {
		version = d.Config.Version
	}
	h := &handlers{now: time.Now, version: version}
	d.Router.Get("/health", h.get)
	d.Router.Get("/api/health", h.apiGet)
}

type status struct {
	Status    string `json:"status"`
	Timestamp string `json:"timestamp"`
}

type apiStatus struct {
	Status    string `json:"status"`
	Version   string `json:"version,omitempty"`
	Timestamp string `json:"timestamp"`
}

// get answers GET /health for anyone: {"status":"ok","timestamp":<now>}.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, status{Status: "ok", Timestamp: httpx.ISOTime(h.now())})
}

// apiGet answers GET /api/health for anyone: status, running version and timestamp.
func (h *handlers) apiGet(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, apiStatus{Status: "ok", Version: h.version, Timestamp: httpx.ISOTime(h.now())})
}
