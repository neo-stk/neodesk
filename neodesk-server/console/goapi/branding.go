package goapi

import (
	"context"
	"net/http"
)

// Client branding.

// GetStoredBranding calls GET /api/branding/stored: the client branding
// as it is stored, whatever the branding mode. {success:true, data}, or F1.
func (c *Client) GetStoredBranding(ctx context.Context) *Object {
	data, e := c.data(ctx, http.MethodGet, "/branding/stored")
	if e != nil {
		return fail(f1, e)
	}
	return NewObject("success", true, "data", data)
}

// SaveBranding calls POST /api/branding with body. W or F1.
func (c *Client) SaveBranding(ctx context.Context, body any) *Object {
	return c.wrapped(ctx, f1, http.MethodPost, "/branding", Body(body))
}
