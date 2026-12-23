package crypto

import (
	"crypto/ed25519"
	"encoding/binary"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// Key exchange version 2 (docs/hybrid-encryption.md): ML-KEM-768 with X25519,
// one key per direction. The responder signs a public key made for the
// connection (nd_kem_pk), the initiator answers with the ciphertext
// (nd_kem_ct) and nothing else.
const (
	kx2Initiator = "neodesk kx2 initiator"
	kx2Responder = "neodesk kx2 responder"
)

// Kx2SessionKeys derives the sending and the receiving key of one side.
// signed is what the responder's signature covers, as it was sent. A changed
// ciphertext gives other keys and no error; the first frame doesn't open
// then.
func Kx2SessionKeys(secret hybrid.Secret, isInitiator bool, signed, ciphertext []byte) (send, recv [32]byte, err error) {
	version := binary.LittleEndian.AppendUint32(nil, KxVersion2)
	initiator, err := secret.Key(kx2Initiator, signed, ciphertext, version)
	if err != nil {
		return send, recv, err
	}
	responder, err := secret.Key(kx2Responder, signed, ciphertext, version)
	if err != nil {
		return send, recv, err
	}
	if isInitiator {
		return initiator, responder, nil
	}
	return responder, initiator, nil
}

// signedBytes is a message signed with crypto_sign without its signature.
func signedBytes(signed []byte) []byte {
	if len(signed) < ed25519.SignatureSize {
		return nil
	}
	return signed[ed25519.SignatureSize:]
}
