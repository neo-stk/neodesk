package recordings

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/guestaccess"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// Guest link sessions are recorded too (A297). A guest has no console
// account: the guest link's token (the cookie the viewer page set, or the
// query) says which devices it reaches. The rule is the device's; "on
// request" counts as off unless the link's maker asked for its sessions to
// be recorded (the link's "record"). The recording is listed under the
// link and the account that made it.
//
// Starting a guest recording answers an upload token: it lets that one
// recording take its pieces and its end while it records, and nothing
// else. It reads no recording, writes to no other one, and is useless once
// the recording ended (by the viewer or the sweep).

// guestGrant is the guest link of a request for a device it reaches; ok
// false when it answered already.
func (h *handlers) guestGrant(w http.ResponseWriter, r *http.Request, deviceID string) (*guestaccess.Grant, bool) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_device_missing", nil), "recording_device_missing")
		return nil, false
	}
	if h.d.GuestAccess == nil {
		kit.FailCode(w, r, http.StatusUnauthorized, kit.T(r, "api_errors.guest_access_link_required", nil), "guest_link_required")
		return nil, false
	}
	grant, err := h.d.GuestAccess.AttachGrant(r.Context(), r, deviceID)
	if err != nil || grant == nil || !guestaccess.PeerAllowed(grant.Data, deviceID) {
		kit.FailCode(w, r, http.StatusUnauthorized, kit.T(r, "api_errors.guest_access_link_device_required", nil), "guest_link_required")
		return nil, false
	}
	return grant, true
}

// guestRule is the rule of a guest link's session: always stays always,
// on request is off unless the link asks for recording, off stays off.
func (h *handlers) guestRule(ctx context.Context, t *target, grant *guestaccess.Grant) (recordings.Resolved, bool, error) {
	res, forbids, err := h.ruleFor(ctx, t)
	if err != nil {
		return res, forbids, err
	}
	if res.Mode == recordings.ModeOnRequest {
		if goapi.Truthy(goapi.Dig(grant.Data, "record")) {
			res.Mode, res.Source = recordings.ModeAlways, "guest_link"
		} else {
			res.Mode, res.Source = recordings.ModeOff, "guest_link"
		}
	}
	return res, forbids, nil
}

// guestRuleRoute answers GET /api/recordings/guest/rule?device_id= for a
// guest link's viewer.
func (h *handlers) guestRuleRoute(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("device_id")
	grant, ok := h.guestGrant(w, r, id)
	if !ok {
		return
	}
	ctx := r.Context()
	t, ok := h.guestTarget(w, r, strings.TrimSpace(id))
	if !ok {
		return
	}
	res, forbids, err := h.guestRule(ctx, t, grant)
	if err != nil {
		h.unread(w, r, t.id, err)
		return
	}
	answer := answerOf(t.id, res, forbids)
	if answer.Watermark {
		answer.GuestName, _ = goapi.Dig(grant.Data, "label").(string)
	}
	kit.OK(w, r, answer)
}

// guestStart answers POST /api/recordings/guest {device_id, kind, format?,
// mime?}: the recording of a guest link's session, with its upload token.
// Only a session the rule records may start one (409 recording_off
// otherwise); a recording that can't start is refused as for accounts.
func (h *handlers) guestStart(w http.ResponseWriter, r *http.Request) {
	var body startBody
	if err := kit.Bind(r, &body); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_kind", nil), "recording_bad_kind")
		return
	}
	format, ok := formatOf(body.Kind, body.Format)
	if !recordings.ValidKind(body.Kind) || !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_kind", nil), "recording_bad_kind")
		return
	}
	grant, ok := h.guestGrant(w, r, body.DeviceID)
	if !ok {
		return
	}
	ctx := r.Context()
	id := strings.TrimSpace(body.DeviceID)
	t, ok := h.guestTarget(w, r, id)
	if !ok {
		return
	}
	res, _, err := h.guestRule(ctx, t, grant)
	if err != nil {
		h.unread(w, r, t.id, err)
		return
	}
	if res.Mode != recordings.ModeAlways {
		h.refuse(w, r, recordings.ErrOff)
		return
	}
	linkID, _ := goapi.Dig(grant.Data, "id").(string)
	maker, _ := goapi.Dig(grant.Data, "created_by").(string)
	var userID *int64
	if n, isNumber := goapi.Dig(grant.Data, "created_by_id").(float64); isNumber && n > 0 {
		v := int64(n)
		userID = &v
	}
	token, hash := recordings.NewUploadToken()
	mimeType := body.Mime
	if len(mimeType) > 100 {
		mimeType = ""
	}
	rec, err := h.rec.Begin(ctx, recordings.Start{
		DeviceID:        t.id,
		DeviceName:      t.name,
		OrgID:           t.org,
		SessionID:       h.browserSessionOf(ctx, t.id),
		Kind:            body.Kind,
		Source:          "guest",
		Format:          format,
		Mime:            mimeType,
		UserID:          userID,
		Username:        maker,
		Mode:            res.Mode,
		GuestLink:       linkID,
		UploadTokenHash: hash,
	})
	if err != nil {
		if ref := recordings.IsRefusal(err); ref != nil {
			_ = h.d.Audit.ForDevice(t.id).Write(ctx, 0, "recording_unavailable", fmt.Sprintf("Guest session to device %s through link %s not started: it must be recorded and the recording can't start (%s)", t.id, linkID, ref.Code), kit.ClientIP(r))
		}
		h.refuse(w, r, err)
		return
	}
	_ = h.d.Audit.ForDevice(t.id).Write(ctx, 0, "recording_started", fmt.Sprintf("Recording %s of device %s started (guest link %s)", rec.ID, t.id, linkID), kit.ClientIP(r))
	kit.OK(w, r, map[string]any{"recording": rec, "mode": res.Mode, "piece_max_bytes": recordings.MaxPiece, "upload_token": token})
}
