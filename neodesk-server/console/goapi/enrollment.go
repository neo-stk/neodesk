package goapi

import (
	"context"
	"fmt"
	"net/http"
)

// Enrollment: the mode and the devices that wait for approval.

// GetEnrollmentMode calls GET /api/enrollment/mode. W or F3.
func (c *Client) GetEnrollmentMode(ctx context.Context) *Object {
	return c.wrapped(ctx, f3, http.MethodGet, "/enrollment/mode")
}

// EnrollmentMode is the server's enrollment mode: open, managed or locked. An
// error says that it can't be told.
func (c *Client) EnrollmentMode(ctx context.Context) (string, error) {
	mode, _, err := c.EnrollmentModeSource(ctx)
	return mode, err
}

// EnrollmentModeSource is EnrollmentMode with where the mode comes from
// (config.EnrollmentSourceDatabase and its siblings).
func (c *Client) EnrollmentModeSource(ctx context.Context) (mode, source string, err error) {
	res := c.GetEnrollmentMode(ctx)
	mode, _ = Dig(res, "data", "mode").(string)
	if !Truthy(res.Get("success")) || res.Has("status") || mode == "" {
		return "", "", fmt.Errorf("read the enrollment mode: %v", res.Get("error"))
	}
	source, _ = Dig(res, "data", "source").(string)
	return mode, source, nil
}

// SetEnrollmentMode calls PUT /api/enrollment/mode with {mode}. W or F3.
func (c *Client) SetEnrollmentMode(ctx context.Context, mode any) *Object {
	return c.wrapped(ctx, f3, http.MethodPut, "/enrollment/mode", Body(NewObject("mode", mode)))
}

// GetEnrollmentPending calls GET /api/enrollment/pending. It returns
// {success:true, data: <devices>, count}, or {success:false, error,
// data:[], count:0}.
func (c *Client) GetEnrollmentPending(ctx context.Context) *Object {
	return c.enrollmentList(ctx, "/enrollment/pending")
}

// GetEnrollmentHistory calls GET /api/enrollment/history, with status
// ("approved" or "rejected") when one is given. Same shapes as
// GetEnrollmentPending.
func (c *Client) GetEnrollmentHistory(ctx context.Context, status any) *Object {
	var opts []CallOption
	if Truthy(status) {
		opts = append(opts, Query("status", status))
	}
	return c.enrollmentList(ctx, "/enrollment/history", opts...)
}

func (c *Client) enrollmentList(ctx context.Context, path string, opts ...CallOption) *Object {
	data, e := c.data(ctx, http.MethodGet, path, opts...)
	var devices, count any
	if e == nil {
		devices, e = propOf(data, "devices")
	}
	if e == nil {
		count, e = propOf(data, "count")
	}
	if e != nil {
		return NewObject("success", false, "error", e.Message, "data", []any{}, "count", float64(0))
	}
	return NewObject("success", true, "data", Or(devices, []any{}), "count", Or(count, float64(0)))
}

// ApproveEnrollment calls POST /api/enrollment/approve/{deviceID} with
// {display_name, sync_mode, tags}; sync_mode is "standard" when empty. W or
// F1.
func (c *Client) ApproveEnrollment(ctx context.Context, deviceID string, displayName, syncMode, tags any) *Object {
	return c.ApproveEnrollmentWith(ctx, deviceID, displayName, syncMode, tags, "", false)
}

// ApproveEnrollmentWith approves the key of the computer's background service
// along with it: the one with the fingerprint serviceKey, none for "".
func (c *Client) ApproveEnrollmentWith(ctx context.Context, deviceID string, displayName, syncMode, tags any, serviceKey string, allowFormer bool) *Object {
	body := NewObject(
		"display_name", Or(displayName, ""),
		"sync_mode", Or(syncMode, "standard"),
		"tags", Or(tags, ""),
	)
	if serviceKey != "" {
		body.Set("service_key", serviceKey)
	}
	if allowFormer {
		// Hand on an ID another device had; the console sets this only for an
		// account that may, so the API answers 409 former_id otherwise.
		body.Set("allow_former_id", true)
	}
	// Keep the whole error body on failure, not just the message, so the console
	// sees code "former_id" and decides on the signed-in account.
	data, e := c.data(ctx, http.MethodPost, "/enrollment/approve/"+seg(deviceID), Body(body))
	if e != nil {
		if e.Response != nil {
			if raw := e.Response.Data(); Truthy(raw) {
				if o, ok := raw.(*Object); ok && o != nil && o.Has("code") {
					out := NewObject("success", false, "error", o.Get("error"))
					out.Set("code", o.Get("code"))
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

// RejectEnrollment calls POST /api/enrollment/reject/{deviceID} with {ban}.
// W or F1.
func (c *Client) RejectEnrollment(ctx context.Context, deviceID string, ban bool) *Object {
	return c.wrapped(ctx, f1, http.MethodPost, "/enrollment/reject/"+seg(deviceID), Body(NewObject("ban", ban)))
}

// ClearEnrollmentRejection calls POST
// /api/enrollment/clear-rejection/{deviceID}. W or F1.
func (c *Client) ClearEnrollmentRejection(ctx context.Context, deviceID string) *Object {
	return c.wrapped(ctx, f1, http.MethodPost, "/enrollment/clear-rejection/"+seg(deviceID))
}

// ClearRejectionOfWaiting is ClearEnrollmentRejection, but fails for a device
// the console had before the rejection.
func (c *Client) ClearRejectionOfWaiting(ctx context.Context, deviceID string) *Object {
	return c.wrapped(ctx, f1, http.MethodPost, "/enrollment/clear-rejection/"+seg(deviceID), Query("waiting_only", "true"))
}
