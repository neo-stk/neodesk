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
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

var telemetrySequenceMu sync.Mutex
var telemetryLastSequence = make(map[string]uint64)

const (
	telemetrySequenceConfigPrefix = "telemetry_seq_"
	// serviceSequenceConfigPrefix keeps the last number of a device's
	// service-channel reads and reports: the background service signs them
	// with the device's key but a count apart from the heartbeat's, so two
	// processes never share one.
	serviceSequenceConfigPrefix = "telemetry_service_seq_"
	// The root channel (root_channel.go) counts on its own: another process
	// of the device numbers its requests
	rootSequenceConfigPrefix = "telemetry_root_seq_"
	// The recording uploads count on their own as well
	// (envelopeChannelRecording)
	recordingSequenceConfigPrefix = "telemetry_recording_seq_"
)

// sequencePrefixes are the counts a device has, one per channel.
var sequencePrefixes = []string{telemetrySequenceConfigPrefix, serviceSequenceConfigPrefix, rootSequenceConfigPrefix, recordingSequenceConfigPrefix}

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
	// Channel is empty, or "root" for a request of the device's root service
	// (root_channel.go). The signature covers it.
	Channel string `json:"channel,omitempty"`
	// ServiceKey is the key a request of the root service is signed with,
	// its own (service_key.go)
	ServiceKey string `json:"service_key,omitempty"`
	// Format 2 has these in place of the two keys and the nonce
	// (telemetry_hybrid.go)
	KEMCiphertext string `json:"kem_ciphertext,omitempty"`
	ResponseKey   string `json:"response_key,omitempty"`
	// box is Ciphertext decoded already, nil when it isn't (openUpload)
	box []byte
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
	Payload json.RawMessage
	Reply   *telemetryReply
	// DevicePublicKey signed the request: the device's key, or on the root
	// channel the service's own
	DevicePublicKey []byte
	Sequence        uint64
}

// telemetryReply is how to seal the answer to a request.
type telemetryReply struct {
	// PublicKey is the app's key the answer is sealed to in format 1.
	PublicKey [32]byte
	// HybridKey is the one in format 2, made for this request; nil means
	// format 1.
	HybridKey []byte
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
	for _, prefix := range sequencePrefixes {
		delete(telemetryLastSequence, prefix+deviceID)
	}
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
	for _, prefix := range sequencePrefixes {
		if err := s.db.DeleteConfig(prefix + deviceID); err != nil {
			return fmt.Errorf("delete telemetry sequence for %s: %w", deviceID, err)
		}
	}
	if err := s.db.DeleteConfig(recordingSealConfigPrefix + deviceID); err != nil {
		return fmt.Errorf("delete the recording note of %s: %w", deviceID, err)
	}
	if err := s.db.DeleteConfig(packetKeyConfigPrefix + deviceID); err != nil {
		return fmt.Errorf("delete the packet key of %s: %w", deviceID, err)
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
	if s.hybridKeys, err = telemetrykeys.OpenHybrid(s.db, sealer); err != nil {
		log.Printf("[telemetry] hybrid heartbeat keys: %v (trying again every %s)", err, telemetrykeys.Tick)
	}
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
				for _, ring := range []*telemetrykeys.Ring{s.telemetryKeys, s.hybridKeys} {
					if err := ring.Refresh(); err != nil {
						log.Printf("[telemetry] renewing the heartbeat keys: %v", err)
					}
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
	if envelope.Channel != "" {
		// In front, where an app's text has its version: no other field can
		// take the channel's place, and an older server refuses the text
		message = envelope.Channel + "|" + message
	}
	return []byte(message)
}

func telemetryKeySigningMessage(version int, keyID, publicKey string) []byte {
	return []byte(fmt.Sprintf("%d|%s|%s", version, keyID, publicKey))
}

// openTelemetryEnvelope opens a heartbeat or API request the device sealed.
// call is what it was sent as: its channel, which both formats are bound to,
// and the rest, which format 2 is bound to. An envelope of another channel is
// refused. On the root channel the signature proves only that the sender has
// the key the envelope names, and the number isn't counted yet: whether that
// key counts is for the caller to say (answerRootChannel).
func (s *Server) openTelemetryEnvelope(deviceID string, raw json.RawMessage, call sealedCall) (*openedTelemetryEnvelope, error) {
	var envelope telemetryEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("invalid telemetry envelope: %w", err)
	}
	return s.openEnvelope(deviceID, envelope, call)
}

// openEnvelope is openTelemetryEnvelope for an envelope that is read already.
func (s *Server) openEnvelope(deviceID string, envelope telemetryEnvelope, call sealedCall) (*openedTelemetryEnvelope, error) {
	if s.telemetryKeys == nil {
		return nil, fmt.Errorf("telemetry encryption is not initialized")
	}
	upload := call.channel == envelopeChannelRecording
	if upload && envelope.Version != 2 {
		return nil, fmt.Errorf("a recording upload has format 2, whose signature covers its query")
	}
	if envelope.Channel != call.channel {
		return nil, fmt.Errorf("telemetry envelope channel mismatch")
	}
	if envelope.DeviceID != deviceID {
		return nil, fmt.Errorf("telemetry envelope identity mismatch")
	}
	var message, box []byte
	var parts [][]byte
	switch envelope.Version {
	case 1:
		message = telemetrySigningMessage(envelope)
	case 2:
		var ok bool
		if parts, box, ok = requestParts(envelope, call); !ok {
			return nil, fmt.Errorf("invalid telemetry envelope of format 2")
		}
		message = hybrid.Frame(call.label()+signedSuffix, append(slices.Clone(parts), box)...)
	default:
		// A newer format, from an app that still has the key of a newer
		// server: this one's key tells it which format to use
		return nil, fmt.Errorf("%w: envelope version %d", errTelemetryKeyUnknown, envelope.Version)
	}
	signature, err := base64.StdEncoding.DecodeString(envelope.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, fmt.Errorf("invalid telemetry signature")
	}
	signer, err := s.envelopeSigner(deviceID, envelope)
	if errors.Is(err, errNoDeviceKey) {
		return nil, err
	}
	if err != nil || len(signer) != ed25519.PublicKeySize || !ed25519.Verify(ed25519.PublicKey(signer), message, signature) {
		if envelope.Version == 2 {
			// A proxy that changes the path or the Authorization header breaks
			// the signature as well
			return nil, fmt.Errorf("telemetry signature verification failed for %s %s", call.method, call.seenPath())
		}
		return nil, fmt.Errorf("telemetry signature verification failed")
	}

	ring := s.telemetryKeys
	if envelope.Version == 2 {
		ring = s.hybridKeys
	}
	serverKey, ok := ring.Find(envelope.ServerKeyID)
	if !ok {
		return nil, errTelemetryKeyUnknown
	}
	var plaintext []byte
	var reply *telemetryReply
	if envelope.Version == 2 {
		plaintext, reply, err = openHybridRequest(serverKey, call.label(), parts, box)
	} else {
		plaintext, reply, err = openFirstEnvelope(serverKey, envelope)
	}
	if err != nil {
		return nil, err
	}
	most := telemetryMaxPayloadBytes
	if upload {
		most = limits.SealedPiece
	}
	if len(plaintext) > most {
		return nil, fmt.Errorf("telemetry payload too large")
	}

	if !upload && !json.Valid(plaintext) {
		return nil, fmt.Errorf("decrypted telemetry is not JSON")
	}
	if call.channel == envelopeChannelRoot {
		if reply == nil {
			return nil, errRootChannelPayload
		}
		if err := rootSequenceInTime(envelope.Sequence, time.Now()); err != nil {
			return nil, err
		}
	} else if err := s.takeSequence(call.sequencePrefix()+deviceID, envelope.Sequence); err != nil {
		// Last, when every field holds: what is refused uses up no number
		return nil, err
	}

	return &openedTelemetryEnvelope{
		Payload:         json.RawMessage(plaintext),
		Reply:           reply,
		DevicePublicKey: signer,
		Sequence:        envelope.Sequence,
	}, nil
}

// envelopeSigner is the key an envelope has to be signed with: the device's,
// or on the root channel the one it names itself. errNoDeviceKey for a device
// that has not registered one yet.
func (s *Server) envelopeSigner(deviceID string, envelope telemetryEnvelope) ([]byte, error) {
	if envelope.Channel == envelopeChannelRoot {
		key, err := canonicalizeDevicePublicKey(envelope.ServiceKey)
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(key)
	}
	return s.deviceIdentityKey(deviceID)
}

// takeSequence counts a request's number under key, once and only upwards.
func (s *Server) takeSequence(key string, sequence uint64) error {
	telemetrySequenceMu.Lock()
	defer telemetrySequenceMu.Unlock()
	last := telemetryLastSequence[key]
	if stored, err := s.db.GetConfig(key); err == nil {
		if storedSequence, err := strconv.ParseUint(stored, 10, 64); err == nil && storedSequence > last {
			last = storedSequence
		}
	}
	if sequence <= last {
		return fmt.Errorf("telemetry replay rejected")
	}
	telemetryLastSequence[key] = sequence
	if err := s.db.SetConfig(key, strconv.FormatUint(sequence, 10)); err != nil {
		return fmt.Errorf("telemetry sequence persistence failed: %w", err)
	}
	return nil
}

// openFirstEnvelope opens format 1: X25519 with a one-time key of the app,
// answered under a key of the app that lasts.
func openFirstEnvelope(serverKey telemetrykeys.Key, envelope telemetryEnvelope) ([]byte, *telemetryReply, error) {
	ephemeralBytes, err := base64.StdEncoding.DecodeString(envelope.EphemeralPublicKey)
	if err != nil || len(ephemeralBytes) != 32 {
		return nil, nil, fmt.Errorf("invalid telemetry ephemeral key")
	}
	nonceBytes, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonceBytes) != 24 {
		return nil, nil, fmt.Errorf("invalid telemetry nonce")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) < secretbox.Overhead {
		return nil, nil, fmt.Errorf("invalid telemetry ciphertext")
	}
	var reply *telemetryReply
	if envelope.ResponsePublicKey != "" {
		responseBytes, err := base64.StdEncoding.DecodeString(envelope.ResponsePublicKey)
		if err != nil || len(responseBytes) != 32 {
			return nil, nil, fmt.Errorf("invalid telemetry response key")
		}
		reply = &telemetryReply{ServerKeyID: serverKey.ID, PublicKey: [32]byte(responseBytes)}
	}
	var shared [32]byte
	box.Precompute(&shared, (*[32]byte)(ephemeralBytes), &serverKey.Private)
	plaintext, ok := secretbox.Open(nil, ciphertext, (*[24]byte)(nonceBytes), &shared)
	if !ok {
		return nil, nil, fmt.Errorf("telemetry decryption failed")
	}
	return plaintext, reply, nil
}

func (s *Server) sealTelemetryResponse(deviceID string, response any, reply telemetryReply) (map[string]any, error) {
	if s.keyPair == nil {
		return nil, fmt.Errorf("telemetry encryption is not initialized")
	}
	plaintext, err := json.Marshal(response)
	if err != nil {
		return nil, fmt.Errorf("marshal telemetry response: %w", err)
	}
	if reply.HybridKey != nil {
		return s.sealHybridAnswer(deviceID, plaintext, reply)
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

func (s *Server) handleTelemetryKey(w http.ResponseWriter, r *http.Request) {
	var key telemetrykeys.Key
	ok := false
	if s.telemetryKeys != nil {
		key, ok = s.telemetryKeys.Current()
	}
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "telemetry_key_unavailable"})
		return
	}
	public := key.Public
	hybridKey, hasHybrid := s.hybridKeys.Current()
	if hasHybrid {
		public[31] |= hybridMarkerBit
	}
	publicKey := base64.StdEncoding.EncodeToString(public[:])
	message := telemetryKeySigningMessage(1, key.ID, publicKey)
	answer := map[string]any{
		"version":    1,
		"key_id":     key.ID,
		"public_key": publicKey,
		"signature":  base64.StdEncoding.EncodeToString(append(ed25519.Sign(s.keyPair.PrivateKey, message), message...)),
	}
	if hasHybrid {
		s.addHybridKey(answer, hybridKey, public[:], r.URL.Query().Get("nonce"))
	}
	if nonce, ok := keyNonce(r.URL.Query().Get("nonce")); ok {
		// As in the sealed heartbeat (writeHeartbeatResponse), for the apps
		// that send none
		answer["ws_kx"] = true
		answer["ws_kx_signature"] = base64.StdEncoding.EncodeToString(ed25519.Sign(s.keyPair.PrivateKey, hybrid.Frame(telemetry2KeyWS, nonce)))
	}
	writeJSON(w, http.StatusOK, answer)
}
