// Package network holds the network monitoring routes: the targets to
// watch, their checks and history, the tools for a single ping, TCP, HTTP
// or DNS check, and the switch of the monitor that polls the targets.
//
// Reading targets, history and the monitor's state needs metrics.view;
// running a check on a stored target needs metrics.view and device.connect;
// running a quick tool needs device.connect; changing targets and starting
// or stopping the monitor needs server.config.
//
// The members of a target are checked before anything is stored; a
// refusal is 400 with a message that names the member.
package network

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/netmonitor"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type handlers struct {
	db      *store.DB
	monitor *netmonitor.Monitor
	log     *kit.Logger
}

// Register adds the group's routes below the mount (/api/network) and the
// monitor's polling loop as a background job. The loop does nothing until
// somebody starts the monitor through POST /monitor/start, or until the
// console starts again after it ran.
func Register(d *kit.Deps) {
	opts := netmonitor.Options{
		Store:                d.Store,
		AllowSelfSignedCerts: d.Config != nil && d.Config.AllowSelfSignedCerts,
		Lease:                d.LeaseFunc(kit.LeaseNetworkMonitor),
	}
	if d.Log != nil {
		opts.Log = d.Log
	}
	register(d, netmonitor.New(opts))
}

func register(d *kit.Deps, monitor *netmonitor.Monitor) {
	h := &handlers{db: d.Store, monitor: monitor, log: d.Log}
	if d.Jobs != nil {
		d.Jobs.Add("network monitor", monitor.Run)
		h.resumeMonitor()
		if d.Clustered {
			d.Jobs.Add("network monitor state", func(ctx context.Context) { h.followMonitor(ctx, d.LeaseFunc(kit.LeaseNetworkMonitor)) })
		}
	}
	view := d.RequirePermission("metrics.view")
	connect := d.RequirePermission("device.connect")
	config := d.RequirePermission("server.config")
	r := d.Router

	r.Get("/targets", h.listTargets, requireSession, view)
	r.Post("/targets", h.createTarget, requireSession, config)
	r.Get("/targets/{id}", h.getTarget, requireSession, view)
	r.Patch("/targets/{id}", h.updateTarget, requireSession, config)
	r.Delete("/targets/{id}", h.deleteTarget, requireSession, config)

	// A check connects from the server, as the four tools below do: it is
	// a toolkit route (device.connect), where a write to the network
	// section asks server.config. It checks a stored target, which only
	// the accounts that read the targets (metrics.view) may.
	r.Section("toolkit").Post("/targets/{id}/check", h.checkTarget, requireSession, view, connect)
	r.Get("/targets/{id}/history", h.history, requireSession, view)
	r.Get("/stats", h.stats, requireSession, view)

	r.Post("/ping", h.ping, requireSession, connect)
	r.Post("/tcp", h.tcp, requireSession, connect)
	r.Post("/http", h.httpCheck, requireSession, connect)
	r.Post("/resolve", h.resolve, requireSession, connect)

	r.Post("/monitor/start", h.startMonitor, requireSession, config)
	r.Post("/monitor/stop", h.stopMonitor, requireSession, config)
	r.Get("/monitor/status", h.monitorStatus, requireSession, view)
}

// requireSession lets a request with a signed-in account through and
// answers 401 otherwise.
func requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kit.User(r) == nil {
			kit.FailText(w, r, http.StatusUnauthorized, "Authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// detached is the context of a check or a write that goes on when the
// client has gone, as the old routes did.
func detached(r *http.Request) context.Context {
	return context.WithoutCancel(r.Context())
}

// toolContext is detached for a check of the quick tools (ping, TCP, HTTP,
// resolve), which need only device.connect. An account that may change
// the server's settings (server.config, as for the monitor's targets)
// reaches private networks like an administrator; any other account only
// public addresses, so Connect to devices alone can't probe the server's
// own network (#596).
func toolContext(r *http.Request) context.Context {
	ctx := detached(r)
	if !kit.HasPermission(r, "server.config") {
		ctx = netmonitor.PublicOnly(ctx)
	}
	return ctx
}
