package httpx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A name the system can't have is a file that isn't there, on every
// system: Windows has more such names, and other errors for them.
func TestImpossibleNamesAreMissingFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"C:/x.txt", "a:b", "a*b.js", `a"b`, "a<b", "a|b", "a?b", strings.Repeat("n", 300), strings.Repeat("n", 40000), "a.txt/b", "no/such"} {
		short := name[:min(len(name), 12)]
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); !NoSuchFile(err) {
			t.Errorf("%q: %v doesn't count as missing", short, err)
		}
		s := NewStatic(root, StaticOptions{NoFallthrough: true})
		s.windows = false // the disk is asked, whatever the name
		rec := httptest.NewRecorder()
		s.ServeName(rec, httptest.NewRequest("GET", "/x", nil), name, http.NotFoundHandler())
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: status %d, want 404", short, rec.Code)
		}
	}
}
