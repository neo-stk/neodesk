// Package hybrid is the key exchange of docs/hybrid-encryption.md: ML-KEM-768
// (FIPS 203) together with X25519, combined as in X-Wing
// (draft-connolly-cfrg-xwing-kem-10), which HPKE calls MLKEM768-X25519. The
// shared secret stays unknown to an attacker who can break one of the two.
//
// hbb_common (src/hybrid.rs) and the web viewer
// (web-ui/src/lib/remote/client/hybrid.ts) implement the same. All three are
// tested against testdata/hybrid_vectors.json.
package hybrid

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha3"
	"encoding/binary"
	"fmt"

	"golang.org/x/crypto/blake2b"
)

// Sizes in bytes. Keys and ciphertexts are the ML-KEM part followed by the
// X25519 part.
const (
	PublicKeySize  = mlkem.EncapsulationKeySize768 + x25519Size
	CiphertextSize = mlkem.CiphertextSize768 + x25519Size
	SeedSize       = 32
	SecretSize     = 32

	x25519Size = 32
)

// xwingLabel is X-Wing's label, a picture of the plane: \./ over /^\.
var xwingLabel = []byte{0x5c, 0x2e, 0x2f, 0x2f, 0x5e, 0x5c}

// Secret is a shared secret. It is no key yet: Key makes one for a use.
type Secret [SecretSize]byte

// PrivateKey opens what was encapsulated to its public key.
type PrivateKey struct {
	seed [SeedSize]byte
	kem  *mlkem.DecapsulationKey768
	x    *ecdh.PrivateKey
}

// GenerateKey makes a new key.
func GenerateKey() (*PrivateKey, error) {
	var seed [SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	return NewPrivateKey(seed[:])
}

// NewPrivateKey is the key with the seed Seed returned.
func NewPrivateKey(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("hybrid: the seed has %d bytes, want %d", len(seed), SeedSize)
	}
	expanded := sha3.SumSHAKE256(seed, mlkem.SeedSize+x25519Size)
	kem, err := mlkem.NewDecapsulationKey768(expanded[:mlkem.SeedSize])
	if err != nil {
		return nil, fmt.Errorf("hybrid: %w", err)
	}
	x, err := ecdh.X25519().NewPrivateKey(expanded[mlkem.SeedSize:])
	if err != nil {
		return nil, fmt.Errorf("hybrid: %w", err)
	}
	k := &PrivateKey{kem: kem, x: x}
	copy(k.seed[:], seed)
	return k, nil
}

// Seed is what to store of the key.
func (k *PrivateKey) Seed() []byte {
	return append([]byte(nil), k.seed[:]...)
}

// PublicKey is the key to publish.
func (k *PrivateKey) PublicKey() []byte {
	return append(k.kem.EncapsulationKey().Bytes(), k.x.PublicKey().Bytes()...)
}

// Decapsulate is the secret a ciphertext carries. One made for another key,
// or changed on the way, gives another secret and no error, so the caller
// finds out when the data doesn't open. An X25519 result of zero is an error,
// unlike in the draft.
func (k *PrivateKey) Decapsulate(ciphertext []byte) (Secret, error) {
	if len(ciphertext) != CiphertextSize {
		return Secret{}, fmt.Errorf("hybrid: the ciphertext has %d bytes, want %d", len(ciphertext), CiphertextSize)
	}
	kemSecret, err := k.kem.Decapsulate(ciphertext[:mlkem.CiphertextSize768])
	if err != nil {
		return Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	ephemeral, err := ecdh.X25519().NewPublicKey(ciphertext[mlkem.CiphertextSize768:])
	if err != nil {
		return Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	xSecret, err := k.x.ECDH(ephemeral)
	if err != nil {
		return Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	return combine(kemSecret, xSecret, ephemeral.Bytes(), k.x.PublicKey().Bytes()), nil
}

// CheckPublicKey says whether Encapsulate can use the key: its length, and
// that the ML-KEM part is one (FIPS 203, 7.2).
func CheckPublicKey(publicKey []byte) error {
	if len(publicKey) != PublicKeySize {
		return fmt.Errorf("hybrid: the public key has %d bytes, want %d", len(publicKey), PublicKeySize)
	}
	if _, err := mlkem.NewEncapsulationKey768(publicKey[:mlkem.EncapsulationKeySize768]); err != nil {
		return fmt.Errorf("hybrid: %w", err)
	}
	return nil
}

// Encapsulate makes a secret and the ciphertext that carries it to the owner
// of publicKey.
func Encapsulate(publicKey []byte) (ciphertext []byte, secret Secret, err error) {
	ephemeral, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, Secret{}, err
	}
	return encapsulate(publicKey, ephemeral, func(k *mlkem.EncapsulationKey768) ([]byte, []byte, error) {
		shared, ct := k.Encapsulate()
		return shared, ct, nil
	})
}

func encapsulate(publicKey []byte, ephemeral *ecdh.PrivateKey, kem func(*mlkem.EncapsulationKey768) (shared, ciphertext []byte, err error)) ([]byte, Secret, error) {
	if len(publicKey) != PublicKeySize {
		return nil, Secret{}, fmt.Errorf("hybrid: the public key has %d bytes, want %d", len(publicKey), PublicKeySize)
	}
	kemKey, err := mlkem.NewEncapsulationKey768(publicKey[:mlkem.EncapsulationKeySize768])
	if err != nil {
		return nil, Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	xKey, err := ecdh.X25519().NewPublicKey(publicKey[mlkem.EncapsulationKeySize768:])
	if err != nil {
		return nil, Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	xSecret, err := ephemeral.ECDH(xKey)
	if err != nil {
		return nil, Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	kemSecret, kemCiphertext, err := kem(kemKey)
	if err != nil {
		return nil, Secret{}, fmt.Errorf("hybrid: %w", err)
	}
	xCiphertext := ephemeral.PublicKey().Bytes()
	return append(kemCiphertext, xCiphertext...), combine(kemSecret, xSecret, xCiphertext, xKey.Bytes()), nil
}

func combine(kemSecret, xSecret, xCiphertext, xPublicKey []byte) Secret {
	h := sha3.New256()
	h.Write(kemSecret)
	h.Write(xSecret)
	h.Write(xCiphertext)
	h.Write(xPublicKey)
	h.Write(xwingLabel)
	return Secret(h.Sum(nil))
}

// Key derives the key for one use from the secret: BLAKE2b-256, keyed with it,
// over Frame(label, parts). The label names the use and the direction, the
// parts are what both sides saw, so a changed one gives them different keys.
func (s Secret) Key(label string, parts ...[]byte) ([32]byte, error) {
	var key [32]byte
	h, err := blake2b.New256(s[:])
	if err != nil {
		return key, err
	}
	h.Write(Frame(label, parts...))
	h.Sum(key[:0])
	return key, nil
}

// Frame is the label and the parts, each with its length in front as 32 bits
// little-endian: what Key hashes and what a signature covers.
func Frame(label string, parts ...[]byte) []byte {
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(label)))
	out = append(out, label...)
	for _, part := range parts {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(part)))
		out = append(out, part...)
	}
	return out
}
