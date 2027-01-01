package auditlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The vectors in testdata are a fixed recording of the Node console's own
// lib/logRedact.js on Node 22, made before the Node console was removed.
// Each holds an input and what the Node function answered for it, or what
// the console answers since a fix in BUGS.md changed it.

type vector struct {
	In  string `json:"in"`
	Out string `json:"out"`
}

type redactVectors struct {
	Username     []vector `json:"username"`
	Sanitize     []vector `json:"sanitize"`
	Details      []vector `json:"details"`
	SensitiveKey []struct {
		In  string `json:"in"`
		Out bool   `json:"out"`
	} `json:"sensitive_key"`
}

func loadJSON(t testing.TB, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func loadRedactVectors(t testing.TB) redactVectors {
	t.Helper()
	var file redactVectors
	loadJSON(t, "vectors.json", &file)
	return file
}

func replay(t *testing.T, name string, vectors []vector, atLeast int, fn func(string) string) {
	t.Helper()
	if len(vectors) < atLeast {
		t.Fatalf("%s: %d vectors, want at least %d", name, len(vectors), atLeast)
	}
	for _, v := range vectors {
		if got := fn(v.In); got != v.Out {
			t.Errorf("%s(%q) = %q, want %q", name, v.In, got, v.Out)
		}
	}
}

func TestRedactUsernameAgainstNode(t *testing.T) {
	replay(t, "RedactUsername", loadRedactVectors(t).Username, 300, RedactUsername)
}

func TestSanitizeLogValueAgainstNode(t *testing.T) {
	replay(t, "SanitizeLogValue", loadRedactVectors(t).Sanitize, 300, SanitizeLogValue)
}

func TestRedactDetailsAgainstNode(t *testing.T) {
	replay(t, "RedactDetails", loadRedactVectors(t).Details, 1000, RedactDetails)
}

func TestSensitiveDetailKeyAgainstNode(t *testing.T) {
	keys := loadRedactVectors(t).SensitiveKey
	if len(keys) < 30 {
		t.Fatalf("%d vectors, want at least 30", len(keys))
	}
	for _, v := range keys {
		if got := SensitiveDetailKey(v.In); got != v.Out {
			t.Errorf("SensitiveDetailKey(%q) = %v, Node answers %v", v.In, got, v.Out)
		}
	}
}
