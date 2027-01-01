package meshcentral

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
)

// MeshGroup represents a MeshCentral device group mapped to NeoDesk folders.
// MeshID is the 96-hex (SHA-384) group identity written into MeshAgent .msh files.
type MeshGroup struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	MeshID string `json:"mesh_id,omitempty"`
	// AskPerson has the devices ask the person at the computer before a
	// session (ask.go).
	AskPerson bool `json:"ask_person"`
}

// isMesh reports whether raw, the 48 bytes of mesh id an agent sends, is the
// group's: its bytes, then zeros.
func (gr MeshGroup) isMesh(raw []byte) bool {
	id, err := hex.DecodeString(NormalizeMeshIDHex(gr.MeshID))
	if err != nil || len(id) == 0 || len(id) > len(raw) {
		return false
	}
	return subtle.ConstantTimeCompare(raw[:len(id)], id) == 1 && len(bytes.Trim(raw[len(id):], "\x00")) == 0
}

// storedMeshID is the mesh id an agent sent, as it is stored for its device.
func storedMeshID(raw []byte) string {
	raw = append(append([]byte(nil), raw...), make([]byte, max(0, 48-len(raw)))...)
	if len(bytes.Trim(raw[16:32], "\x00")) == 0 {
		return fmt.Sprintf("%x", raw[0:16])
	}
	return base64NodeID(raw)
}

const (
	meshIDHexSHA256 = 64
	meshIDHexSHA384 = 96
)

// NewMeshIDHex generates a stable 48-byte (96 hex) MeshID for a device group.
func NewMeshIDHex() string {
	b := make([]byte, 48)
	rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

// NormalizeMeshIDHex strips an optional 0x prefix and uppercases hex digits.
func NormalizeMeshIDHex(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "0x")
	s = strings.TrimPrefix(s, "0X")
	return strings.ToUpper(s)
}

// IsValidMeshIDHex reports whether s is a MeshAgent-acceptable MeshID
// (32-byte/64-hex SHA-256 or 48-byte/96-hex SHA-384), with or without 0x.
func IsValidMeshIDHex(s string) bool {
	s = NormalizeMeshIDHex(s)
	if len(s) != meshIDHexSHA256 && len(s) != meshIDHexSHA384 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ensureGroupMeshIDs fills missing/invalid MeshID fields. Returns whether any group changed.
func ensureGroupMeshIDs(groups []MeshGroup) ([]MeshGroup, bool) {
	changed := false
	if len(groups) == 0 {
		return []MeshGroup{{ID: "default", Name: "Default Mesh", MeshID: NewMeshIDHex()}}, true
	}
	out := make([]MeshGroup, len(groups))
	for i, g := range groups {
		out[i] = g
		if IsValidMeshIDHex(g.MeshID) {
			norm := NormalizeMeshIDHex(g.MeshID)
			if norm != g.MeshID {
				out[i].MeshID = norm
				changed = true
			}
			continue
		}
		// Legacy: operators may have stored the hex identity in ID itself.
		if IsValidMeshIDHex(g.ID) {
			out[i].MeshID = NormalizeMeshIDHex(g.ID)
			changed = true
			continue
		}
		out[i].MeshID = NewMeshIDHex()
		changed = true
	}
	return out, changed
}
