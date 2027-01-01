package goapi

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

// The panel grouping of the API server (/api/panel/...): device groups and
// the group of a device. The API server writes these; the console's device
// group routes send their writes here. opts carry As with the operator's
// identity while the panel trust bridge is on.

// SavePanelDeviceGroup calls POST /api/panel/device-groups with payload:
// a group without guid is created, one with a guid changed. W or F4.
func (c *Client) SavePanelDeviceGroup(ctx context.Context, payload any, opts ...CallOption) *Object {
	return c.wrapped(ctx, f4, http.MethodPost, "/panel/device-groups", append([]CallOption{Body(payload)}, opts...)...)
}

// DeletePanelDeviceGroup calls DELETE /api/panel/device-groups/{guid}. W or
// F4; a guid with other characters than letters, digits and . _ : @ % + -
// gives "Invalid guid" without a call.
func (c *Client) DeletePanelDeviceGroup(ctx context.Context, guid string, opts ...CallOption) *Object {
	safe, e := safeID(guid, "guid")
	if e != nil {
		return fail(f4, e)
	}
	return c.wrapped(ctx, f4, http.MethodDelete, "/panel/device-groups/"+seg(safe), opts...)
}

// SetPanelDeviceGroup calls PUT /api/panel/devices/{id}/device-group with
// {guid, groups}: the device becomes a member of the manual group guid
// ("" for none) and leaves the other groups of groups, in one transaction.
// W or F4; an id with other characters than letters, digits and
// . _ : @ % + - gives "Invalid device id" without a call.
func (c *Client) SetPanelDeviceGroup(ctx context.Context, deviceID, guid string, groups []string, opts ...CallOption) *Object {
	safe, e := safeID(deviceID, "device id")
	if e != nil {
		return fail(f4, e)
	}
	body := Body(NewObject("guid", guid, "groups", anylist.Of(groups)))
	return c.wrapped(ctx, f4, http.MethodPut, "/panel/devices/"+seg(safe)+"/device-group", append([]CallOption{body}, opts...)...)
}
