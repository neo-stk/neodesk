package api

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

// Heartbeats and API requests, format 2: docs/hybrid-encryption.md says which
// bytes are sealed and signed. This file is the server's side of it.
const (
	telemetry2Key     = "neodesk telemetry2 key"
	telemetry2Request = "neodesk telemetry2 request"
	// telemetry2Root is the request of a device's root service
	// (root_channel.go)
	telemetry2Root   = "neodesk telemetry2 root request"
	telemetry2Answer = "neodesk telemetry2 answer"
	// signedSuffix makes the label of a signature from the one of its key
	signedSuffix = " signed"
)

// hybridMarkerBit is set in the last byte of the published X25519 key when the
// server has a hybrid key too. X25519 ignores the bit and the signature of
// format 1 covers it, so nobody in between can take the hybrid key out of the
// answer unnoticed.
const hybridMarkerBit = 0x80

// sealedCall is the API call an envelope of format 2 is bound to, and the
// channel, which binds format 1 too: empty for the app, or that of the
// device's root service.
type sealedCall struct {
	method, path, authorization string
	channel                     string
}

// label is the label of the request's key; its signature adds signedSuffix.
func (c sealedCall) label() string {
	if c.channel == envelopeChannelRoot {
		return telemetry2Root
	}
	return telemetry2Request
}

// sequencePrefix is where the last number of the device's requests on this
// channel is kept. Each channel has numbers of its own.
func (c sealedCall) sequencePrefix() string {
	if c.channel == envelopeChannelRoot {
		return rootSequenceConfigPrefix
	}
	return telemetrySequenceConfigPrefix
}

// heartbeatCall is the one of a heartbeat, wherever it came in.
var heartbeatCall = sealedCall{method: http.MethodPost, path: "/api/heartbeat"}

// telemetryKeysPerAddress is how often a minute the apps behind one address may
// fetch the server's key: the budget of the console's and the client API port
// too (limits.TelemetryKeysPerAddress).
const telemetryKeysPerAddress = 600

// callOf is the call r makes, with the path and query as they arrived.
func callOf(r *http.Request) sealedCall {
	target := r.RequestURI
	if target == "" {
		target = r.URL.RequestURI()
	}
	if i := strings.Index(target, "/api/"); i > 0 && strings.Contains(target[:i], "://") {
		// A request line with the whole URL, as a proxy may send it
		target = target[i:]
	}
	// net/http trims the header's value, the ID server's port passes it on as
	// the app gave it, and the app signs it trimmed
	return sealedCall{method: r.Method, path: target, authorization: strings.TrimSpace(r.Header.Get("Authorization"))}
}

// seenPath is the call's path as a log line shows it: without the query, and
// no longer than 120 bytes.
func (c sealedCall) seenPath() string {
	path, _, _ := strings.Cut(c.path, "?")
	return strconv.Quote(path[:min(len(path), 120)])
}

func littleEndian(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }

// requestParts are the parts of a request's key and signature, false when a
// field is not base64.
func requestParts(e telemetryEnvelope, call sealedCall) (parts [][]byte, box []byte, ok bool) {
	serverKey, err := hex.DecodeString(e.ServerKeyID)
	if err != nil || len(serverKey) != sha256.Size {
		return nil, nil, false
	}
	kem, err1 := base64.StdEncoding.DecodeString(e.KEMCiphertext)
	responseKey, err2 := base64.StdEncoding.DecodeString(e.ResponseKey)
	box, err3 := base64.StdEncoding.DecodeString(e.Ciphertext)
	if err1 != nil || err2 != nil || err3 != nil || len(responseKey) != hybrid.PublicKeySize {
		return nil, nil, false
	}
	authorization := sha256.Sum256([]byte(call.authorization))
	return [][]byte{
		[]byte(e.DeviceID), littleEndian(e.Sequence), serverKey,
		[]byte(call.method), []byte(call.path), authorization[:],
		kem, responseKey,
	}, box, true
}

// openHybridRequest opens the box of a request whose signature holds.
func openHybridRequest(serverKey telemetrykeys.Key, label string, parts [][]byte, box []byte) ([]byte, *telemetryReply, error) {
	kem, responseKey := parts[6], parts[7]
	secret, err := serverKey.Hybrid.Decapsulate(kem)
	if err != nil {
		return nil, nil, fmt.Errorf("telemetry decryption failed: %w", err)
	}
	key, err := secret.Key(label, parts...)
	if err != nil {
		return nil, nil, err
	}
	plaintext, ok := secretbox.Open(nil, box, new([24]byte), &key)
	if !ok {
		return nil, nil, fmt.Errorf("telemetry decryption failed")
	}
	return plaintext, &telemetryReply{ServerKeyID: serverKey.ID, HybridKey: responseKey}, nil
}

// sealHybridAnswer seals an answer to the key the request brought.
func (s *Server) sealHybridAnswer(deviceID string, plaintext []byte, reply telemetryReply) (map[string]any, error) {
	serverKey, err := hex.DecodeString(reply.ServerKeyID)
	if err != nil {
		return nil, err
	}
	kem, secret, err := hybrid.Encapsulate(reply.HybridKey)
	if err != nil {
		return nil, fmt.Errorf("telemetry response key: %w", err)
	}
	sequence := uint64(time.Now().UnixNano())
	parts := [][]byte{[]byte(deviceID), littleEndian(sequence), serverKey, kem, reply.HybridKey}
	key, err := secret.Key(telemetry2Answer, parts...)
	if err != nil {
		return nil, err
	}
	box := secretbox.Seal(nil, plaintext, new([24]byte), &key)
	signature := ed25519.Sign(s.keyPair.PrivateKey, hybrid.Frame(telemetry2Answer+signedSuffix, append(parts, box)...))
	return map[string]any{
		"version":        2,
		"device_id":      deviceID,
		"sequence":       sequence,
		"server_key_id":  reply.ServerKeyID,
		"kem_ciphertext": base64.StdEncoding.EncodeToString(kem),
		"ciphertext":     base64.StdEncoding.EncodeToString(box),
		"signature":      base64.StdEncoding.EncodeToString(signature),
	}, nil
}

// addHybridKey adds the hybrid key to the answer of GET /api/telemetry/key,
// signed over the app's nonce, so that an old answer can't be given out again.
// x25519 is the X25519 key as it is published. A request without a nonce is
// one of an app that knows format 1 only.
func (s *Server) addHybridKey(answer map[string]any, key telemetrykeys.Key, x25519 []byte, nonce string) {
	raw, err := base64.RawURLEncoding.DecodeString(nonce)
	if err != nil || len(raw) != 32 {
		return
	}
	public := key.Hybrid.PublicKey()
	answer["kem_public_key"] = base64.StdEncoding.EncodeToString(public)
	answer["kem_signature"] = base64.StdEncoding.EncodeToString(
		ed25519.Sign(s.keyPair.PrivateKey, hybrid.Frame(telemetry2Key, raw, x25519, public)))
}
