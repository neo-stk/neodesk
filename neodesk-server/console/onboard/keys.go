package onboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

// ErrNoKeyRequest is a device without a new key that waits for approval.
var ErrNoKeyRequest = errors.New("no_key_request")

// The refusals of a decision about the key of a Mac's background service.
var (
	// ErrNoServiceKey is a device without such a key.
	ErrNoServiceKey = errors.New("no_service_key")
	// ErrServiceKeyChanged is another key than the one that was shown.
	ErrServiceKeyChanged = errors.New("service_key_changed")
)

// ServiceKey is a waiting key of a Mac's background service.
type ServiceKey struct {
	DeviceID    string `json:"device_id"`
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name"`
	Model       string `json:"model"`
	Serial      string `json:"serial"`
	System      string `json:"system"`
	IP          string `json:"ip"`
	RequestedAt string `json:"requested_at"`
	// Changed says that it took the place of another key that waited,
	// Replaces that another key of the device is approved
	Changed  bool `json:"changed"`
	Replaces bool `json:"replaces"`
}

// ServiceKeys are the waiting ones.
func (c *Codes) ServiceKeys(ctx context.Context) ([]ServiceKey, error) {
	resp, err := c.api.Request(ctx, http.MethodGet, "/onboard/service-keys", goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return nil, err
	}
	var out struct {
		Success bool         `json:"success"`
		Keys    []ServiceKey `json:"keys"`
	}
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK || !out.Success {
		return nil, errors.New("read the services' keys: the API server answered " + http.StatusText(resp.Status))
	}
	return out.Keys, nil
}

// DecideServiceKey approves, refuses or withdraws ("approve", "refuse",
// "withdraw") the key with this fingerprint. actor is who did, for the audit
// log.
func (c *Codes) DecideServiceKey(ctx context.Context, deviceID, verb, fingerprint, actor string) error {
	status, out, err := c.call(ctx, http.MethodPost, "/onboard/devices/"+url.PathEscape(deviceID)+"/service-key/"+verb,
		map[string]any{"fingerprint": fingerprint, "actor": actor})
	if err != nil {
		return err
	}
	for _, known := range []error{ErrNoServiceKey, ErrServiceKeyChanged} {
		if out.Error == known.Error() {
			return known
		}
	}
	if status != http.StatusOK || !out.Success {
		return failure(verb+" the service's key", status, out)
	}
	return nil
}

// ApproveKey makes the device's new key its key: the computer can rejoin,
// and its old tokens and sessions end. serviceKey is the fingerprint of its
// background service's key that is approved with it, "" for none. actor is who
// approved it, for the audit log.
func (c *Codes) ApproveKey(ctx context.Context, deviceID, serviceKey, actor string) error {
	status, out, err := c.call(ctx, http.MethodPost, "/onboard/devices/"+url.PathEscape(deviceID)+"/key-request/approve", map[string]any{"actor": actor, "service_key": serviceKey})
	if err != nil {
		return err
	}
	if status == http.StatusNotFound && out.Error == ErrNoKeyRequest.Error() {
		return ErrNoKeyRequest
	}
	if out.Error == ErrServiceKeyChanged.Error() {
		return ErrServiceKeyChanged
	}
	if status != http.StatusOK || !out.Success {
		return failure("approve key", status, out)
	}
	return nil
}

// HasKeyRequest reports whether the device brought a new key that waits
// for an administrator.
func (c *Codes) HasKeyRequest(ctx context.Context, deviceID string) (bool, error) {
	resp, err := c.api.Request(ctx, http.MethodGet, "/onboard/devices/"+url.PathEscape(deviceID)+"/key-request",
		goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return false, err
	}
	var out struct {
		Success bool            `json:"success"`
		Request json.RawMessage `json:"request"`
	}
	if err := resp.Decode(&out); err != nil {
		return false, err
	}
	if resp.Status != http.StatusOK || !out.Success {
		return false, errors.New("read key request: the API server answered " + http.StatusText(resp.Status))
	}
	return len(out.Request) > 0 && string(out.Request) != "null", nil
}
