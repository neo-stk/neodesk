package hybrid

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/mlkem"
	"crypto/mlkem/mlkemtest"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"
)

type hexBytes []byte

func (h *hexBytes) UnmarshalText(text []byte) (err error) {
	*h, err = hex.DecodeString(string(text))
	return err
}

type vectors struct {
	KEM []struct {
		Name       string   `json:"name"`
		Seed       hexBytes `json:"seed"`
		Expanded   hexBytes `json:"mlkem_expanded"`
		X25519     hexBytes `json:"x25519"`
		PublicKey  hexBytes `json:"public_key"`
		Random     hexBytes `json:"encapsulation_random"`
		Ciphertext hexBytes `json:"ciphertext"`
		Secret     hexBytes `json:"secret"`
	} `json:"kem"`
	Changed []struct {
		Ciphertext hexBytes `json:"ciphertext"`
		Secret     hexBytes `json:"secret"`
	} `json:"changed"`
	Frames []struct {
		Side   string   `json:"side"`
		Count  uint64   `json:"count"`
		Plain  hexBytes `json:"plain"`
		Sealed hexBytes `json:"sealed"`
	} `json:"frames"`
	Messages struct {
		ServerKey struct {
			Nonce  string         `json:"nonce"`
			Answer map[string]any `json:"answer"`
		} `json:"server_key"`
		Heartbeat  message `json:"heartbeat"`
		APIRequest message `json:"api_request"`
		Answer     struct {
			Envelope envelope `json:"neodesk_envelope"`
		} `json:"answer"`
	} `json:"messages"`
	Refused struct {
		PublicKeys  []refusal `json:"public_keys"`
		Ciphertexts []refusal `json:"ciphertexts"`
	} `json:"refused"`
	Uses []struct {
		Use   string `json:"use"`
		Label string `json:"label"`
		Parts []struct {
			Name  string   `json:"name"`
			Value hexBytes `json:"value"`
		} `json:"parts"`
		// A key
		KEM   string   `json:"kem"`
		Key   hexBytes `json:"key"`
		Plain hexBytes `json:"plain"`
		Box   hexBytes `json:"box"`
		// A signature
		PublicKey hexBytes `json:"public_key"`
		Signature hexBytes `json:"signature"`
	} `json:"uses"`
}

// message is an API request as docs/hybrid-encryption.md puts it together.
type message struct {
	Method        string `json:"method"`
	Path          string `json:"path"`
	Authorization string `json:"authorization"`
	Body          struct {
		Envelope envelope `json:"neodesk_envelope"`
	} `json:"body"`
}

type envelope struct {
	Version       int    `json:"version"`
	DeviceID      string `json:"device_id"`
	Sequence      uint64 `json:"sequence"`
	ServerKeyID   string `json:"server_key_id"`
	KEMCiphertext []byte `json:"kem_ciphertext"`
	ResponseKey   []byte `json:"response_key"`
	Ciphertext    []byte `json:"ciphertext"`
	Signature     []byte `json:"signature"`
}

type refusal struct {
	Why   string   `json:"why"`
	Value hexBytes `json:"value"`
}

func load(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/hybrid_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.KEM) < 3 || len(v.Uses) < 13 || len(v.Changed) < 2 || len(v.Frames) < 3 || len(v.Refused.PublicKeys) < 3 || len(v.Refused.Ciphertexts) < 2 {
		t.Fatal("the file lacks cases")
	}
	return v
}

func TestVectorsOfTheKeyExchange(t *testing.T) {
	v := load(t)
	for _, c := range v.KEM {
		k, err := NewPrivateKey(c.Seed)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if !bytes.Equal(k.PublicKey(), c.PublicKey) || !bytes.Equal(k.x.Bytes(), c.X25519) {
			t.Fatalf("%s: the seed gives another key", c.Name)
		}
		// The form the apps store: the public key and its hash are inside
		inside := c.Expanded[1152 : 1152+mlkem.EncapsulationKeySize768]
		if hash := sha3.Sum256(inside); !bytes.Equal(inside, c.PublicKey[:mlkem.EncapsulationKeySize768]) || !bytes.Equal(hash[:], c.Expanded[2336:2368]) {
			t.Fatalf("%s: the expanded key belongs to another public key", c.Name)
		}
		secret, err := k.Decapsulate(c.Ciphertext)
		if err != nil || !bytes.Equal(secret[:], c.Secret) {
			t.Fatalf("%s: decapsulated %x, want %x (%v)", c.Name, secret, c.Secret, err)
		}
		ephemeral, err := ecdh.X25519().NewPrivateKey(c.Random[32:])
		if err != nil {
			t.Fatal(err)
		}
		ciphertext, secret, err := encapsulate(c.PublicKey, ephemeral, func(k *mlkem.EncapsulationKey768) ([]byte, []byte, error) {
			return mlkemtest.Encapsulate768(k, c.Random[:32])
		})
		if err != nil || !bytes.Equal(ciphertext, c.Ciphertext) || !bytes.Equal(secret[:], c.Secret) {
			t.Fatalf("%s: encapsulation gives another ciphertext or secret (%v)", c.Name, err)
		}
	}
	k, err := NewPrivateKey(v.KEM[0].Seed)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Changed {
		if secret, err := k.Decapsulate(c.Ciphertext); err != nil || !bytes.Equal(secret[:], c.Secret) {
			t.Errorf("a changed ciphertext gives %x (%v), want %x", secret, err, c.Secret)
		}
	}
	for _, c := range v.Refused.PublicKeys {
		if _, _, err := Encapsulate(c.Value); err == nil {
			t.Errorf("a public key was taken: %s", c.Why)
		}
	}
	for _, c := range v.Refused.Ciphertexts {
		if _, err := k.Decapsulate(c.Value); err == nil {
			t.Errorf("a ciphertext was taken: %s", c.Why)
		}
	}
}

func TestVectorsOfTheLayouts(t *testing.T) {
	v := load(t)
	secrets := map[string]Secret{}
	for _, c := range v.KEM {
		secrets[c.Name] = Secret(c.Secret)
	}
	labels := map[string]string{}
	for _, c := range v.Uses {
		var parts [][]byte
		for _, part := range c.Parts {
			parts = append(parts, part.Value)
		}
		if c.Signature != nil {
			if !ed25519.Verify(ed25519.PublicKey(c.PublicKey), Frame(c.Label, parts...), c.Signature) {
				t.Errorf("%s: the signature of %q does not hold", c.Use, c.Label)
			}
		} else {
			key, err := secrets[c.KEM].Key(c.Label, parts...)
			if err != nil || !bytes.Equal(key[:], c.Key) {
				t.Errorf("%s: key of %q is %x, want %x (%v)", c.Use, c.Label, key, c.Key, err)
			}
			if plain, ok := secretbox.Open(nil, c.Box, new([24]byte), &key); !ok || !bytes.Equal(plain, c.Plain) {
				t.Errorf("%s: the box of %q does not open", c.Use, c.Label)
			}
		}
		// A session and the signal channel share theirs, as heartbeats and
		// API requests do: the parts tell them apart
		if other, taken := labels[c.Label]; taken && !strings.HasPrefix(c.Label, "neodesk kx2 ") && !strings.HasPrefix(c.Label, "neodesk telemetry2 request") {
			t.Errorf("%s and %s have the label %q", other, c.Use, c.Label)
		}
		labels[c.Label] = c.Use
	}
}

func TestVectorsOfTheSessionFrames(t *testing.T) {
	v := load(t)
	keys := map[string][32]byte{}
	for _, c := range v.Uses {
		if side, ok := strings.CutPrefix(c.Label, "neodesk kx2 "); ok && strings.HasPrefix(c.Use, "session") {
			keys[side] = [32]byte(c.Key)
		}
	}
	for _, f := range v.Frames {
		key := keys[f.Side]
		var nonce [24]byte
		binary.LittleEndian.PutUint64(nonce[:], f.Count)
		if plain, ok := secretbox.Open(nil, f.Sealed, &nonce, &key); !ok || !bytes.Equal(plain, f.Plain) {
			t.Errorf("frame %d of the %s does not open", f.Count, f.Side)
		}
	}
}

// The whole messages, taken apart as the text says.
func TestVectorsOfTheMessages(t *testing.T) {
	v := load(t)
	var server, device ed25519.PublicKey
	for _, c := range v.Uses {
		switch c.Label {
		case "neodesk telemetry2 key":
			server = ed25519.PublicKey(c.PublicKey)
		case "neodesk telemetry2 request signed":
			device = ed25519.PublicKey(c.PublicKey)
		}
	}
	number := func(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }
	hash := func(b []byte) []byte { h := sha256.Sum256(b); return h[:] }
	private := func(i int) *PrivateKey {
		k, err := NewPrivateKey(v.KEM[i].Seed)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	open := func(what string, k *PrivateKey, e envelope, label string, signer ed25519.PublicKey, parts [][]byte, want string) {
		t.Helper()
		if !ed25519.Verify(signer, Frame(label+" signed", append(slices.Clone(parts), e.Ciphertext)...), e.Signature) {
			t.Errorf("%s: the signature does not hold", what)
		}
		secret, err := k.Decapsulate(e.KEMCiphertext)
		if err != nil {
			t.Fatal(err)
		}
		key, err := secret.Key(label, parts...)
		if err != nil {
			t.Fatal(err)
		}
		if plain, ok := secretbox.Open(nil, e.Ciphertext, new([24]byte), &key); !ok || string(plain) != want {
			t.Errorf("%s: opens as %q", what, plain)
		}
	}
	serverKey := v.KEM[0].PublicKey
	for what, c := range map[string]struct {
		m    message
		want string
	}{
		"heartbeat":   {v.Messages.Heartbeat, `{"id":"123456789","telemetry_schema":1}`},
		"API request": {v.Messages.APIRequest, `{}`},
	} {
		e := c.m.Body.Envelope
		if e.Version != 2 || e.ServerKeyID != hex.EncodeToString(hash(serverKey)) {
			t.Errorf("%s: version %d for the server key %s", what, e.Version, e.ServerKeyID)
		}
		open(what, private(0), e, "neodesk telemetry2 request", device, [][]byte{
			[]byte(e.DeviceID), number(e.Sequence), hash(serverKey),
			[]byte(c.m.Method), []byte(c.m.Path), hash([]byte(c.m.Authorization)),
			e.KEMCiphertext, e.ResponseKey,
		}, c.want)
	}
	a := v.Messages.Answer.Envelope
	open("answer", private(2), a, "neodesk telemetry2 answer", server, [][]byte{
		[]byte(a.DeviceID), number(a.Sequence), hash(serverKey), a.KEMCiphertext, v.Messages.Heartbeat.Body.Envelope.ResponseKey,
	}, `{"min_kx_version":2}`)

	field := func(name string) []byte {
		text, _ := v.Messages.ServerKey.Answer[name].(string)
		b, err := base64.StdEncoding.DecodeString(text)
		if err != nil || len(b) == 0 {
			t.Fatalf("the server's key has no %s", name)
		}
		return b
	}
	nonce, err := base64.RawURLEncoding.DecodeString(v.Messages.ServerKey.Nonce)
	if err != nil || len(nonce) != 32 {
		t.Fatalf("the nonce has %d bytes (%v)", len(nonce), err)
	}
	x25519 := field("public_key")
	if !ed25519.Verify(server, Frame("neodesk telemetry2 key", nonce, x25519, field("kem_public_key")), field("kem_signature")) || x25519[31]&0x80 == 0 {
		t.Error("the server's hybrid key is not signed, or the X25519 key doesn't say that there is one")
	}
	unmarked := bytes.Clone(x25519)
	unmarked[31] &= 0x7f
	if id := hex.EncodeToString(hash(unmarked)[:8]); v.Messages.ServerKey.Answer["key_id"] != id {
		t.Errorf("key_id %v, want %s", v.Messages.ServerKey.Answer["key_id"], id)
	}
}

func TestSecretNeedsBothHalves(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, secret, err := Encapsulate(k.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k.Decapsulate(ciphertext); err != nil || got != secret {
		t.Fatalf("the owner gets another secret (%v)", err)
	}
	for name, i := range map[string]int{"ML-KEM": 5, "X25519": mlkem.CiphertextSize768 + 5} {
		changed := bytes.Clone(ciphertext)
		changed[i] ^= 1
		if got, err := k.Decapsulate(changed); err == nil && got == secret {
			t.Fatalf("a changed %s half gives the same secret", name)
		}
	}
	for _, size := range []int{0, CiphertextSize - 1, CiphertextSize + 1} {
		if _, err := k.Decapsulate(make([]byte, size)); err == nil {
			t.Fatalf("a ciphertext of %d bytes was taken", size)
		}
	}
	if _, _, err := Encapsulate(k.PublicKey()[1:]); err == nil {
		t.Fatal("a short public key was taken")
	}
}
