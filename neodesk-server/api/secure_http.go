package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
)

const secureHTTPEnvelopeHeader = "X-NeoDesk-Envelope"

type secureHTTPEnvelopeRequest struct {
	NeoDeskEnvelope json.RawMessage `json:"neodesk_envelope"`
}

// sealedDeviceKey is the context key of the device whose key sealed a request.
type sealedDeviceKey struct{}

// sealedBy reports whether r came in an envelope of the device.
func sealedBy(r *http.Request, deviceID string) bool {
	id, _ := r.Context().Value(sealedDeviceKey{}).(string)
	return id != "" && id == deviceID
}

type secureHTTPResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *secureHTTPResponseWriter) Header() http.Header {
	return w.header
}

func (w *secureHTTPResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *secureHTTPResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(data)
}

// SealedRequests opens the API requests the apps seal and seals next's answers
// to them. The console wraps its pipeline in it: an app whose API address is
// the console's port signs in there, with a token only the console knows, and
// the server's API has the keys. Every other request passes as it is.
func (s *Server) SealedRequests(next http.Handler) http.Handler {
	return s.secureEnvelopeMiddleware(next)
}

// openCall opens the envelope of an API call with JSON or nothing in it.
func (s *Server) openCall(deviceID string, raw []byte, call sealedCall) (*openedTelemetryEnvelope, error) {
	envelopeRaw := json.RawMessage(raw)
	var wrapped secureHTTPEnvelopeRequest
	if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.NeoDeskEnvelope) > 0 {
		// NeoDesk Desktop wraps secure HTTP requests in the same
		// neodesk_envelope object used by heartbeat responses.
		envelopeRaw = wrapped.NeoDeskEnvelope
	}
	// The background service seals a rule read or report with the device's
	// key but a count of its own, marked by the service channel. It may do
	// so only for those calls; anything else on this channel is refused
	// before a number is taken.
	if channelOf(envelopeRaw) == envelopeChannelService {
		if !serviceChannelAllows(call.method, call.path) {
			return nil, errServiceChannelPath
		}
		call.channel = envelopeChannelService
	}
	return s.openTelemetryEnvelope(deviceID, envelopeRaw, call)
}

// openUpload opens the envelope of a recording upload, its box decoded
// straight from the request.
func (s *Server) openUpload(deviceID string, raw []byte, call sealedCall) (*openedTelemetryEnvelope, error) {
	var wrapped struct {
		Envelope struct {
			telemetryEnvelope
			Ciphertext []byte `json:"ciphertext"`
		} `json:"neodesk_envelope"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("invalid envelope of a recording upload: %w", err)
	}
	envelope := wrapped.Envelope.telemetryEnvelope
	envelope.box = wrapped.Envelope.Ciphertext
	call.channel = envelopeChannelRecording
	return s.openEnvelope(deviceID, envelope, call)
}

func (s *Server) secureEnvelopeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(secureHTTPEnvelopeHeader) != "1" {
			next.ServeHTTP(w, r)
			return
		}

		deviceID := r.Header.Get("X-NeoDesk-Device")
		if deviceID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "secure_device_required"})
			return
		}
		upload, most := limits.IsRecordUpload(r), int64(telemetryMaxPayloadBytes)
		if upload {
			most = limits.SealedBody(deviceRecordUpload)
		}
		raw, err := httpx.ReadHeld(r.Body, 0, most+1)
		if err != nil || int64(len(raw)) > most {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "secure_payload_too_large"})
			return
		}
		call := callOf(r)
		var opened *openedTelemetryEnvelope
		if upload {
			opened, err = s.openUpload(deviceID, raw, call)
			// What the envelope came as says nothing about the piece
			r.Header.Set("Content-Type", "application/octet-stream")
		} else {
			opened, err = s.openCall(deviceID, raw, call)
		}
		if err != nil {
			sealedRejections.rejected("secure HTTP", deviceID, err)
			answer := map[string]any{"error": "secure_envelope_rejected"}
			if errors.Is(err, errTelemetryKeyUnknown) {
				answer[telemetryKeyUnknownField] = true
			}
			// Nobody has signed in here yet, so only the device itself hears
			// it: anyone else could ask which IDs there are
			if errors.Is(err, errNoDeviceKey) && s.isDeviceToken(deviceID, bearerTokenFromRequest(r)) {
				answer["code"] = noDeviceKeyCode
			}
			writeJSON(w, http.StatusUnauthorized, answer)
			return
		}
		if opened == nil || opened.Reply == nil {
			log.Printf("[api] secure HTTP envelope rejected for %s: response key missing", deviceID)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "secure_envelope_rejected"})
			return
		}
		sealedRejections.opened("secure HTTP", deviceID)
		r.Body = httpx.Held(opened.Payload)
		r.ContentLength = int64(len(opened.Payload))
		r.Header.Set("Content-Length", strconv.Itoa(len(opened.Payload)))
		opened.Payload = nil // opened stays for its reply

		capture := &secureHTTPResponseWriter{header: make(http.Header)}
		next.ServeHTTP(capture, r.WithContext(context.WithValue(r.Context(), sealedDeviceKey{}, deviceID)))
		status := capture.status
		if status == 0 {
			status = http.StatusOK
		}
		payload := map[string]any{
			"__neodesk_http": true,
			"status_code":    status,
			"content_type":   capture.header.Get("Content-Type"),
			"body":           base64.StdEncoding.EncodeToString(capture.body.Bytes()),
		}
		envelope, err := s.sealTelemetryResponse(deviceID, payload, *opened.Reply)
		if err != nil {
			http.Error(w, "secure response unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(secureHTTPEnvelopeHeader, "1")
		if wait := capture.header.Get("Retry-After"); wait != "" {
			w.Header().Set("Retry-After", wait)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"neodesk_envelope": envelope})
	})
}
