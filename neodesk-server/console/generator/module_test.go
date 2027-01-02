package generator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
)

// TestSigningSeedCopy takes the seed from the environment or the data
// folder and refuses one that is no base64 of 32 bytes.
func TestSigningSeedCopy(t *testing.T) {
	for _, c := range []struct {
		env, file string
		found     bool
		err       string
	}{
		{"", "", false, ""},
		{" " + testSeed + " ", "", true, ""},
		{"", testSeed + "\n", true, ""},
		{strings.ReplaceAll(testSeed, "B", "-"), "", false, "custom_client_signing_seed_invalid"},
		{testSeed[:40], "", false, "custom_client_signing_seed_invalid"},
		{"", "not base64!", false, "custom_client_signing_seed_invalid"},
	} {
		data := t.TempDir()
		env := []string{}
		if c.env != "" {
			env = append(env, "NEODESK_CUSTOM_CLIENT_SIGNING_SEED="+c.env)
		}
		if c.file != "" {
			must(t, os.WriteFile(filepath.Join(data, signingSeedName), []byte(c.file), 0o600))
		}
		s := New(Options{DataDir: data, ConsoleDir: t.TempDir(), WorkDir: t.TempDir(), Env: func() []string { return env }})
		found, err := s.CopySigningSeedIfPresent()
		got := ""
		if err != nil {
			got = err.Error()
		}
		if found != c.found || got != c.err || (found && !s.SigningSeedValid()) {
			t.Errorf("env %q file %q: %v %q", c.env, c.file, found, got)
		}
	}
}

// TestLogoLimit takes a logo of up to 10 MB of text and refuses a larger
// one.
func TestLogoLimit(t *testing.T) {
	head := "data:image/png;base64,"
	for size, want := range map[int]bool{maxLogoBytes: true, maxLogoBytes + 1: false} {
		logo := head + strings.Repeat("A", size-len(head))
		v, err := ValidateBranding(goapiObject("server_host", "h.example", "logo_data_url", logo), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := v.Valid && prop(v.Normalized, "logo_data_url") == logo; got != want {
			t.Errorf("logo of %d bytes: valid %v, errors %v", size, v.Valid, v.Errors)
		}
	}
}

// TestDefaultTransport sends no Accept-Encoding, as Node's requests did.
func TestDefaultTransport(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("Accept-Encoding") + "|" + r.Header.Get("Accept")
		w.Write([]byte(`{"sha":"x"}`))
	}))
	defer srv.Close()
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return nil }})
	if _, err := s.githubJSON(context.Background(), srv.URL+"/x"); err != nil {
		t.Fatal(err)
	}
	if h := <-got; h != "|application/vnd.github+json" {
		t.Fatalf("headers %q", h)
	}
}

func goapiObject(pairs ...any) any { return goapi.NewObject(pairs...) }
