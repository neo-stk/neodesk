package signal

import (
	"crypto/rand"
	"encoding/base64"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"google.golang.org/protobuf/encoding/protowire"
)

// The caller secret (UNATTENDED-CONTRACT.md, "Caller secret"): a relay
// UUID travels in plain text, so knowing it must not be enough for the
// server to vouch for a caller. When signal issues a relay ticket that
// names an account, it mints a one-time secret, keeps only its SHA-256 on
// the ticket, and hands the secret to the initiator alone, in the
// RelayResponse, and only over a channel that is authenticated and
// encrypted: NeoDesk Desktop's secure TCP or its WebSocket with the key
// exchange (the handshake with the server key) or the console's bridge of the browser viewer (in process or on
// loopback). The controller copies it into its LoginRequest, inside the
// encrypted peer connection; the receiver sends it on to the caller check,
// which compares its hash. A device's own RelayResponse never carries a
// secret on: signal clears what a device put in.
//
// The field is nd_caller_secret = 1001 of RelayResponse in
// protos/rendezvous.proto (RelayResponse.NdCallerSecret).

// callerSecretField is RelayResponse.nd_caller_secret.
const callerSecretField protowire.Number = 1001

// mintCallerSecret returns a new secret (32 random bytes, base64url without
// padding) and the hex SHA-256 the ticket keeps.
func mintCallerSecret() (secret, hash string) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ""
	}
	secret = base64.RawURLEncoding.EncodeToString(b[:])
	return secret, relay.CallerSecretHash(secret)
}

// callerSecretOf is the secret a RelayResponse carries, "" for none.
func callerSecretOf(rr *pb.RelayResponse) string {
	return rr.GetNdCallerSecret()
}

// clearCallerSecret removes the secret from a RelayResponse. A field 1001
// of another wire type, which the decoder keeps as an unknown field, goes
// too; the message's other unknown fields stay.
func clearCallerSecret(rr *pb.RelayResponse) {
	if rr == nil {
		return
	}
	rr.NdCallerSecret = ""
	b := rr.ProtoReflect().GetUnknown()
	if len(b) == 0 {
		return
	}
	var kept []byte
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			// Unreadable rest: drop it rather than pass a secret on
			break
		}
		m := protowire.ConsumeFieldValue(num, typ, b[n:])
		if m < 0 {
			break
		}
		if num != callerSecretField {
			kept = append(kept, b[:n+m]...)
		}
		b = b[n+m:]
	}
	rr.ProtoReflect().SetUnknown(kept)
}

// setCallerSecret puts secret into a RelayResponse, replacing one there.
func setCallerSecret(rr *pb.RelayResponse, secret string) {
	if rr == nil {
		return
	}
	clearCallerSecret(rr)
	rr.NdCallerSecret = secret
}

// stripCallerSecret clears the secret of a message about to go over a
// channel that is not authenticated and encrypted (UDP, plain TCP or
// WebSocket of a client).
func stripCallerSecret(msg *pb.RendezvousMessage) {
	if rr := msg.GetRelayResponse(); rr != nil {
		clearCallerSecret(rr)
	}
}

// carriesSecret reports whether a caller secret may travel on pc: a TCP
// connection or WebSocket that did the secure handshake, or the console's bridge of a
// browser whose upgrade came over HTTPS. Signal hands a secret only to the
// connection the request came on (the answer to it, or the one the
// pending entry recorded), never to a connection found by its address.
func (pc *tcpPunchConn) carriesSecret() bool {
	return pc != nil && (pc.secure != nil || pc.ws != nil || pc.panel && pc.panelTLS)
}

// isPanel reports whether pc is the console's bridge of the browser viewer.
func (pc *tcpPunchConn) isPanel() bool { return pc != nil && pc.panel }
