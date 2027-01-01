package signal

import (
	"bytes"
	"encoding/hex"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// peerUUIDFromDB converts the UUID string stored in the peers table into the
// 16-byte binary form used on the wire in RegisterPk messages.
//
// Enrollment stores machine UUIDs as lowercase hex (no dashes). RegisterPk
// persists fmt.Sprintf("%x", msg.Uuid). Loading with []byte(dbPeer.UUID)
// produced ASCII hex bytes and caused perpetual UUID_MISMATCH.
func peerUUIDFromDB(stored string) []byte {
	if stored == "" {
		return nil
	}
	if decoded, err := hex.DecodeString(stored); err == nil && len(decoded) > 0 {
		return decoded
	}
	return []byte(stored)
}

// relayUUIDShort returns the first eight characters of a relay uuid for log
// lines. The uuid is client text and may be shorter.
func relayUUIDShort(id string) string {
	return httpx.CutBytes(id, 8)
}

func peerUUIDEqual(a, b []byte) bool {
	return bytes.Equal(normalizePeerUUIDBytes(a), normalizePeerUUIDBytes(b))
}

func normalizePeerUUIDBytes(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	// Wire format: 16-byte binary UUID.
	if len(raw) == 16 {
		return raw
	}
	// Legacy in-memory bug: ASCII hex string loaded via []byte(dbPeer.UUID).
	if len(raw) == 32 || len(raw)%2 == 0 {
		if decoded, err := hex.DecodeString(string(raw)); err == nil && len(decoded) > 0 {
			return decoded
		}
	}
	return raw
}

// peerUUIDLogID returns the first four bytes of a device's uuid as hex for
// log lines. The uuid binds a device id together with its key, so a line
// names the device without it.
func peerUUIDLogID(id []byte) string {
	if len(id) > 4 {
		id = id[:4]
	}
	return hex.EncodeToString(id)
}

// proxyPathForLog is the path of a proxied API request for log lines,
// without its query: a query can carry a sign-in code (/api/oidc/auth-query).
func proxyPathForLog(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[:i] + "?…"
	}
	return path
}
