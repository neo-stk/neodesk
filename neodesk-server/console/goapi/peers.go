package goapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// Peers and their tags.

// GetAllPeers calls GET /api/peers, with include_deleted=true when asked,
// and returns the peers normalised (normalisePeer). Every failure gives an
// empty list.
func (c *Client) GetAllPeers(ctx context.Context, includeDeleted bool) []*Object {
	peers, _ := c.listPeers(ctx, includeDeleted)
	return peers
}

// listPeers is GetAllPeers with the failure as an error.
func (c *Client) listPeers(ctx context.Context, includeDeleted bool) ([]*Object, error) {
	path := "/peers"
	if includeDeleted {
		path += "?include_deleted=true"
	}
	data, e := c.data(ctx, http.MethodGet, path)
	var peers []any
	if e == nil {
		peers, e = listOf(data, "peers")
	}
	if e != nil {
		logging.Logf("goapi", "getAllPeers error: %s", e.Message)
		return []*Object{}, e
	}
	return normalisePeers(peers, c.now()), nil
}

// GetPeerIncludingDeleted returns the peer like GetPeer, and looks for it
// among the deleted ones (GET /api/peers?include_deleted=true) when that
// finds nothing. Nil when there is none.
func (c *Client) GetPeerIncludingDeleted(ctx context.Context, id string) *Object {
	if active := c.GetPeer(ctx, id); active != nil {
		return active
	}
	for _, p := range c.GetAllPeers(ctx, true) {
		if p != nil && p.Get("id") == id {
			return p
		}
	}
	return nil
}

// GetPeer calls GET /api/peers/{id} and returns the peer normalised. Every
// failure gives nil: a missing peer, a timeout and an error look the same.
func (c *Client) GetPeer(ctx context.Context, id string) *Object {
	data, e := c.data(ctx, http.MethodGet, "/peers/"+seg(id))
	if e != nil {
		return nil
	}
	return normalisePeer(data, c.now())
}

// DeleteOptions are the switches of DeletePeer.
type DeleteOptions struct {
	Revoke  bool
	Cascade bool
	Hard    bool
	// CascadeOnly, when not nil, names the linked peers the cascade may
	// delete; the API server keeps any other linked peer. nil lets the
	// cascade delete every linked peer.
	CascadeOnly []string
}

// DeletePeer calls DELETE /api/peers/{id} with revoke=true, cascade=true
// and hard=true for the options that are set, and cascade_only with the
// ids of CascadeOnly for a cascade that names them. W or F2.
func (c *Client) DeletePeer(ctx context.Context, id string, opts DeleteOptions) *Object {
	var flags []string
	if opts.Revoke {
		flags = append(flags, "revoke=true")
	}
	if opts.Cascade {
		flags = append(flags, "cascade=true")
		if opts.CascadeOnly != nil {
			flags = append(flags, "cascade_only="+url.QueryEscape(strings.Join(opts.CascadeOnly, ",")))
		}
	}
	if opts.Hard {
		flags = append(flags, "hard=true")
	}
	path := "/peers/" + seg(id)
	if len(flags) > 0 {
		path += "?" + strings.Join(flags, "&")
	}
	return c.wrapped(ctx, f2, http.MethodDelete, path)
}

// BanPeer calls POST /api/peers/{id}/ban with {reason}. W or F2.
func (c *Client) BanPeer(ctx context.Context, id, reason string) *Object {
	return c.wrapped(ctx, f2, http.MethodPost, "/peers/"+seg(id)+"/ban", Body(NewObject("reason", reason)))
}

// UnbanPeer calls POST /api/peers/{id}/unban. W or F2.
func (c *Client) UnbanPeer(ctx context.Context, id string) *Object {
	return c.wrapped(ctx, f2, http.MethodPost, "/peers/"+seg(id)+"/unban")
}

// RestorePeer calls POST /api/peers/{id}/restore. W or F2.
func (c *Client) RestorePeer(ctx context.Context, id string) *Object {
	return c.wrapped(ctx, f2, http.MethodPost, "/peers/"+seg(id)+"/restore")
}

// ChangePeerID calls POST /api/peers/{oldID}/change-id with {new_id}, and with
// allow_former_id when allowFormer is set so the server hands on an ID another
// device had. On success it returns W. On failure it keeps the server's whole
// error body, not just the message, so the console sees code "former_id" and
// given_up_at and can ask the operator to confirm before it hands the ID on.
func (c *Client) ChangePeerID(ctx context.Context, oldID, newID string, allowFormer bool) *Object {
	body := NewObject("new_id", newID)
	if allowFormer {
		body.Set("allow_former_id", true)
	}
	data, e := c.data(ctx, http.MethodPost, "/peers/"+seg(oldID)+"/change-id", Body(body))
	if e != nil {
		if e.Response != nil {
			if raw := e.Response.Data(); Truthy(raw) {
				if o, ok := raw.(*Object); ok && o != nil && o.Has("error") {
					out := NewObject("success", false, "error", o.Get("error"))
					if o.Has("code") {
						out.Set("code", o.Get("code"))
					}
					if o.Has("given_up_at") {
						out.Set("given_up_at", o.Get("given_up_at"))
					}
					return out
				}
			}
		}
		return NewObject("success", false, "error", e.Message)
	}
	return wrap(data)
}

// ReleaseFormerID calls POST /api/peers/{id}/release-former-id: an
// administrator frees an ID that another device had, so any device may take it
// again. W or F2.
func (c *Client) ReleaseFormerID(ctx context.Context, id string) *Object {
	data, e := c.data(ctx, http.MethodPost, "/peers/"+seg(id)+"/release-former-id")
	if e != nil {
		out := fail(f2, e)
		// The ID is not one another device had: let the console answer 404.
		if e.Status() == http.StatusNotFound {
			out.Set("code", "not_former")
		}
		return out
	}
	return wrap(data)
}

// UpdatePeer calls PATCH /api/peers/{id} with fields as the body. The API
// server reads note, user, tags (as text) and display_name. W or F2.
func (c *Client) UpdatePeer(ctx context.Context, id string, fields any) *Object {
	return c.wrapped(ctx, f2, http.MethodPatch, "/peers/"+seg(id), Body(fields))
}

// GetLinkedPeers calls GET /api/peers/{id}/linked. W, or {success:false,
// error, linked:[], total:0}.
func (c *Client) GetLinkedPeers(ctx context.Context, id string) *Object {
	data, e := c.data(ctx, http.MethodGet, "/peers/"+seg(id)+"/linked")
	if e != nil {
		return NewObject("success", false, "error", e.Message, "linked", []any{}, "total", float64(0))
	}
	return wrap(data)
}

// SetPeerTags calls PUT /api/peers/{id}/tags with {tags: [...]}. Tags given
// as one text are split at commas; anything that is neither a list nor a
// text sends an empty list. W or F2.
func (c *Client) SetPeerTags(ctx context.Context, id string, tags any) *Object {
	var payload any = []any{}
	switch t := tags.(type) {
	case []any:
		payload = t
	case []string:
		list := anylist.Of(t)
		payload = list
	case string:
		list := []any{}
		for _, part := range strings.Split(t, ",") {
			if part = httpx.TrimJS(part); part != "" {
				list = append(list, part)
			}
		}
		payload = list
	}
	return c.wrapped(ctx, f2, http.MethodPut, "/peers/"+seg(id)+"/tags", Body(NewObject("tags", payload)))
}
