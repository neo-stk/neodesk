package integrations

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/keyfile"
	"strings"
)

// KeyFileName is the secret box's key in the folder of the server's key
// pair (KEYS_PATH), next to the device vault's key and apart from it.
const KeyFileName = ".integrations_key"

// keyID names the key a value was sealed with. A sealed value is
// "s1:" + nonce + ":" + ciphertext, both unpadded base64url.
const keyID = "s1"

// Mask is what the routes answer in place of a stored secret. A secret
// sent back as Mask keeps the stored value.
const Mask = "********"

// ErrNoKey is the error of a box without a key: secrets can neither be
// stored nor read.
var ErrNoKey = errors.New("integrations: the secret key file could not be loaded")

// Box seals the secrets of integrations (webhook signing secrets, tokens,
// passwords) with AES-256-GCM, the device vault's scheme. The key is 32
// random bytes in its own file, made with mode 0600 at the first start;
// it is not derived from anything the database holds, and the backup
// leaves it out, so a copy of the database or of a backup holds the
// sealed values without the key that opens them. To move a server, copy
// the file along with the data.
//
// Every value is sealed for what it belongs to: the additional data names
// the kind of integration, its id and the field, so a sealed value cannot
// be moved to another integration or field by someone who can write the
// database but cannot read the key.
//
// Nothing here logs a value.
type Box struct {
	aead cipher.AEAD
}

// LoadBox reads the key from KeyFileName in dir, or makes the file with a
// new random key when there is none.
func LoadBox(dir string) (*Box, error) {
	if dir == "" {
		dir = "."
	}
	key, err := keyfile.Load(filepath.Join(dir, KeyFileName))
	if err != nil {
		return nil, fmt.Errorf("integrations: key file: %w", err)
	}
	return BoxFromKey(key)
}

// BoxFromKey makes a box from a 32-byte key.
func BoxFromKey(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("integrations: the key has %d bytes, want 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func additional(kind, id, field string) []byte {
	return []byte("neodesk integration secret " + keyID + "\x00" + kind + "\x00" + id + "\x00" + field)
}

// Seal encrypts value for the field of the integration kind/id. The empty
// value seals to the empty text: no secret.
func (b *Box) Seal(kind, id, field, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if b == nil || b.aead == nil {
		return "", ErrNoKey
	}
	n := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, n); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nil, n, []byte(value), additional(kind, id, field))
	return keyID + ":" + base64.RawURLEncoding.EncodeToString(n) + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts what Seal made for the same kind, id and field. A value
// sealed for anything else, with another key, or changed in any way does
// not open. The empty text opens to the empty text.
func (b *Box) Open(kind, id, field, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if b == nil || b.aead == nil {
		return "", ErrNoKey
	}
	parts := strings.Split(sealed, ":")
	if len(parts) != 3 || parts[0] != keyID {
		return "", errors.New("integrations: a stored secret has an unknown format")
	}
	n, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(n) != b.aead.NonceSize() {
		return "", errors.New("integrations: a stored secret has a bad nonce")
	}
	c, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("integrations: a stored secret is damaged")
	}
	plain, err := b.aead.Open(nil, n, c, additional(kind, id, field))
	if err != nil {
		return "", errors.New("integrations: a stored secret does not open with this server's key")
	}
	return string(plain), nil
}

// Masked is what a route answers for a stored secret: Mask when there is
// one, "" when there is none.
func Masked(sealed string) string {
	if sealed == "" {
		return ""
	}
	return Mask
}

// Keep reports whether a secret sent in a change keeps the stored one:
// it is the mask.
func Keep(sent string) bool { return sent == Mask }

// RandomSecret is a new signing secret: 32 random bytes as "whsec_" and
// base64url.
func RandomSecret() string {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b)
}
