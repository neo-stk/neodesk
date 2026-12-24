package api

import (
	"crypto/ed25519"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// SignAnswer signs the body of an answer to deviceID with the server's key,
// over the nonce the device sent: docs/signed-answers.md. kind names the
// answer. It returns the time it signed as well, in milliseconds, and no
// signature while the server has no key.
func (s *Server) SignAnswer(kind, deviceID string, nonce, body []byte) (signature []byte, at uint64) {
	if s.keyPair == nil {
		return nil, 0
	}
	at = uint64(time.Now().UnixMilli())
	return signAnswer(s.keyPair, kind, deviceID, nonce, at, body), at
}

func signAnswer(key *crypto.KeyPair, kind, deviceID string, nonce []byte, at uint64, body []byte) []byte {
	return ed25519.Sign(key.PrivateKey, hybrid.Frame("neodesk answer "+kind,
		key.PublicKey, []byte(deviceID), nonce, littleEndian(at), body))
}
