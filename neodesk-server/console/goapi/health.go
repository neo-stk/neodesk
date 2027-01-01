package goapi

import (
	"context"
	"net/http"
)

// Health and statistics.

// GetHealth calls GET /api/health/detail, the full health payload the API
// server gives the API key and the console, and GET /api/health, which
// anyone gets with status and version only, when that call fails. It
// returns the health object of the call that answered, with "status" set
// to "running" and "backend" set to "neodesk", or
// {status:"unreachable", backend:"neodesk", error} with the error of the
// second call when both fail.
func (c *Client) GetHealth(ctx context.Context) *Object {
	data, e := c.data(ctx, http.MethodGet, "/health/detail")
	if e != nil {
		data, e = c.data(ctx, http.MethodGet, "/health")
	}
	if e != nil {
		return NewObject("status", "unreachable", "backend", "neodesk", "error", e.Message)
	}
	o, _ := data.(*Object)
	return o.Clone().Set("status", "running").Set("backend", "neodesk")
}

// GetServerStats calls GET /api/server/stats. W or F1.
func (c *Client) GetServerStats(ctx context.Context) *Object {
	return c.wrapped(ctx, f1, http.MethodGet, "/server/stats")
}

// SyncOnlineStatus makes no call: the API server owns the peer state.
func (c *Client) SyncOnlineStatus() *Object {
	return NewObject("synced", float64(0), "skipped", true, "reason", "neodesk_manages_state")
}
