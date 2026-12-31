package api

import (
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
)

// A computer's support chat at the API port (L526). Computers send all
// their calls to the server's API port (api-server, or the API port next
// to the ID server), but the chat lives in the console: the chat socket of
// version 3 (/ws/chat/<id>?v=3) and the computer's chat files
// (/api/chat/device/files, /api/chat/device/files/<id>) and the picture
// of the person who helps (/api/chat/device/helper/picture), and the
// computer's tickets (/api/tickets/nd and below, A277), the policy the
// NeoDesk Companion applies (/api/nd/device-policy, A277) and its question
// about an unattended caller (/api/nd/unattended/caller, A279), and the
// same question of a device without a desktop (/api/nd/shell/caller,
// A282) and about the caller of a session it asks the person about
// (/api/nd/session/caller), its recording rule and recording upload
// (/api/nd/recording-rule, /api/record), its resource control rules,
// the report on them and the drives it logs (/api/nd/resource-policy,
// /api/nd/resource-policy/report, /api/nd/resource-policy/events), the
// proof of its security chip (/api/nd/attestation,
// /api/nd/attestation-challenge) and its Data protection rules, the report
// on them and the events they cause (/api/nd/dlp-policies,
// /api/nd/dlp-policies/report, /api/nd/dlp-events). The API's listener
// hands exactly these requests to the console in this process, before its
// own credential check, which knows no device tokens and refused them with
// 401. The console checks them as on its own port: the
// device token, "Chat with computers", the socket and frame limits, the
// rate limits and the origin rule. Nothing else of the console answers
// here. The console's client API, on its own port and under /client-api,
// hands over the same requests (DeviceChatCall).
//
// The API port listens before the console is up (L536). Until the console
// is there, and while it stops, these paths answer 503 with Retry-After of
// a few seconds and X-NeoDesk-Chat: starting, so a computer asks again
// soon. Only a server without a console (CONSOLE_PORT=0, or a console
// that could not start) answers 404: it has no chat.

// deviceChatHandler holds the console's handler for a computer's chat.
type deviceChatHandler struct {
	h atomic.Pointer[http.Handler]
	// none: this server has no console
	none atomic.Bool
}

// deviceChatRetry is the Retry-After (seconds) while the console starts.
const deviceChatRetry = "5"

// SetDeviceChat names the handler of a computer's support chat: the
// console in this process. nil means it is not up (yet, or any more).
func (s *Server) SetDeviceChat(h http.Handler) {
	s.deviceChat.none.Store(false)
	if h == nil {
		s.deviceChat.h.Store(nil)
		return
	}
	s.deviceChat.h.Store(&h)
}

// NoDeviceChat says that this server runs without a console: a computer's
// chat answers 404.
func (s *Server) NoDeviceChat() {
	s.deviceChat.h.Store(nil)
	s.deviceChat.none.Store(true)
}

// The paths of a computer's chat.
const (
	deviceChatSocket = "/ws/chat/"
	deviceChatFiles  = "/api/chat/device/files"
	deviceChatHelper = "/api/chat/device/helper/picture"
	deviceTickets    = "/api/tickets/nd"
	devicePolicy     = "/api/nd/device-policy"
	// deviceUnattended is where the Companion asks whether the server
	// vouches for an unattended caller (A279)
	deviceUnattended = "/api/nd/unattended/caller"
	// deviceShellCaller is where a device without a desktop asks whether
	// the server vouches for a shell or file caller (A282)
	deviceShellCaller = "/api/nd/shell/caller"
	// deviceSessionCaller is where the apps ask who the caller of a session
	// is, for the name in the question to the person at the computer
	deviceSessionCaller = "/api/nd/session/caller"
	// deviceRecordingRule and deviceRecordUpload are where the apps read
	// their recording rule and upload the recordings they make
	deviceRecordingRule = "/api/nd/recording-rule"
	deviceRecordUpload  = "/api/record"
	// deviceResourcePolicy is where the apps read their resource control
	// rules, and below it report whether they follow them
	deviceResourcePolicy = "/api/nd/resource-policy"
	deviceResourceReport = "/api/nd/resource-policy/report"
	deviceResourceEvents = "/api/nd/resource-policy/events"
	// deviceAttestation is where the apps report their security chip,
	// deviceAttestChallenge where they fetch a challenge for it and send the
	// chip's answer
	deviceAttestation     = "/api/nd/attestation"
	deviceAttestChallenge = "/api/nd/attestation-challenge"
	// deviceDLPPolicies is where the apps read their Data protection rules,
	// deviceDLPReport where they say which of them they apply, and
	// deviceDLPEvents where they report what the rules blocked or logged
	deviceDLPPolicies = "/api/nd/dlp-policies"
	deviceDLPReport   = "/api/nd/dlp-policies/report"
	deviceDLPEvents   = "/api/nd/dlp-events"
)

// deviceTicketUploadTime is how long reading a computer's new ticket, reply
// or chat file may take: it carries up to 25 MB of files.
const deviceTicketUploadTime = 5 * time.Minute

// digits reports whether s is a non-empty run of the digits 0 to 9.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// deviceTicketPath reports whether path is one of a computer's ticket
// routes: /api/tickets/nd, /api/tickets/nd/<id>, and below it comments,
// read and attachments/<id>.
func deviceTicketPath(path string) bool {
	if path == deviceTickets {
		return true
	}
	rest, ok := strings.CutPrefix(path, deviceTickets+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if !digits(parts[0]) {
		return false
	}
	switch len(parts) {
	case 1:
		return true
	case 2:
		return parts[1] == "comments" || parts[1] == "read"
	case 3:
		return parts[1] == "attachments" && digits(parts[2])
	}
	return false
}

// oneSegment reports whether rest is one non-empty path segment.
func oneSegment(rest string) bool {
	return rest != "" && !strings.Contains(rest, "/")
}

// deviceChatRequest says whether a request is a computer's chat, and
// whether it is its socket.
func deviceChatRequest(r *http.Request) (chat, socket bool) {
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, deviceChatSocket); ok && oneSegment(rest) {
		return true, true
	}
	switch path {
	case deviceChatFiles, deviceChatHelper, devicePolicy, deviceUnattended, deviceShellCaller, deviceSessionCaller, deviceRecordingRule, deviceRecordUpload,
		deviceResourcePolicy, deviceResourceReport, deviceResourceEvents, deviceAttestation, deviceAttestChallenge, deviceDLPPolicies, deviceDLPReport, deviceDLPEvents:
		return true, false
	}
	if deviceTicketPath(path) {
		return true, false
	}
	if rest, ok := strings.CutPrefix(path, deviceChatFiles+"/"); ok && oneSegment(rest) {
		return true, false
	}
	return false, false
}

// DeviceChatCall says whether a request is a computer's chat, which the
// console answers on every port the apps use, and whether that port takes
// it: the socket only for version 3, and for version 2, which the console
// refuses with a request to update the app. The chat of version 1 is on
// the console's own path alone.
func DeviceChatCall(r *http.Request) (chat, taken bool) {
	chat, socket := deviceChatRequest(r)
	if socket {
		v := r.URL.Query().Get("v")
		return true, v == "3" || v == "2"
	}
	return chat, chat
}

// DeviceChatDeadline moves the read deadline that the ReadTimeout of a
// listener set for a computer's chat: a socket lives on after its request,
// and files take longer than the listener's ten seconds.
func DeviceChatDeadline(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if _, socket := deviceChatRequest(r); socket {
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	} else if r.Method == http.MethodPost && (strings.HasPrefix(path, deviceTickets) || path == deviceRecordUpload || path == deviceChatFiles) {
		// A ticket, a reply or a message with its files, or a part of a
		// recording
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(deviceTicketUploadTime))
	}
}

// deviceChatGate hands a computer's chat to the console and everything
// else to next.
func (s *Server) deviceChatGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chat, taken := DeviceChatCall(r)
		if !chat {
			next.ServeHTTP(w, r)
			return
		}
		h := s.deviceChat.h.Load()
		if !taken || h == nil && s.deviceChat.none.Load() {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if h == nil {
			w.Header().Set("Retry-After", deviceChatRetry)
			w.Header().Set("X-NeoDesk-Chat", "starting")
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "starting", "code": "starting"})
			return
		}
		DeviceChatDeadline(w, r)
		(*h).ServeHTTP(w, r)
	})
}

// credentialsEnded tells the console that a device's credentials ended, so
// it closes the chat sockets that lost theirs (L539). deviceID may be ""
// when the device is not known.
func (s *Server) credentialsEnded(deviceID string) {
	if s.eventBus == nil {
		return
	}
	data := map[string]string{}
	if deviceID != "" {
		data["id"] = deviceID
	}
	s.eventBus.Publish(eventsModule.Event{Type: eventsModule.EventDeviceCredentialsEnded, Data: data})
}
