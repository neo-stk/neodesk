package static

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The protocol files the browser loads are the server's own, byte for
// byte: protos/ of the server is the source.
func TestProtosAreTheServers(t *testing.T) {
	served, err := filepath.Glob(filepath.Join("files", "protos", "*.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if len(served) != 2 {
		t.Fatalf("served protocol files: %v", served)
	}
	for _, file := range served {
		source := filepath.Join("..", "..", "protos", filepath.Base(file))
		want, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from %s: copy the server's file over it", file, source)
		}
	}
}
