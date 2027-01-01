package recordings

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// deviceRule answers GET /api/nd/recording-rule for the device of the
// token: whether its sessions are recorded. The NeoDesk app records the
// sessions of a computer whose rule is "always" itself, uploads them with
// POST /api/record, and refuses a session it can't record. 503 means that the
// server can't tell now: every app keeps the rule it has then.
func (h *handlers) deviceRule(w http.ResponseWriter, r *http.Request) {
	device := kit.Device(r)
	if device == nil {
		kit.JSON(w, r, http.StatusUnauthorized, clientError{Error: "Bearer access token required"})
		return
	}
	ctx := r.Context()
	t, res, forbids, err := h.computerRule(ctx, device.DeviceID)
	if err != nil {
		h.log.Error("Recording rule of", device.DeviceID, "not read:", err.Error())
		w.Header().Set("Retry-After", "30")
		httpx.WriteJSON(w, r, http.StatusServiceUnavailable, clientError{Error: "The server could not read the recording rule.", Code: "recording_failed"})
		return
	}
	answer := deviceAnswer{ruleAnswer: answerOf(t.id, res, forbids), CanRecord: true}
	if h.d.SealsRuleReads != nil && h.d.SealsRuleReads() {
		answer.TakesSealed, answer.SealedPiece = true, limits.SealedPiece
	}
	if answer.MayRecord {
		if err := h.rec.Ready(ctx, t.id); err != nil {
			answer.CanRecord = false
			if ref := recordings.IsRefusal(err); ref != nil {
				answer.Reason, answer.ReasonText = ref.Code, ref.English
			} else {
				answer.Reason, answer.ReasonText = "recording_failed", "The server could not check the recording storage."
			}
		}
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// deviceAnswer is the rule as the NeoDesk app reads it, with whether a
// recording could start now: under "always" the app refuses a session
// when can_record is false, with reason_text as the message.
type deviceAnswer struct {
	ruleAnswer
	CanRecord  bool   `json:"can_record"`
	Reason     string `json:"reason,omitempty"`
	ReasonText string `json:"reason_text,omitempty"`
	// TakesSealed says that POST /api/record takes a piece in an envelope
	// (docs/hybrid-encryption.md, Recordings), of SealedPiece bytes at most.
	// The app counts it only from a signed or sealed answer.
	TakesSealed bool  `json:"takes_sealed_recordings,omitempty"`
	SealedPiece int64 `json:"sealed_piece_max_bytes,omitempty"`
}

// clientError is what the RustDesk record upload reads: any answer with
// "error" stops the upload, and the recording stays on the computer.
type clientError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
	// Size is how much of the file the server has, with
	// recording_piece_order: the app goes on from there.
	Size *int64 `json:"size_bytes,omitempty"`
}

// uploadDevice is RequireDeviceToken for an upload. One that came sealed has
// shown its token already (sealedUpload in package console) and is not looked
// up again: a lookup that fails now would be a sealed refusal, which ends the
// upload.
func (h *handlers) uploadDevice(next http.Handler) http.Handler {
	guarded := h.d.RequireDeviceToken(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kit.Device(r) != nil {
			next.ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// clientFile is a file name the app may upload under: a base name of
// letters, digits, "_", "-" and ".", ending in .webm or .mp4.
func clientFile(name string) (string, bool) {
	if name == "" || len(name) > 200 || path.Base(name) != name {
		return "", false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return "", false
		}
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".webm":
		return "webm", true
	case ".mp4":
		return "mp4", true
	}
	return "", false
}

func (h *handlers) clientRefuse(w http.ResponseWriter, r *http.Request, err error) {
	if ref := recordings.IsRefusal(err); ref != nil {
		if ref.Status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "30")
		}
		httpx.WriteJSON(w, r, ref.Status, clientError{Error: ref.English, Code: ref.Code})
		return
	}
	h.log.Error("Recording upload error:", err.Error())
	status := http.StatusServiceUnavailable
	if errors.Is(err, recordings.ErrWrongKey) {
		status = http.StatusInternalServerError // no later try finds another key
	} else {
		w.Header().Set("Retry-After", "30")
	}
	httpx.WriteJSON(w, r, status, clientError{Error: "The server could not store the recording.", Code: "recording_failed"})
}

// webRemotePeer is the peer id the console's browser viewer connects
// with (peer_connection_sessions.peer_id).
const webRemotePeer = "panel-web-remote"

// clientUpload answers POST /api/record?type=&file=, the record upload
// of the RustDesk client, with the device's token: the NeoDesk app on a
// computer uploads the recording it makes of a session there.
//
//	type=new&file=<name>                        a new recording
//	type=part&file=&offset=&length= <bytes>     the next bytes of the file; none, at its end, say that the session goes on
//	type=tail&file=&offset=0&length= <bytes>    the file's rewritten header; the recording ends
//	type=remove&file=                           the app dropped the file (too short); a recording with something in it stays
//	type=unrecorded                             a session ran unrecorded: the computer doesn't allow recording
//
// Every answer is JSON; a refusal has "error", which stops the app's
// upload. Recording off for the device refuses "new" with
// recording_off.
func (h *handlers) clientUpload(w http.ResponseWriter, r *http.Request) {
	device := kit.Device(r)
	if device == nil {
		httpx.WriteJSON(w, r, http.StatusUnauthorized, clientError{Error: "Bearer access token required"})
		return
	}
	if h.d.TakesRecordingUpload != nil {
		takes, err := h.d.TakesRecordingUpload(r, device.DeviceID)
		if err == nil && !takes {
			h.noteNotSealed(r, device.DeviceID)
			err = recordings.ErrNotSealed
		}
		if err != nil {
			h.clientRefuse(w, r, err)
			return
		}
	}
	q := r.URL.Query()
	if q.Get("type") == "unrecorded" {
		h.clientUnrecorded(w, r, device.DeviceID)
		return
	}
	if q.Get("type") == "refused" {
		h.clientRefused(w, r, device.DeviceID)
		return
	}
	format, ok := clientFile(q.Get("file"))
	if !ok {
		httpx.WriteJSON(w, r, http.StatusBadRequest, clientError{Error: "file must be the name of a .webm or .mp4 recording", Code: "recording_bad_file"})
		return
	}
	file := q.Get("file")
	ctx := r.Context()
	switch q.Get("type") {
	case "new":
		t, res, _, err := h.computerRule(ctx, device.DeviceID)
		if err != nil {
			h.clientRefuse(w, r, err)
			return
		}
		if res.Mode == recordings.ModeOff {
			h.clientRefuse(w, r, recordings.ErrOff)
			return
		}
		// "new" sent again after a lost answer: nothing came of the file yet
		if rec, err := h.rec.ByClientFile(ctx, device.DeviceID, file); err == nil && rec.State == recordings.StateRecording && rec.Size == 0 {
			httpx.WriteJSON(w, r, http.StatusOK, map[string]any{"id": rec.ID})
			return
		}
		session := h.sessionOf(ctx, t.id)
		username := ""
		if session != nil {
			var name, from sql.NullString
			if err := h.d.Store.QueryRow(ctx, `SELECT username, peer_id FROM peer_connection_sessions WHERE id = ?`, *session).Scan(&name, &from); err == nil {
				username = name.String
			}
			// A session from the console's browser viewer names the viewer
			// ("web_remote"); the person is the one its browser recording
			// names (#664)
			if from.String == webRemotePeer {
				var person sql.NullString
				if err := h.d.Store.QueryRow(ctx, `SELECT username FROM recording_recordings WHERE device_id = ? AND source = 'browser' AND state = ? ORDER BY started_ms DESC LIMIT 1`,
					t.id, recordings.StateRecording).Scan(&person); err == nil && person.String != "" {
					username = person.String
				}
			}
		}
		rec, err := h.rec.Begin(ctx, recordings.Start{
			DeviceID:   t.id,
			DeviceName: t.name,
			OrgID:      t.org,
			SessionID:  session,
			Kind:       recordings.KindClient,
			Source:     "client",
			Format:     format,
			Username:   username,
			Mode:       res.Mode,
			ClientFile: file,
		})
		if err != nil {
			if ref := recordings.IsRefusal(err); ref != nil && res.Mode == recordings.ModeAlways {
				_ = h.d.Audit.ForDevice(t.id).Write(ctx, 0, "recording_unavailable", fmt.Sprintf("Device %s can't upload the recording of a session: %s", t.id, ref.Code), kit.ClientIP(r))
			}
			h.clientRefuse(w, r, err)
			return
		}
		_ = h.d.Audit.ForDevice(t.id).Write(ctx, 0, "recording_started", fmt.Sprintf("Recording %s of device %s started (client)", rec.ID, t.id), kit.ClientIP(r))
		httpx.WriteJSON(w, r, http.StatusOK, map[string]any{"id": rec.ID})
	case "part", "tail":
		rec, err := h.rec.ByClientFile(ctx, device.DeviceID, file)
		if err != nil {
			h.clientRefuse(w, r, err)
			return
		}
		offset, err1 := strconv.ParseInt(q.Get("offset"), 10, 64)
		length, err2 := strconv.ParseInt(q.Get("length"), 10, 64)
		if err1 != nil || err2 != nil || offset < 0 || length < 0 {
			httpx.WriteJSON(w, r, http.StatusBadRequest, clientError{Error: "offset and length must be numbers", Code: "recording_bad_piece"})
			return
		}
		limit := int64(recordings.MaxPiece)
		if q.Get("type") == "tail" {
			limit = recordings.MaxHead
		}
		// The room for uploads in memory; one that came through the client
		// API port has it already
		_, done, ok := h.d.Limits.Uploads.Hold(r, kit.ClientIP(r), device.DeviceID, limit)
		if !ok {
			w.Header().Set("Connection", "close")
			limits.RefuseBusy(w, r)
			return
		}
		defer done()
		data, err := httpx.ReadHeld(r.Body, r.ContentLength, limit+1)
		if err != nil || int64(len(data)) > limit {
			h.clientRefuse(w, r, recordings.ErrPieceSize)
			return
		}
		if int64(len(data)) != length {
			httpx.WriteJSON(w, r, http.StatusBadRequest, clientError{Error: "the body doesn't have the length the request names", Code: "recording_bad_piece"})
			return
		}
		if q.Get("type") == "part" {
			now, err := h.rec.AddPiece(ctx, rec, offset, data, 0)
			if errors.Is(err, recordings.ErrPieceOrder) {
				if now, err = h.rec.Get(ctx, rec.ID); err == nil {
					ref := recordings.ErrPieceOrder
					httpx.WriteJSON(w, r, ref.Status, clientError{Error: ref.English, Code: ref.Code, Size: &now.Size})
					return
				}
			}
			if err != nil {
				h.clientRefuse(w, r, err)
				return
			}
			if rec.State != recordings.StateRecording && now.State == recordings.StateRecording {
				_ = h.d.Audit.ForDevice(rec.DeviceID).Write(ctx, 0, "recording_started", fmt.Sprintf("Recording %s of device %s goes on: the computer sent more (client)", rec.ID, rec.DeviceID), kit.ClientIP(r))
			}
			httpx.WriteJSON(w, r, http.StatusOK, map[string]any{})
			return
		}
		if offset != 0 {
			httpx.WriteJSON(w, r, http.StatusBadRequest, clientError{Error: "the tail starts at offset 0", Code: "recording_bad_piece"})
			return
		}
		if err := h.rec.SetHead(ctx, rec, data, int64(len(data))); err != nil {
			h.clientRefuse(w, r, err)
			return
		}
		if _, err := h.rec.Finish(ctx, rec, recordings.StateFinished, "closed", 0); err != nil {
			h.clientRefuse(w, r, err)
			return
		}
		httpx.WriteJSON(w, r, http.StatusOK, map[string]any{})
	case "remove":
		// The app drops the file of a session that was too short, and has
		// sent nothing of it then. A recording with something in it and one
		// under a legal hold stay, with the same answer
		rec, err := h.rec.ByClientFile(ctx, device.DeviceID, file)
		if err == nil {
			var gone bool
			if gone, err = h.rec.DeleteEmpty(ctx, rec); err == nil && gone {
				_ = h.d.Audit.ForDevice(rec.DeviceID).Write(ctx, 0, "recording_deleted", fmt.Sprintf("Recording %s of device %s deleted: the computer sent nothing", rec.ID, rec.DeviceID), kit.ClientIP(r))
			}
			if err == nil && !gone || errors.Is(err, recordings.ErrHeld) {
				h.log.Warn("Recording", rec.ID, "of device", rec.DeviceID, "stays: the computer asked to remove it")
				err = nil
			}
		}
		if err != nil && !errors.Is(err, recordings.ErrNotFound) {
			h.clientRefuse(w, r, err)
			return
		}
		httpx.WriteJSON(w, r, http.StatusOK, map[string]any{})
	default:
		httpx.WriteJSON(w, r, http.StatusBadRequest, clientError{Error: "type must be new, part, tail, remove, unrecorded or refused", Code: "recording_bad_type"})
	}
}

// noteNotSealed writes to the audit log that an upload of the computer was
// refused because it wasn't sealed, and what ends that, once an hour.
func (h *handlers) noteNotSealed(r *http.Request, deviceID string) {
	now := time.Now()
	h.mu.Lock()
	last, noted := h.unsealed[deviceID]
	fresh := !noted || now.Sub(last) >= time.Hour
	if fresh {
		h.unsealed[deviceID] = now
	}
	h.mu.Unlock()
	if fresh {
		_ = h.d.Audit.ForDevice(deviceID).Write(r.Context(), 0, "recording_unavailable",
			fmt.Sprintf("Recording upload of device %s refused: the computer seals its recordings and this upload isn't sealed (%s). If an older app was installed there and this stays, install the current one again; to keep the older one, leave the current one online for two minutes before going back", deviceID, recordings.ErrNotSealed.Code), kit.ClientIP(r))
	}
}

// clientRefused answers POST /api/record?type=refused: the NeoDesk app
// refused a session because the rule says "always" and its recording
// can't start (the rule's can_record was false). The browser's refusal
// writes "recording_unavailable", the app's did not (#672); this writes
// it with the reason the server sees now, or the code the app names
// (reason=, from reason in its rule answer) when the storage works again.
// A device whose rule isn't "always" gets 200 and no entry. When the rule
// can't be read, the entry is written: the app had it when it refused.
func (h *handlers) clientRefused(w http.ResponseWriter, r *http.Request, deviceID string) {
	ctx := r.Context()
	_, res, _, err := h.computerRule(ctx, deviceID)
	if err != nil {
		h.log.Warn("Refused session of device "+deviceID+": its recording rule could not be read:", err.Error())
	} else if res.Mode != recordings.ModeAlways {
		httpx.WriteJSON(w, r, http.StatusOK, map[string]any{})
		return
	}
	code := "recording_failed"
	if ref := recordings.IsRefusal(h.rec.Ready(ctx, deviceID)); ref != nil {
		code = ref.Code
	} else if given := r.URL.Query().Get("reason"); refusalCode(given) {
		code = given
	}
	_ = h.d.Audit.ForDevice(deviceID).Write(ctx, 0, "recording_unavailable",
		fmt.Sprintf("Session to device %s refused on the computer: it must be recorded and the recording can't start (%s)", deviceID, code), kit.ClientIP(r))
	httpx.WriteJSON(w, r, http.StatusOK, map[string]any{})
}

// refusalCode reports whether s looks like a refusal code
// (recording_storage_full): recording_ and lower-case letters or _.
func refusalCode(s string) bool {
	if !strings.HasPrefix(s, "recording_") || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c == '_') {
			return false
		}
	}
	return true
}

// clientUnrecorded answers POST /api/record?type=unrecorded: the NeoDesk
// app ran a session without recording it, because the person there has
// "Allow recording session" off, which wins over the rule. The server
// keeps that on record for the session history and the audit log.
func (h *handlers) clientUnrecorded(w http.ResponseWriter, r *http.Request, deviceID string) {
	ctx := r.Context()
	t := h.targetOf(ctx, deviceID, h.d.Backend.GetDeviceByID(ctx, deviceID, false))
	res, err := h.reportedRule(ctx, t)
	if err != nil {
		h.clientRefuse(w, r, err)
		return
	}
	rec, err := h.rec.Unrecorded(ctx, recordings.Start{
		DeviceID:   t.id,
		DeviceName: t.name,
		OrgID:      t.org,
		SessionID:  h.sessionOf(ctx, t.id),
		Kind:       recordings.KindClient,
		Source:     "client",
		Format:     "",
		Mode:       res.Mode,
	})
	if err != nil {
		h.clientRefuse(w, r, err)
		return
	}
	_ = h.d.Audit.ForDevice(t.id).Write(ctx, 0, "recording_refused_by_device",
		fmt.Sprintf("Session to device %s ran unrecorded: the computer doesn't allow recording (Recording %s)", t.id, rec.ID), kit.ClientIP(r))
	httpx.WriteJSON(w, r, http.StatusOK, map[string]any{"id": rec.ID})
}
