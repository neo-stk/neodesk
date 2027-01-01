package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

type deviceTOTPStatus struct {
	Enabled bool   `json:"enabled"`
	URI     string `json:"otpauth_uri,omitempty"`
	Secret  string `json:"secret,omitempty"`
}

// hasBoundActiveDeviceToken verifies a credential used by a device self-service
// endpoint. Enrollment tokens are intentionally allowed to be unbound while a
// device is enrolling, but they must never authorize actions as an enrolled
// device before they are active and tied to that exact peer.
func (s *Server) hasBoundActiveDeviceToken(deviceID, token string) bool {
	if !s.isDeviceToken(deviceID, token) {
		return false
	}
	peer, err := s.db.GetPeer(deviceID)
	return err == nil && peer != nil && !peer.Banned && !peer.SoftDeleted
}

// isDeviceToken reports whether token is active and tied to deviceID, which
// may not have registered with the signal server yet.
func (s *Server) isDeviceToken(deviceID, token string) bool {
	if s.db == nil || deviceID == "" || token == "" {
		return false
	}
	dt, err := s.db.ValidateToken(hashToken(token))
	return err == nil && dt != nil && dt.Status == db.TokenStatusActive && dt.PeerID == deviceID
}

func deviceTokenPeerID(s *Server, deviceID, token string) (string, bool) {
	if !s.hasBoundActiveDeviceToken(deviceID, token) {
		return "", false
	}
	return deviceID, true
}

// POST /api/devices/self/totp
//
// Device credentials and TOTP codes are accepted only in the JSON body. Query
// parameters are routinely captured by proxies, browser history, and logs.
func (s *Server) handleDeviceSelfTOTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID    string `json:"device_id"`
		DeviceToken string `json:"device_token"`
		Action      string `json:"action"`
		Code        string `json:"code"`
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if _, ok := deviceTokenPeerID(s, body.DeviceID, body.DeviceToken); !ok {
		http.Error(w, "invalid device token", http.StatusForbidden)
		return
	}

	failed := func(err error) {
		writeInternalError(w, err, "device two-factor code")
	}
	enabledKey := "device_totp_enabled_" + body.DeviceID
	secretKey := "device_totp_secret_" + body.DeviceID

	// A change goes by what is stored now, so no other one comes between
	s.deviceTOTPMu.Lock()
	defer s.deviceTOTPMu.Unlock()
	state, err := s.db.GetConfig(enabledKey)
	if err != nil {
		failed(err)
		return
	}
	secret, err := s.db.GetConfig(secretKey)
	if err != nil {
		failed(err)
		return
	}
	enabled := state == "true" && secret != ""

	switch strings.ToLower(strings.TrimSpace(body.Action)) {
	case "setup":
		// With a code in use, a new secret needs a code of that one. It is
		// off then until a code of the new secret turns it on.
		if enabled {
			if !auth.ValidateTOTP(secret, body.Code) {
				http.Error(w, "invalid code", http.StatusBadRequest)
				return
			}
			if err := s.db.SetConfig(enabledKey, "false"); err != nil {
				failed(err)
				return
			}
		}
		secret = auth.GenerateTOTPSecret()
		if err := s.db.SetConfig(secretKey, secret); err != nil {
			failed(err)
			return
		}
		uri := auth.TOTPUri(secret, "NeoDesk", body.DeviceID)
		writeDeviceJSON(w, deviceTOTPStatus{Secret: secret, URI: uri})
	case "enable":
		if secret == "" || !auth.ValidateTOTP(secret, body.Code) {
			http.Error(w, "invalid code", http.StatusBadRequest)
			return
		}
		if err := s.db.SetConfig(enabledKey, "true"); err != nil {
			failed(err)
			return
		}
		writeDeviceJSON(w, deviceTOTPStatus{Enabled: true})
	case "disable":
		if secret != "" && !auth.ValidateTOTP(secret, body.Code) {
			http.Error(w, "invalid code", http.StatusBadRequest)
			return
		}
		for _, change := range [][2]string{{enabledKey, "false"}, {secretKey, ""}} {
			if err := s.db.SetConfig(change[0], change[1]); err != nil {
				failed(err)
				return
			}
		}
		writeDeviceJSON(w, deviceTOTPStatus{Enabled: false})
	default:
		writeDeviceJSON(w, deviceTOTPStatus{Enabled: enabled})
	}
}

func writeDeviceJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
