package api

// The records of quick support sessions. The console keeps each session
// and writes it here as JSON under support_session_<id>, so a session
// outlives a restart and stays as history after it ended. The routes
// answer only callers in the same process; they store what the console
// sends and check the id, the size and that a session that has ended stays
// ended.

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const (
	supportSessionPrefix = "support_session_"
	// supportSessionMaxBytes bounds one stored record: 16,384 bytes, a
	// cap the refusal (invalid_record) doesn't name.
	supportSessionMaxBytes = 16 << 10
)

// supportSessionID is the form of a session id: the 16 hex digits of the
// support code's id.
var supportSessionID = regexp.MustCompile(`^[a-f0-9]{16}$`)

// onboardSessionRoutes adds the routes of the session records.
func (s *Server) onboardSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/onboard/sessions", s.inProcessOnly(s.handleSupportSessionList))
	mux.HandleFunc("PUT /api/onboard/sessions/{id}", s.inProcessOnly(s.handleSupportSessionPut))
	mux.HandleFunc("DELETE /api/onboard/sessions/{id}", s.inProcessOnly(s.handleSupportSessionDelete))
}

// handleSupportSessionList answers every stored record.
// GET /api/onboard/sessions
func (s *Server) handleSupportSessionList(w http.ResponseWriter, _ *http.Request) {
	s.listStoredJSON(w, supportSessionPrefix, "sessions")
}

// listStoredJSON answers every stored JSON value under prefix as the list key.
func (s *Server) listStoredJSON(w http.ResponseWriter, prefix, key string) {
	rows, err := s.db.ListConfigByPrefix(prefix)
	if err != nil {
		onboardFail(w, http.StatusInternalServerError, "list_failed")
		return
	}
	list := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		if json.Valid([]byte(row.Value)) {
			list = append(list, json.RawMessage(row.Value))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, key: list})
}

// quickSupportDevicePrefix is where a device's open quick support session
// is noted, with what the person allowed (the signal server's
// limitToQuickSupport reads it): a session from the moment the app
// reported its device until it ends.
const quickSupportDevicePrefix = "quick_support_device_"

// supportSessionFields are the fields of a session record the server
// reads; the console keeps the rest.
type supportSessionFields struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	DeviceID string   `json:"device_id"`
	Grants   []string `json:"grants"`
	// CreatedByID is the account of the supporter
	CreatedByID int64 `json:"created_by_id"`
}

// ended reports whether the session is over, however it came to that.
func (f supportSessionFields) ended() bool {
	return f.Status == "ended" || f.Status == "declined" || f.Status == "expired"
}

// open reports whether the session still runs on its device.
func (f supportSessionFields) open() bool {
	return f.DeviceID != "" && (f.Status == "asking" || f.Status == "allowed")
}

// noteQuickSupportDevice keeps the device's note of its open session in
// step with the record: written while the session is open, removed once
// it ended. A note of another session of the device stays, and one that still
// runs when this one ends gets its note back. On a computer that is enrolled
// the note names the supporter (account) and holds for their sessions, on a
// temporary device for every session. The record keeps the ID the device had when the session began, and the note moves along when
// that ID changes. The error is that of a note that couldn't be written: the
// device then has no limits.
func (s *Server) noteQuickSupportDevice(id string, rec supportSessionFields) error {
	if rec.DeviceID == "" {
		return nil
	}
	ids := s.idsSince(rec.DeviceID)
	if rec.open() {
		grants := rec.Grants
		if grants == nil {
			grants = []string{}
		}
		deviceID := rec.DeviceID
		if renamed, err := s.db.IsRenamedPeerID(deviceID); err != nil {
			return err
		} else if renamed {
			deviceID = ids[len(ids)-1]
		}
		note := map[string]any{"session": id, "grants": grants}
		if device, err := s.db.GetPeer(deviceID); err != nil {
			return err
		} else if device != nil && device.DeviceType != onboardDeviceType {
			if rec.CreatedByID <= 0 {
				return nil
			}
			note["account"] = rec.CreatedByID
		}
		data, _ := json.Marshal(note)
		return s.db.SetConfig(quickSupportDevicePrefix+deviceID, string(data))
	}
	removed := false
	for _, deviceID := range ids {
		var note struct {
			Session string `json:"session"`
		}
		key := quickSupportDevicePrefix + deviceID
		raw, err := s.db.GetConfig(key)
		if err != nil || raw == "" || json.Unmarshal([]byte(raw), &note) == nil && note.Session != id {
			continue
		}
		_ = s.db.DeleteConfig(key)
		removed = true
	}
	if !removed {
		return nil
	}
	rows, err := s.db.ListConfigByPrefix(supportSessionPrefix)
	if err != nil {
		return err
	}
	for _, row := range rows {
		other := strings.TrimPrefix(row.Key, supportSessionPrefix)
		var running supportSessionFields
		if other != id && json.Unmarshal([]byte(row.Value), &running) == nil && running.open() && slices.Contains(ids, running.DeviceID) {
			return s.noteQuickSupportDevice(other, running)
		}
	}
	return nil
}

// idsSince are deviceID and the IDs its device changed to since, the one it
// has now last, also when that is one it had before.
func (s *Server) idsSince(deviceID string) []string {
	ids := []string{deviceID}
	for {
		to, err := s.db.GetLatestRenameTarget(ids[len(ids)-1])
		if err != nil || to == "" {
			return ids
		}
		if had := slices.Index(ids, to); had >= 0 {
			return append(slices.Delete(ids, had, had+1), to)
		}
		ids = append(ids, to)
	}
}

// handleSupportSessionPut stores a record as it is sent. One that would
// open an ended session again is refused with 409 session_ended and the
// record that is stored.
// PUT /api/onboard/sessions/{id}
func (s *Server) handleSupportSessionPut(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !supportSessionID.MatchString(id) {
		onboardFail(w, http.StatusBadRequest, "invalid_id")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, supportSessionMaxBytes+1))
	if err != nil || len(data) > supportSessionMaxBytes || !json.Valid(data) {
		onboardFail(w, http.StatusBadRequest, "invalid_record")
		return
	}
	var rec supportSessionFields
	if err := json.Unmarshal(data, &rec); err != nil {
		onboardFail(w, http.StatusBadRequest, "invalid_record")
		return
	}
	s.supportSessionMu.Lock()
	defer s.supportSessionMu.Unlock()
	raw, err := s.db.GetConfig(supportSessionPrefix + id)
	if err != nil {
		onboardFail(w, http.StatusInternalServerError, "store_failed")
		return
	}
	var stored supportSessionFields
	if raw != "" && json.Unmarshal([]byte(raw), &stored) == nil && stored.ended() && !rec.ended() {
		writeJSON(w, http.StatusConflict, map[string]any{"success": false, "error": "session_ended", "session": json.RawMessage(raw)})
		return
	}
	if err := s.db.SetConfig(supportSessionPrefix+id, string(data)); err != nil {
		onboardFail(w, http.StatusInternalServerError, "store_failed")
		return
	}
	if err := s.noteQuickSupportDevice(id, rec); err != nil {
		log.Printf("[API] quick support session %s: its device %s couldn't be noted: %v", id, rec.DeviceID, err)
		onboardFail(w, http.StatusInternalServerError, "store_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// handleSupportSessionDelete deletes a record.
// DELETE /api/onboard/sessions/{id}
func (s *Server) handleSupportSessionDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !supportSessionID.MatchString(id) {
		onboardFail(w, http.StatusBadRequest, "invalid_id")
		return
	}
	s.supportSessionMu.Lock()
	defer s.supportSessionMu.Unlock()
	if raw, err := s.db.GetConfig(supportSessionPrefix + id); err == nil && raw != "" {
		var rec supportSessionFields
		if json.Unmarshal([]byte(raw), &rec) == nil {
			rec.Status = "ended"
			_ = s.noteQuickSupportDevice(id, rec)
		}
	}
	if err := s.db.DeleteConfig(supportSessionPrefix + id); err != nil {
		onboardFail(w, http.StatusInternalServerError, "delete_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
