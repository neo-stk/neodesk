package api

import (
	"crypto/ed25519"
	cryptoRand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

var telemetrySequenceMu sync.Mutex
var telemetryLastSequence = make(map[string]uint64)

const telemetrySequenceConfigPrefix = "telemetry_seq_"

type telemetryEnvelope struct {
	Version            int    `json:"version"`
	DeviceID           string `json:"device_id"`
	Sequence           uint64 `json:"sequence"`
	ServerKeyID        string `json:"server_key_id"`
	EphemeralPublicKey string `json:"ephemeral_public_key"`
	ResponsePublicKey  string `json:"response_public_key,omitempty"`
	Nonce              string `json:"nonce"`
	Ciphertext         string `json:"ciphertext"`
	Signature          string `json:"signature"`
}

// errTelemetryKeyUnknown is the error for an envelope the device signed that
// is sealed to a server key no longer in use, or never in use here.
var errTelemetryKeyUnknown = errors.New("telemetry envelope names a server key that is not in use")

// telemetryKeyUnknownField tells the app in the unsealed answer that the
// server key it holds is gone, so it fetches the key again instead of sealing
// to the old one until its hour is up. Nothing in the answer can be sealed
// then, so an app must take it as a hint only: whoever sits in between can
// add it, and gains a request for the signed key.
const telemetryKeyUnknownField = "telemetry_key_unknown"

type openedTelemetryEnvelope struct {
	Payload         json.RawMessage
	Reply           *telemetryReply
	DevicePublicKey []byte
}

// telemetryReply is how to seal the answer to a request.
type telemetryReply struct {
	// PublicKey is the app's key the answer is sealed to.
	PublicKey [32]byte
	// ServerKeyID is the server key the request was sealed to. The answer
	// names it again: an app refuses an answer that names another key than
	// the one it holds, also when the server has a newer one.
	ServerKeyID string
}

func (s *Server) forgetSecureDeviceState(deviceID string) {
	if deviceID == "" {
		return
	}
	telemetrySequenceMu.Lock()
	delete(telemetryLastSequence, deviceID)
	telemetrySequenceMu.Unlock()
}

// resetSecureDeviceState clears durable and in-memory state for a device ID
// that is being freshly enrolled after the previous peer was permanently
// removed. Callers must establish that the enrollment is authorized and that
// the ID is currently missing before invoking this helper.
func (s *Server) resetSecureDeviceState(deviceID string) error {
	if deviceID == "" {
		return fmt.Errorf("device ID is required")
	}
	if err := s.db.DeleteConfig(telemetrySequenceConfigPrefix + deviceID); err != nil {
		return fmt.Errorf("delete telemetry sequence for %s: %w", deviceID, err)
	}
	s.forgetSecureDeviceState(deviceID)
	return nil
}

// openTelemetryKeys loads the keys for sealed heartbeats. Without the key file
// of the device secrets they stay out of the database.
func (s *Server) openTelemetryKeys() {
	var sealer telemetrykeys.Sealer
	if s.deviceVault != nil {
		sealer = s.deviceVault
	}
	ring, err := telemetrykeys.Open(s.db, sealer)
	if err != nil {
		log.Printf("[telemetry] heartbeat keys: %v (trying again every %s)", err, telemetrykeys.Tick)
	}
	s.telemetryKeys = ring
	s.noteKeyFile(time.Now())
}

// startTelemetryKeyRotation renews the keys as they fall due, and says every
// time which key file this server has.
func (s *Server) startTelemetryKeyRotation() {
	if s.telemetryKeys == nil {
		return
	}
	s.telemetryKeysStop = make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(telemetrykeys.Tick)
		defer ticker.Stop()
		for {
			select {
			case <-s.telemetryKeysStop:
				return
			case <-ticker.C:
				if err := s.telemetryKeys.Refresh(); err != nil {
					log.Printf("[telemetry] renewing the heartbeat keys: %v", err)
				}
				s.noteKeyFile(time.Now())
			}
		}
	}()
}

func (s *Server) stopTelemetryKeyRotation() {
	if s.telemetryKeysStop != nil {
		s.telemetryKeysStopOnce.Do(func() { close(s.telemetryKeysStop) })
	}
}

func telemetrySigningMessage(envelope telemetryEnvelope) []byte {
	message := fmt.Sprintf("%d|%s|%d|%s|%s|%s|%s",
		envelope.Version,
		envelope.DeviceID,
		envelope.Sequence,
		envelope.ServerKeyID,
		envelope.EphemeralPublicKey,
		envelope.Nonce,
		envelope.Ciphertext)
	if envelope.ResponsePublicKey != "" {
		message += "|" + envelope.ResponsePublicKey
	}
	return []byte(message)
}

func telemetryKeySigningMessage(version int, keyID, publicKey string) []byte {
	return []byte(fmt.Sprintf("%d|%s|%s", version, keyID, publicKey))
}

func (s *Server) openTelemetryEnvelope(deviceID string, raw json.RawMessage) (*openedTelemetryEnvelope, error) {
	if s.telemetryKeys == nil {
		return nil, fmt.Errorf("telemetry encryption is not initialized")
	}
	var envelope telemetryEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("invalid telemetry envelope: %w", err)
	}
	if envelope.DeviceID != deviceID {
		return nil, fmt.Errorf("telemetry envelope identity mismatch")
	}
	if envelope.Version != 1 {
		// A newer format, from an app that still has the key of a newer
		// server: this one's key tells it which format to use
		return nil, fmt.Errorf("%w: envelope version %d", errTelemetryKeyUnknown, envelope.Version)
	}
	ephemeralBytes, err := base64.StdEncoding.DecodeString(envelope.EphemeralPublicKey)
	if err != nil || len(ephemeralBytes) != 32 {
		return nil, fmt.Errorf("invalid telemetry ephemeral key")
	}
	nonceBytes, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonceBytes) != 24 {
		return nil, fmt.Errorf("invalid telemetry nonce")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) < secretbox.Overhead {
		return nil, fmt.Errorf("invalid telemetry ciphertext")
	}
	signature, err := base64.StdEncoding.DecodeString(envelope.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, fmt.Errorf("invalid telemetry signature")
	}

	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil || len(peer.PK) != ed25519.PublicKeySize ||
		!ed25519.Verify(ed25519.PublicKey(peer.PK), telemetrySigningMessage(envelope), signature) {
		return nil, fmt.Errorf("telemetry signature verification failed")
	}

	serverKey, ok := s.telemetryKeys.Find(envelope.ServerKeyID)
	if !ok {
		return nil, errTelemetryKeyUnknown
	}

	var ephemeralPublic [32]byte
	copy(ephemeralPublic[:], ephemeralBytes)
	var nonce [24]byte
	copy(nonce[:], nonceBytes)
	var shared [32]byte
	box.Precompute(&shared, &ephemeralPublic, &serverKey.Private)
	plaintext, ok := secretbox.Open(nil, ciphertext, &nonce, &shared)
	if !ok || len(plaintext) > telemetryMaxPayloadBytes {
		return nil, fmt.Errorf("telemetry decryption failed")
	}

	telemetrySequenceMu.Lock()
	last := telemetryLastSequence[deviceID]
	if stored, err := s.db.GetConfig(telemetrySequenceConfigPrefix + deviceID); err == nil {
		if storedSequence, err := strconv.ParseUint(stored, 10, 64); err == nil && storedSequence > last {
			last = storedSequence
		}
	}
	if envelope.Sequence <= last {
		telemetrySequenceMu.Unlock()
		return nil, fmt.Errorf("telemetry replay rejected")
	}
	telemetryLastSequence[deviceID] = envelope.Sequence
	if err := s.db.SetConfig(telemetrySequenceConfigPrefix+deviceID, strconv.FormatUint(envelope.Sequence, 10)); err != nil {
		telemetrySequenceMu.Unlock()
		return nil, fmt.Errorf("telemetry sequence persistence failed: %w", err)
	}
	telemetrySequenceMu.Unlock()

	if !json.Valid(plaintext) {
		return nil, fmt.Errorf("decrypted telemetry is not JSON")
	}
	var reply *telemetryReply
	if envelope.ResponsePublicKey != "" {
		responseBytes, err := base64.StdEncoding.DecodeString(envelope.ResponsePublicKey)
		if err != nil || len(responseBytes) != 32 {
			return nil, fmt.Errorf("invalid telemetry response key")
		}
		reply = &telemetryReply{ServerKeyID: serverKey.ID}
		copy(reply.PublicKey[:], responseBytes)
	}
	return &openedTelemetryEnvelope{
		Payload:         json.RawMessage(plaintext),
		Reply:           reply,
		DevicePublicKey: peer.PK,
	}, nil
}

func (s *Server) sealTelemetryResponse(deviceID string, response any, reply telemetryReply) (map[string]any, error) {
	if s.keyPair == nil {
		return nil, fmt.Errorf("telemetry encryption is not initialized")
	}
	plaintext, err := json.Marshal(response)
	if err != nil {
		return nil, fmt.Errorf("marshal telemetry response: %w", err)
	}
	ephemeralPublic, ephemeralPrivate, err := box.GenerateKey(cryptoRand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate telemetry response key: %w", err)
	}
	var shared [32]byte
	box.Precompute(&shared, &reply.PublicKey, ephemeralPrivate)
	var nonce [24]byte
	if _, err := cryptoRand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate telemetry response nonce: %w", err)
	}
	ciphertext := secretbox.Seal(nil, plaintext, &nonce, &shared)
	ephemeralEncoded := base64.StdEncoding.EncodeToString(ephemeralPublic[:])
	nonceEncoded := base64.StdEncoding.EncodeToString(nonce[:])
	ciphertextEncoded := base64.StdEncoding.EncodeToString(ciphertext)
	sequence := uint64(time.Now().UnixNano())
	signingMessage := fmt.Sprintf("1|%s|%d|%s|%s|%s|%s",
		deviceID, sequence, reply.ServerKeyID, ephemeralEncoded, nonceEncoded, ciphertextEncoded)
	signed := append(ed25519.Sign(s.keyPair.PrivateKey, []byte(signingMessage)), []byte(signingMessage)...)
	return map[string]any{
		"version":              1,
		"device_id":            deviceID,
		"sequence":             sequence,
		"server_key_id":        reply.ServerKeyID,
		"ephemeral_public_key": ephemeralEncoded,
		"nonce":                nonceEncoded,
		"ciphertext":           ciphertextEncoded,
		"signature":            base64.StdEncoding.EncodeToString(signed),
	}, nil
}

func (s *Server) handleTelemetryKey(w http.ResponseWriter, _ *http.Request) {
	var key telemetrykeys.Key
	ok := false
	if s.telemetryKeys != nil {
		key, ok = s.telemetryKeys.Current()
	}
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "telemetry_key_unavailable"})
		return
	}
	keyID := key.ID
	publicKey := base64.StdEncoding.EncodeToString(key.Public[:])
	message := telemetryKeySigningMessage(1, keyID, publicKey)
	signed := append(ed25519.Sign(s.keyPair.PrivateKey, message), message...)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    1,
		"key_id":     keyID,
		"public_key": publicKey,
		"signature":  base64.StdEncoding.EncodeToString(signed),
	})
}
