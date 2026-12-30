package api

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	telemetry2KeyWS   = "neodesk telemetry2 key ws_kx"
	telemetry2Request = "neodesk telemetry2 request"
	// telemetry2Root is the request of a device's root service
	// (root_channel.go)
	telemetry2Root = "neodesk telemetry2 root request"
	// telemetry2Service is a rule read or report a device's background
	// service seals with the device's own key but a count of its own, so it
	// doesn't share the number the heartbeat process keeps. The label is part
	// of what is signed, so such a request can't be replayed as a heartbeat or
	// another call, nor one of those as this. It is no proof that root sent
	// it: the heartbeat process has the device's key too and could sign the
	// same (docs/hybrid-encryption.md, "The service channel").
	telemetry2Service = "neodesk telemetry2 service request"
	// telemetry2Recording is an upload of a recording (openUpload)
	telemetry2Recording = "neodesk telemetry2 recording request"
	telemetry2Answer    = "neodesk telemetry2 answer"
	// signedSuffix makes the label of a signature from the one of its key
	signedSuffix = " signed"
)

// envelopeChannelService marks an envelope the background service seals for a
// rule read or report, with the device's key and the service sequence.
const envelopeChannelService = "service"

// envelopeChannelRecording marks a recording upload (POST /api/record), which
// carries any content. It has a count of its own, since the next heartbeat can
// overtake a large piece on a slow line.
const envelopeChannelRecording = "recording"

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
	switch c.channel {
	case envelopeChannelRoot:
		return telemetry2Root
	case envelopeChannelService:
		return telemetry2Service
	case envelopeChannelRecording:
		return telemetry2Recording
	default:
		return telemetry2Request
	}
}

// sequencePrefix is where the last number of the device's requests on this
// channel is kept. Each channel has numbers of its own.
func (c sealedCall) sequencePrefix() string {
	switch c.channel {
	case envelopeChannelRoot:
		return rootSequenceConfigPrefix
	case envelopeChannelService:
		return serviceSequenceConfigPrefix
	case envelopeChannelRecording:
		return recordingSequenceConfigPrefix
	default:
		return telemetrySequenceConfigPrefix
	}
}

// serviceSealedCalls are the calls the service channel may seal: the rule
// reads and their reports, nothing else. The purpose is no new right — the
// heartbeat process could sign these too — so this list only keeps the
// channel to what it is for. The key is "METHOD /path", the path without its
// query.
var serviceSealedCalls = map[string]bool{
	"GET /api/nd/resource-policy":         true,
	"POST /api/nd/resource-policy/events": true,
	"POST /api/nd/resource-policy/report": true,
	"GET /api/nd/device-policy":           true,
	"GET /api/nd/recording-rule":          true,
	"GET /api/nd/dlp-policies":            true,
	"POST /api/nd/dlp-policies/report":    true,
	"POST /api/nd/dlp-events":             true,
}

// serviceChannelAllows reports whether the service channel may seal method
// and path (the path as it arrived, with any query).
func serviceChannelAllows(method, path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return serviceSealedCalls[method+" "+path]
}

// errServiceChannelPath refuses a service-channel envelope for a call that
// isn't a rule read or report.
var errServiceChannelPath = errors.New("the service channel may not seal this call")

// channelOf reads the plaintext channel of an envelope, "" when there is
// none or the bytes don't parse. The channel is signed, so a wrong one fails
// the signature; this only picks which call to check it against.
func channelOf(raw []byte) string {
	var envelope struct {
		Channel string `json:"channel"`
	}
	_ = json.Unmarshal(raw, &envelope)
	return envelope.Channel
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
	box, err3 := e.box, error(nil)
	if box == nil {
		box, err3 = base64.StdEncoding.DecodeString(e.Ciphertext)
	}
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

// SealsRuleReads reports whether this server takes the service channel: it
// has a hybrid key to seal format 2 with. The channel is announced under
// this one condition — signed in the rule answers and as a hint in the
// telemetry key — so the app never holds a rule read for a seal that can't
// come.
func (s *Server) SealsRuleReads() bool {
	if s.hybridKeys == nil {
		return false
	}
	_, ok := s.hybridKeys.Current()
	return ok
}

// keyNonce is the nonce of a request for the key, 32 bytes.
func keyNonce(nonce string) ([]byte, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(nonce)
	return raw, err == nil && len(raw) == 32
}

// addHybridKey adds the hybrid key to the answer of GET /api/telemetry/key,
// signed over the app's nonce, so that an old answer can't be given out again.
// x25519 is the X25519 key as it is published. A request without a nonce is
// one of an app that knows format 1 only.
func (s *Server) addHybridKey(answer map[string]any, key telemetrykeys.Key, x25519 []byte, nonce string) {
	raw, ok := keyNonce(nonce)
	if !ok {
		return
	}
	public := key.Hybrid.PublicKey()
	answer["kem_public_key"] = base64.StdEncoding.EncodeToString(public)
	answer["kem_signature"] = base64.StdEncoding.EncodeToString(
		ed25519.Sign(s.keyPair.PrivateKey, hybrid.Frame(telemetry2Key, raw, x25519, public)))
	// This server takes the service channel, so a device's background service
	// may seal its rule reads and reports. This copy is only an early hint:
	// it rides unsigned in this answer, so whoever can read inside the TLS
	// connection could strip it. The signed copy the rule answers carry
	// (console/kit/signedanswer.go) is the one the app holds to; it learns
	// the capability there at the latest and then won't fall back. An older
	// server leaves both out and the calls go signed over HTTPS as before.
	answer["seals_rule_reads"] = true
}
