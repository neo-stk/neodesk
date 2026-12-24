package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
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
			Request   string `json:"request"`
			Status    int    `json:"status"`
			Body      string `json:"body"`
			Signature []byte `json:"signature"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Answers) != 7 {
		t.Fatalf("%v, %d answers", err, len(v.Answers))
	}
	private := ed25519.NewKeyFromSeed(v.Seed)
	key := &crypto.KeyPair{PrivateKey: private, PublicKey: private.Public().(ed25519.PublicKey)}
	if !bytes.Equal(key.PublicKey, v.ServerKey) {
		t.Fatal("the server key isn't the seed's")
	}
	for _, a := range v.Answers {
		got := signAnswer(key, signedanswer.Answer{Kind: a.Kind, DeviceID: v.DeviceID, Nonce: v.Nonce,
			Request: []byte(a.Request), Status: a.Status, Body: []byte(a.Body)}, v.SignedAt)
		if !bytes.Equal(got, a.Signature) {
			t.Errorf("%s: signature %s", a.Kind, b64(got))
		}
	}
}
