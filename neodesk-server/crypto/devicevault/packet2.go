package devicevault

import (
	"bytes"
	"encoding/json"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// Format 2 of the sealed sign-in and of the device password: sealed to the
// hybrid key the device reports in its heartbeats, so a recorded packet stays
// closed to a quantum computer too (docs/hybrid-encryption.md, Packets for a
// device). The plaintext, its checks and the answers are those of format 1
// (sealed.go, password.go), with "v": 2. A sealed sign-in goes to the device
// as Misc.plugin_request "nd.signin2"; the heartbeat's device_password names
// "format": 2.

// PacketFormat2 is the number of format 2, in "v" and beside the packet.
const PacketFormat2 = 2

// The labels of the packets' keys.
const (
	signinLabel2   = "neodesk packet2 signin"
	passwordLabel2 = "neodesk packet2 password"
)

// DeviceKeys are the public keys of the device a packet of format 2 is for.
type DeviceKeys struct {
	// Ed25519 is the key it registered, Hybrid the one it signed with it
	Ed25519, Hybrid []byte
}

// SealSignin2 seals p for the device in format 2.
func SealSignin2(to DeviceKeys, p SigninPacket) ([]byte, error) {
	p.V = PacketFormat2
	return sealPacket2(signinLabel2, p.DeviceID, to, p)
}

// SealPassword2 seals p for the device in format 2.
func SealPassword2(to DeviceKeys, p PasswordPacket) ([]byte, error) {
	p.V = PacketFormat2
	return sealPacket2(passwordLabel2, p.DeviceID, to, p)
}

func sealPacket2(label, deviceID string, to DeviceKeys, content any) ([]byte, error) {
	plain, err := packetJSON(content)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	kem, secret, err := hybrid.Encapsulate(to.Hybrid)
	if err != nil {
		return nil, err
	}
	key, err := secret.Key(label, []byte(deviceID), to.Ed25519, to.Hybrid, kem)
	if err != nil {
		return nil, err
	}
	// The key is made for this one message
	return secretbox.Seal(kem, plain, new([24]byte), &key), nil
}

// packetJSON is the plaintext of a packet: compact, without HTML escapes.
func packetJSON(content any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(content); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
