package goapi

import (
	"context"
	"net/http"
)

// GetMeshStatus calls GET /api/mesh/status. W, or {success:false, error,
// data:{enabled:false}}.
func (c *Client) GetMeshStatus(ctx context.Context) *Object {
	data, e := c.data(ctx, http.MethodGet, "/mesh/status")
	if e != nil {
		return NewObject("success", false, "error", e.Message, "data", NewObject("enabled", false))
	}
	return wrap(data)
}
