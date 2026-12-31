package api

import (
	"encoding/json"
	"log"
	"slices"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// "Update now" for NeoDesk Headless (#1340). The console queues update_now,
// the device answers once whether it starts or what it waits for, and its
// heartbeat says how it goes on (headless_update.go). Nothing here ends a
// session: the device updates once none is open.

const (
	// updateNowCommand asks NeoDesk Headless to update itself. It has no
	// arguments.
	updateNowCommand = "update_now"
	// CapHeadlessUpdateNow is announced by a NeoDesk Headless that updates
	// itself and lets this server ask for it.
	CapHeadlessUpdateNow = "headless_update_now_v1"
	// headlessUpdateNowKind is the snapshot that holds the last request and
	// its answer. Only the server writes it (saveDeviceSnapshot).
	headlessUpdateNowKind = "headless_update_now"
	// updateNowLooks is how long a device that took the request may look for
	// a newer version and fetch it before the console stops saying so.
	updateNowLooks = 15 * time.Minute
	// updateNowShown is how long the console shows how a request ended.
	updateNowShown = 24 * time.Hour
)

// What a request can stand at. started, waiting and updating are the
// device's words, the others the server's.
const (
	updateNowQueued    = "queued"
	updateNowNoAnswer  = "no_answer"
	updateNowRefused   = "refused"
	updateNowStarted   = "started"
	updateNowWaiting   = "waiting"
	updateNowUpdating  = "updating"
	updateNowDone      = "done"
	updateNowUnchanged = "unchanged"
)

var (
	updateNowAnswers  = []string{updateNowStarted, updateNowWaiting, updateNowUpdating}
	updateNowWaitsFor = []string{"session", "terminal", "task", "audit_record"}
	updateNowCodes    = []string{"not_elevated", "no_self_update", "command_not_supported"}
)

// updateNowRequest is the last request as it is kept.
type updateNowRequest struct {
	CommandID int64 `json:"command_id"`
	// Version is what the device ran when it was asked.
	Version     string     `json:"version"`
	RequestedAt httpx.Time `json:"requested_at"`
	AnsweredAt  httpx.Time `json:"answered_at"`
	// State is the device's answer or refused, "" before it answered.
	State    string   `json:"state"`
	Code     string   `json:"code"`
	WaitsFor []string `json:"waits_for"`
}

// updateNowView is what the console shows of "Update now".
type updateNowView struct {
	// Available says that the device takes the request.
	Available bool                  `json:"available"`
	Request   *updateNowRequestView `json:"request,omitempty"`
}

type updateNowRequestView struct {
	State string `json:"state"`
	// WaitsFor is what was open when the device answered, with waiting only.
	WaitsFor []string `json:"waits_for"`
	// Code says why the device refused, "" for a reason the server doesn't know.
	Code        string     `json:"code"`
	RequestedAt httpx.Time `json:"requested_at"`
}

func (s *Server) saveUpdateNow(deviceID string, request updateNowRequest) {
	payload, err := json.Marshal(request)
	if err != nil {
		return
	}
	s.saveTelemetrySnapshot(deviceID, headlessUpdateNowKind, "", "ok", "", payload)
}

// updateNowOf is the last request to the device, nil without one.
func (s *Server) updateNowOf(deviceID string) (*updateNowRequest, error) {
	kept, err := s.db.GetTelemetrySnapshot(deviceID, headlessUpdateNowKind)
	if err != nil || kept == nil {
		return nil, err
	}
	var request updateNowRequest
	if json.Unmarshal([]byte(kept.Payload), &request) != nil {
		return nil, nil
	}
	return &request, nil
}

// noteUpdateNowAnswer keeps the device's answer to the last request.
func (s *Server) noteUpdateNowAnswer(deviceID string, commandID int64, status string, raw json.RawMessage) {
	request, err := s.updateNowOf(deviceID)
	if err != nil {
		log.Printf("[api] update request of %s: %v", deviceID, err)
		return
	}
	// The answer to an earlier request says nothing about this one
	if request == nil || request.CommandID != commandID {
		return
	}
	var answer struct {
		State    string   `json:"state"`
		Code     string   `json:"code"`
		WaitsFor []string `json:"waits_for"`
	}
	_ = json.Unmarshal(raw, &answer)
	request.AnsweredAt = httpx.TimeOf(time.Now())
	if status == "queued" && slices.Contains(updateNowAnswers, answer.State) {
		request.State = answer.State
		if answer.State == updateNowWaiting {
			for _, what := range updateNowWaitsFor {
				if slices.Contains(answer.WaitsFor, what) {
					request.WaitsFor = append(request.WaitsFor, what)
				}
			}
		}
	} else {
		request.State = updateNowRefused
		if slices.Contains(updateNowCodes, answer.Code) {
			request.Code = answer.Code
		}
	}
	s.saveUpdateNow(deviceID, *request)
}

// updateNowViewOf is what the console shows of "Update now" for peer, nil for
// a device that neither takes it nor was asked. update is how its own update
// stands, nil when it never said.
func (s *Server) updateNowViewOf(peer *db.Peer, update *headlessUpdateView, now time.Time) (*updateNowView, error) {
	request, err := s.updateNowOf(peer.ID)
	if err != nil {
		return nil, err
	}
	view := updateNowView{Available: s.DeviceCapable(peer.ID, CapHeadlessUpdateNow)}
	if request != nil {
		if state := request.standsAt(peer.Version, update, now); state != "" {
			view.Request = &updateNowRequestView{State: state, WaitsFor: []string{}, Code: request.Code, RequestedAt: request.RequestedAt}
			if state == updateNowWaiting && len(request.WaitsFor) > 0 {
				view.Request.WaitsFor = request.WaitsFor
			}
		}
	}
	if !view.Available && view.Request == nil {
		return nil, nil
	}
	return &view, nil
}

// standsAt is the state of the request now, "" once there is nothing more to
// say about it: the report of the device's own update says how it ended, or
// it ended long ago.
func (q updateNowRequest) standsAt(version string, update *headlessUpdateView, now time.Time) string {
	shown := now.Sub(q.RequestedAt.Time) < updateNowShown
	ended := func(state string) string {
		if shown {
			return state
		}
		return ""
	}
	switch q.State {
	case "":
		if now.Sub(q.RequestedAt.Time) < telemetryCommandTTL {
			return updateNowQueued
		}
		return ended(updateNowNoAnswer)
	case updateNowRefused:
		return ended(updateNowRefused)
	}
	if update != nil {
		switch update.State {
		case updateNowWaiting, updateNowUpdating:
			return update.State
		case headlessUpdateIdle:
		default:
			if update.Since.After(q.RequestedAt.Time) {
				return ""
			}
		}
	}
	if version != q.Version {
		return ended(updateNowDone)
	}
	if now.Sub(q.AnsweredAt.Time) < updateNowLooks {
		return q.State
	}
	return ended(updateNowUnchanged)
}
