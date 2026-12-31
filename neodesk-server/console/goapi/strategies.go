package goapi

import (
	"context"
	"net/http"
)

// Strategies and the device list of the client API.

// AssignStrategy calls POST /api/strategies/assign with payload. W or F2.
func (c *Client) AssignStrategy(ctx context.Context, payload any) *Object {
	return c.wrapped(ctx, f2, http.MethodPost, "/strategies/assign", Body(payload))
}

// GetStrategy calls GET /api/strategies/{guid}. W or F1.
func (c *Client) GetStrategy(ctx context.Context, guid string) *Object {
	return c.wrapped(ctx, f1, http.MethodGet, "/strategies/"+seg(guid))
}

// DeleteStrategy calls DELETE /api/strategies/{guid}. W or F2.
func (c *Client) DeleteStrategy(ctx context.Context, guid string) *Object {
	return c.wrapped(ctx, f2, http.MethodDelete, "/strategies/"+seg(guid))
}
