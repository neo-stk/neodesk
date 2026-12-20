package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunTextsWithinAndPrefix(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runTexts([]string{"--lang", "de", "--within", "en,de", "errors"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runTexts de failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "server_error\t") {
		t.Fatalf("expected server_error tab line, got:\n%s", out.String())
	}

	// Language outside --within falls back to en.
	out.Reset()
	errBuf.Reset()
	code = runTexts([]string{"--lang", "ja", "--within", "en,de", "errors"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runTexts fallback failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "server_error\t") {
		t.Fatalf("expected English fallback line, got:\n%s", out.String())
	}
}
