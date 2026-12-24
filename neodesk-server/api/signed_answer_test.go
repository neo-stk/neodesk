package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
)

// The app checks the same file (docs/signed-answers.md): a change to what is
// signed breaks every app that is out there.
func TestSignedAnswerVector(t *testing.T) {
	raw, err := os.ReadFile("testdata/signed_answer.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Seed      []byte `json:"seed"`
		ServerKey []byte `json:"server_key"`
		DeviceID  string `json:"device_id"`
		Nonce     []byte `json:"nonce"`
		SignedAt  uint64 `json:"signed_at"`
		Answers   []struct {
			Kind      string `json:"kind"`
			Body      string `json:"body"`
			Signature []byte `json:"signature"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Answers) != 3 {
		t.Fatalf("%v, %d answers", err, len(v.Answers))
	}
	private := ed25519.NewKeyFromSeed(v.Seed)
	key := &crypto.KeyPair{PrivateKey: private, PublicKey: private.Public().(ed25519.PublicKey)}
	if !bytes.Equal(key.PublicKey, v.ServerKey) {
		t.Fatal("the server key isn't the seed's")
	}
	for _, a := range v.Answers {
		if got := signAnswer(key, a.Kind, v.DeviceID, v.Nonce, v.SignedAt, []byte(a.Body)); !bytes.Equal(got, a.Signature) {
			t.Errorf("%s: signature %s", a.Kind, b64(got))
		}
	}
}
