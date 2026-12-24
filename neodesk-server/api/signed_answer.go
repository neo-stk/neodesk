package api

import (
	"crypto/ed25519"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
)

// SignAnswer signs an answer to a device with the server's key:
// docs/signed-answers.md. It returns the time it signed as well, in
// milliseconds, and no signature while the server has no key.
func (s *Server) SignAnswer(a signedanswer.Answer) (signature []byte, at uint64) {
	if s.keyPair == nil {
		return nil, 0
	}
	at = uint64(time.Now().UnixMilli())
	return signAnswer(s.keyPair, a, at), at
}

func signAnswer(key *crypto.KeyPair, a signedanswer.Answer, at uint64) []byte {
	return ed25519.Sign(key.PrivateKey, hybrid.Frame("neodesk answer "+a.Kind,
		key.PublicKey, []byte(a.DeviceID), a.Nonce, littleEndian(at), a.Request, littleEndian(uint64(a.Status)), a.Body))
}
