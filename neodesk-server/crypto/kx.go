package crypto

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/blake2b"
)

// Key exchange versions, as RustDesk's hbb_common numbers them (tcp.rs,
// KX_VERSION_LATEST). Version 0 is the original scheme and what an absent
// field means: one secretbox key for both directions, each side counting its
// nonces from 1, so the n-th frame each way is sealed under the same key and
// nonce. Version 1 splits the exchanged key into one key per direction, bound
// to the handshake transcript, and keeps the nonce layout.
//
// The version travels in KeyExchange.version (signal server and client),
// IdPk.kx_version (inside the device's signed identity) and
// PublicKey.kx_version (the controller's pick).
//
// Version 2 is NeoDesk's hybrid exchange (kx2.go). It never travels as a
// number: the fields nd_kem_pk and nd_kem_ct are what offers and runs it, so
// RustDesk can number its next version as it likes. The number 2 stands for it
// in the minimum an admin sets and in what the apps report.
const (
	KxVersion0 uint32 = 0
	KxVersion1 uint32 = 1
	KxVersion2 uint32 = 2
	// KxVersionLatest is the newest version this server runs.
	KxVersionLatest uint32 = KxVersion2
	// kxWireLatest is the newest one with a number on the wire.
	kxWireLatest uint32 = KxVersion1
)

// The first released version of each app that runs version 2, such as
// "1.7.0". Fill them in when the apps are released: until both are there an
// admin can't require version 2, which no installed app could meet.
const (
	kx2DesktopVersion   = ""
	kx2CompanionVersion = ""
)

// KxApps are the app versions an exchange version needs at least.
type KxApps struct {
	Desktop   string `json:"desktop"`
	Companion string `json:"companion"`
}

// Kx2Apps are those of version 2. A variable for the tests only.
var Kx2Apps = KxApps{Desktop: kx2DesktopVersion, Companion: kx2CompanionVersion}

// KxNewestMinimum is the newest version an admin can require: the newest one
// whose apps are released.
func KxNewestMinimum() uint32 {
	if Kx2Apps.Desktop == "" || Kx2Apps.Companion == "" {
		return KxVersion1
	}
	return KxVersion2
}

// KxParamsDomain prefixes what the server signs as KxParams. The server's
// key also signs its ephemeral key and IdPk records, and a protobuf carries no
// type of its own, so the prefix keeps them apart (hbb_common
// KX_PARAMS_DOMAIN).
var KxParamsDomain = []byte("rdkx-params")

// kxMarkerBit is set in the last byte of the server's signed ephemeral X25519
// key when the server also signs KxParams. X25519 ignores bit 255, so a
// client from before versions uses the key as it always did, and a client
// that knows versions requires signed_params when it sees the bit. The bit is
// inside the old signature, so nobody in the middle can clear it.
const kxMarkerBit = 0x80

const (
	kxSplitContext   = "rdkx-spl"
	kxSplitInitiator = byte(1)
	kxSplitResponder = byte(2)
)

// KxVersionFor is the version to run against a peer that advertised the number
// advertised: the highest both sides speak.
func KxVersionFor(advertised uint32) uint32 {
	return min(advertised, kxWireLatest)
}

// KxTranscript is what both sides saw during the key exchange, each from its
// own side of the wire. It goes into both derived keys, so a change to any of
// it in transit leaves the two sides with different keys and the first frame
// undecryptable.
type KxTranscript struct {
	// InitiatorPK is the ephemeral public key of the side that sent the
	// sealed key (the client toward the signal server, the controller in a
	// session).
	InitiatorPK []byte
	// ResponderPK is the ephemeral public key the sealed key was sealed to,
	// as it went out, marker bit included.
	ResponderPK []byte
	// Advertised is the version the responder advertised.
	Advertised uint32
	// Picked is the version the initiator picked.
	Picked uint32
}

// deriveKxSubkey is keyed BLAKE2b-256 (libsodium crypto_generichash) over
// "rdkx-spl" || direction || advertised LE32 || picked LE32 || initiator pk ||
// responder pk, keyed with the exchanged key. Byte for byte the derivation in
// hbb_common's Encrypt::derive_subkey.
func deriveKxSubkey(key [32]byte, direction byte, t KxTranscript) ([32]byte, error) {
	var out [32]byte
	if len(t.InitiatorPK) != 32 || len(t.ResponderPK) != 32 {
		return out, errors.New("key exchange transcript has a public key of the wrong length")
	}
	h, err := blake2b.New(32, key[:])
	if err != nil {
		return out, fmt.Errorf("key derivation: %w", err)
	}
	h.Write([]byte(kxSplitContext))
	h.Write([]byte{direction})
	h.Write([]byte{byte(t.Advertised), byte(t.Advertised >> 8), byte(t.Advertised >> 16), byte(t.Advertised >> 24)})
	h.Write([]byte{byte(t.Picked), byte(t.Picked >> 8), byte(t.Picked >> 16), byte(t.Picked >> 24)})
	h.Write(t.InitiatorPK)
	h.Write(t.ResponderPK)
	copy(out[:], h.Sum(nil))
	return out, nil
}

// SplitSessionKeys returns the sending and receiving key for one side of a
// session under the picked version. Version 0 gives the exchanged key for
// both; version 1 derives the initiator's and the responder's key from the
// transcript, and each side sends under its own. Any other version is
// refused rather than run as one of these.
func SplitSessionKeys(key [32]byte, isInitiator bool, t KxTranscript) (send, recv [32]byte, err error) {
	switch t.Picked {
	case KxVersion0:
		return key, key, nil
	case KxVersion1:
		initiator, err := deriveKxSubkey(key, kxSplitInitiator, t)
		if err != nil {
			return send, recv, err
		}
		responder, err := deriveKxSubkey(key, kxSplitResponder, t)
		if err != nil {
			return send, recv, err
		}
		if isInitiator {
			return initiator, responder, nil
		}
		return responder, initiator, nil
	default:
		return send, recv, fmt.Errorf("unsupported key exchange version %d", t.Picked)
	}
}
