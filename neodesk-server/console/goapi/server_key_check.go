package goapi

import (
	"context"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// ServerKeyCheck is the answer of GET and PUT /api/server-key-check:
// whether punch-hole and relay requests must carry the server's key,
// and how many devices connected without it since CountingSince
// (RFC 3339, "" when the server counts nothing).
type ServerKeyCheck struct {
	Enforced          bool       `json:"enforced"`
	DevicesWithoutKey int        `json:"devices_without_key"`
	CountingSince     httpx.Time `json:"counting_since"`
}

// GetServerKeyCheck calls GET /api/server-key-check.
func (c *Client) GetServerKeyCheck(ctx context.Context) (*ServerKeyCheck, error) {
	return c.serverKeyCheck(ctx, http.MethodGet)
}

// SetServerKeyCheck calls PUT /api/server-key-check with {enforced} and
// returns the check as the server applied it.
func (c *Client) SetServerKeyCheck(ctx context.Context, enforced bool) (*ServerKeyCheck, error) {
	return c.serverKeyCheck(ctx, http.MethodPut, Body(NewObject("enforced", enforced)))
}

func (c *Client) serverKeyCheck(ctx context.Context, method string, opts ...CallOption) (*ServerKeyCheck, error) {
	resp, e := c.do(ctx, method, "/server-key-check", opts...)
	if e != nil {
		return nil, e
	}
	var out ServerKeyCheck
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}
