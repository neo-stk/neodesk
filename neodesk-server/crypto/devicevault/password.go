package devicevault

import (
	"crypto/rand"
	"crypto/sha256"
	"io"

	"golang.org/x/crypto/nacl/box"
)

// Device password set from the console, wire format 1 (format 2: packet2.go). The server keeps
// the password sealed with the key file (SealDevicePassword) and hands
// the device only what it needs to check a login: the salted hash. Server
// and client keep to this text:
//
// Capability: the client lists "device_password_v1" in the capabilities
// of its heartbeat (inside the signed envelope).
//
// Push: the sealed answer to a verified heartbeat carries
//
//	"device_password": {"packet": "<base64 of the packet>"}
//
// while the console's password waits for the device. The field counts
// only from inside the sealed envelope. The packet is
// crypto_box_seal(plaintext, recipient) as for the sealed sign-in (see
// sealed.go): the recipient is the X25519 form of the device's Ed25519
// key as it registered it. The plaintext is the UTF-8 JSON of
// PasswordPacket, keys in this order; unknown keys are ignored:
//
//	"v"          1
//	"device_id"  the device's ID
//	"op"         "set" (store this password) or "clear" (remove the
//	             password the console set)
//	"salt"       the salt to store with it, "" for a clear
//	"h1"         SHA-256(password || salt), standard base64 (32 bytes),
//	             "" for a clear: what RustDesk stores as the permanent
//	             password and checks a login against
//	             (SHA-256(h1 || challenge))
//	"serial"     a number that grows with every change
//	"not_after"  Unix seconds (UTC); the server sets now + 600
//	"nonce"      16 random bytes, base64url without padding
//
// The device takes a packet when it opens, the JSON is good, v is 1,
// device_id is its own, its clock is not past not_after, and serial is
// higher than the last one it took. It stores salt and h1 as its
// permanent password (a clear removes the permanent password only when it
// is still the one the console set; a password changed at the device
// stays). A packet with the serial it already took is answered again
// without changing anything.
//
// Report: every verified heartbeat of a device that took or refused a
// packet carries
//
//	"device_password": {"serial": n, "state": "applied"|"refused"|"changed",
//	                    "reason": "..."}
//
// applied: it stores the password of serial n (for a clear: nothing of
// the console's is left). refused: it did not take serial n; reason is
// "locked" (changing the permanent password is turned off on the
// device), "not_holder" (the process that read the answer can't change
// the password), "expired" (its clock is past not_after) or "bad_packet".
// changed: someone changed the permanent password at the device after it
// took serial n; the console's password no longer opens it.
//
// Neither side logs the password or h1. testdata/device-password-v1.json
// is a vector of made-up keys and values.

// PasswordFormat is the version of the device password packet.
const PasswordFormat = 1

// PasswordCapability is the capability a client names in its heartbeat
// when it takes device passwords of PasswordFormat.
const PasswordCapability = "device_password_v1"

// Packet operations.
const (
	PasswordOpSet   = "set"
	PasswordOpClear = "clear"
)

// PasswordPacket is the plaintext of a device password push, in the wire
// format's key order.
type PasswordPacket struct {
	V        int    `json:"v"`
	DeviceID string `json:"device_id"`
	Op       string `json:"op"`
	Salt     string `json:"salt"`
	// H1 is the standard base64 of PasswordH1, "" for a clear
	H1       string `json:"h1"`
	Serial   int64  `json:"serial"`
	NotAfter int64  `json:"not_after"`
	Nonce    string `json:"nonce"`
}

// PasswordH1 is SHA-256(password || salt), the stored form of a RustDesk
// permanent password.
func PasswordH1(password, salt string) []byte {
	h := sha256.Sum256([]byte(password + salt))
	return h[:]
}

// LoginAnswer is the answer to a device's password question:
// SHA-256(SHA-256(password || salt) || challenge), what RustDesk's
// LoginRequest carries.
func LoginAnswer(password, salt, challenge string) []byte {
	h1 := PasswordH1(password, salt)
	out := sha256.Sum256(append(h1, challenge...))
	clear(h1)
	return out[:]
}

// SealPassword seals p for the device with the Ed25519 public key edPub.
// rnd makes the ephemeral key; nil is crypto/rand.
func SealPassword(edPub []byte, p PasswordPacket, rnd io.Reader) ([]byte, error) {
	recipient, err := X25519FromEd25519(edPub)
	if err != nil {
		return nil, err
	}
	plain, err := packetJSON(p)
	if err != nil {
		return nil, err
	}
	if rnd == nil {
		rnd = rand.Reader
	}
	out, err := box.SealAnonymous(nil, plain, &recipient, rnd)
	clear(plain)
	return out, err
}

// passwordData binds a device password set from the console to its device.
func passwordData(deviceID string) []byte {
	return []byte("neodesk console device password " + KeyID + "\x00" + deviceID)
}

// SealDevicePassword encrypts the password the console set for deviceID.
func (v *Vault) SealDevicePassword(deviceID, password string) (nonce, ciphertext string, err error) {
	return v.seal(passwordData(deviceID), password)
}

// OpenDevicePassword decrypts what SealDevicePassword made for the same
// device.
func (v *Vault) OpenDevicePassword(deviceID, nonce, ciphertext, keyID string) (string, error) {
	return v.open(passwordData(deviceID), nonce, ciphertext, keyID)
}
