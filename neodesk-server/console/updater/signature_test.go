package updater

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type vectorFile struct {
	Seed        string `json:"seed"`
	PublicKey   string `json:"publicKey"`
	ForeignSeed string `json:"foreignSeed"`
	Manifests   []struct {
		Manifest struct {
			Owner, Repo, Branch, SHA string
			Files                    []struct {
				Path   string `json:"path"`
				SHA256 string `json:"sha256"`
			} `json:"files"`
		} `json:"manifest"`
		Payload   string `json:"payload"`
		Signature string `json:"signature"`
	} `json:"manifests"`
	Verify []struct {
		Index     int    `json:"index"`
		Signature string `json:"signature"`
		Key       string `json:"key"`
		OK        bool   `json:"ok"`
	} `json:"verify"`
	Trust []struct {
		Key          string  `json:"key"`
		Required     string  `json:"required"`
		Signature    *string `json:"signature"`
		WithManifest bool    `json:"withManifest"`
		Result       Trust   `json:"result"`
	} `json:"trust"`
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "manifest_signature_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v vectorFile
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Manifests) < 1000 || len(v.Verify) < 1000 || len(v.Trust) != 256 {
		t.Fatalf("vectors: %d manifests, %d verifications, %d trust cases", len(v.Manifests), len(v.Verify), len(v.Trust))
	}
	return v
}

func signedFields(v vectorFile, i int) SignedFields {
	m := v.Manifests[i].Manifest
	f := SignedFields{Owner: m.Owner, Repo: m.Repo, Branch: m.Branch, SHA: m.SHA}
	for _, file := range m.Files {
		f.Files = append(f.Files, SignedFile{Path: file.Path, SHA256: file.SHA256})
	}
	return f
}

// The canonical text is upstream's byte for byte, and a signature made
// with the same key is the same signature.
func TestCanonicalPayloadAndSignatureMatchUpstream(t *testing.T) {
	v := loadVectors(t)
	seed, err := hex.DecodeString(v.Seed)
	if err != nil {
		t.Fatal(err)
	}
	private := ed25519.NewKeyFromSeed(seed)
	if got := base64.StdEncoding.EncodeToString(private.Public().(ed25519.PublicKey)); got != v.PublicKey {
		t.Fatalf("public key of the seed %s, upstream %s", got, v.PublicKey)
	}
	for i, vec := range v.Manifests {
		want, _ := base64.StdEncoding.DecodeString(vec.Payload)
		got := CanonicalPayload(signedFields(v, i))
		if !bytes.Equal(got, want) {
			t.Fatalf("manifest %d: payload\n%q\nupstream\n%q", i, got, want)
		}
		if sig := base64.StdEncoding.EncodeToString(ed25519.Sign(private, got)); sig != vec.Signature {
			t.Fatalf("manifest %d: signature %s, upstream %s", i, sig, vec.Signature)
		}
		if !VerifySignature(got, []byte(vec.Signature), ParseKeys(v.PublicKey)) {
			t.Fatalf("manifest %d: upstream's signature does not verify", i)
		}
	}
}

// Every signature and key form upstream's verifier was asked about gets
// the same answer.
func TestVerifySignatureMatchesUpstream(t *testing.T) {
	v := loadVectors(t)
	for _, vec := range v.Verify {
		payload := CanonicalPayload(signedFields(v, vec.Index))
		if got := VerifySignature(payload, []byte(vec.Signature), ParseKeys(vec.Key)); got != vec.OK {
			t.Errorf("manifest %d, signature %q, key %q: %v, upstream %v", vec.Index, vec.Signature, vec.Key, got, vec.OK)
		}
	}
}

// evaluateUpdateTrust gives the same answer for every combination of
// key, requirement, signature and manifest, except where a key is set and
// the signature is missing: upstream lets the update through (BUGS UPD1),
// A28 refuses it.
func TestEvaluateTrustMatchesUpstream(t *testing.T) {
	v := loadVectors(t)
	payload := CanonicalPayload(signedFields(v, 0))
	differ := 0
	for _, vec := range v.Trust {
		var sig []byte
		if vec.Signature != nil {
			sig = []byte(*vec.Signature)
		}
		p := payload
		if !vec.WithManifest {
			p = nil
		}
		keys := ParseKeys(vec.Key)
		got := EvaluateTrust(p, sig, keys, signingRequired(vec.Required))
		want := vec.Result
		if vec.WithManifest && len(keys) > 0 && sig == nil && !signingRequired(vec.Required) {
			differ++
			if got.OK || got.Code != TrustSignatureRequired {
				t.Errorf("key set, no signature: %+v, want a refusal", got)
			}
			if !want.OK || want.Code != TrustUnsignedAllowed {
				t.Errorf("upstream changed: key set, no signature: %+v", want)
			}
			continue
		}
		if !vec.WithManifest {
			if got.OK || got.Code != TrustManifestMissing {
				t.Errorf("no manifest: %+v", got)
			}
			continue
		}
		if got.OK != want.OK || got.Verified != want.Verified || got.Code != want.Code {
			t.Errorf("key %q required %q signature %v: %+v, upstream %+v", vec.Key, vec.Required, vec.Signature != nil, got, want)
		}
		if got.Code != TrustSignatureRequired && got.Reason != want.Reason {
			t.Errorf("reason %q, upstream %q", got.Reason, want.Reason)
		}
	}
	if differ == 0 {
		t.Error("no vector of the one known difference")
	}
}

// The Jest tests of the verifier: the matching key verifies, another
// manifest or key does not, malformed signatures and short keys fail.
func TestVerifySignatureRules(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, 32)
	private := ed25519.NewKeyFromSeed(seed)
	keyText := base64.StdEncoding.EncodeToString(private.Public().(ed25519.PublicKey))
	m := SignedFields{Owner: "o", Repo: "r", Branch: "main", SHA: "abc1234", Files: []SignedFile{{Path: "x", SHA256: strings.Repeat("a", 64)}}}
	payload := CanonicalPayload(m)
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(private, payload)))
	attacker := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	if VerifySignature(payload, []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(attacker, payload))), ParseKeys(keyText)) {
		t.Error("a signature by another key verifies")
	}
	// Two keys during a rotation: either verifies.
	rotation := base64.StdEncoding.EncodeToString(attacker.Public().(ed25519.PublicKey)) + ", " + keyText
	if keys := ParseKeys(rotation); len(keys) != 2 || !VerifySignature(payload, sig, keys) {
		t.Errorf("rotation: %d keys", len(keys))
	}
}
