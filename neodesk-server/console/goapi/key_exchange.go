package goapi

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
)

// KeyExchange is the answer of GET and PUT /api/key-exchange: the oldest
// key exchange version the server accepts, the newest it takes as that, the
// oldest apps that run version 2 when that is one to choose, the devices that last ran or reported an older one than the newest, and how
// many devices it has not seen run or report any.
type KeyExchange struct {
	MinVersion         int                 `json:"min_version"`
	NewestVersion      int                 `json:"newest_version"`
	OldDevices         []KeyExchangeDevice `json:"old_devices"`
	UnseenDevicesCount int                 `json:"unseen_devices_count"`
	Version2Apps       *crypto.KxApps      `json:"version_2_apps,omitempty"`
}

// KeyExchangeDevice is one device of KeyExchange.OldDevices.
type KeyExchangeDevice struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Platform   string     `json:"platform"`
	AppVersion string     `json:"app_version"`
	KxVersion  int        `json:"kx_version"`
	Source     string     `json:"source"`
	SeenAt     httpx.Time `json:"seen_at"`
	LastOnline httpx.Time `json:"last_online_at"`
}

// GetKeyExchange calls GET /api/key-exchange.
func (c *Client) GetKeyExchange(ctx context.Context) (*KeyExchange, error) {
	return c.keyExchange(ctx, http.MethodGet)
}

// SetKeyExchange calls PUT /api/key-exchange with {min_version} and
// returns the setting as the server applied it.
func (c *Client) SetKeyExchange(ctx context.Context, minVersion int) (*KeyExchange, error) {
	return c.keyExchange(ctx, http.MethodPut, Body(NewObject("min_version", minVersion)))
}

func (c *Client) keyExchange(ctx context.Context, method string, opts ...CallOption) (*KeyExchange, error) {
	resp, e := c.do(ctx, method, "/key-exchange", opts...)
	if e != nil {
		return nil, e
	}
	var out KeyExchange
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}
	if out.OldDevices == nil {
		out.OldDevices = []KeyExchangeDevice{}
	}
	return &out, nil
}
