package companionreleases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// zeros reads as n zero bytes.
type zeros struct{ n int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n == 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), z.n))
	clear(p[:n])
	z.n -= int64(n)
	return n, nil
}

// An import doesn't keep the packages in memory, however large they are,
// from each source (neo-stk/neodesk#1463: a server with 2 GB was ended by
// the system while it imported 400 MB).
func TestImportKeepsPackagesOutOfMemory(t *testing.T) {
	const size = 40 << 20
	names := []string{"companion.exe", "companion.msi", "companion.tar.gz"}
	sum := sha256.New()
	if _, err := io.Copy(sum, &zeros{size}); err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(sum.Sum(nil))

	f := newRelease(t, nil)
	f.files = map[string][]byte{}
	var assets []any
	for _, name := range names {
		assets = append(assets, map[string]any{"name": name, "sha256": digest, "size": size})
		f.files["SHA256SUMS"] = append(f.files["SHA256SUMS"], digest+"  "+name+"\n"...)
		f.files[name] = nil
	}
	f.manifest["assets"] = assets
	f.tag = "companion-v2.0.0"
	versioned(t, f, "2.0.0")
	isPackage := func(name string) bool { return strings.HasPrefix(name, "companion.") }

	for source, make := range map[string]func(t *testing.T) *Service{
		"github": func(t *testing.T) *Service {
			s := f.service(t, t.TempDir(), "agent/x\n")
			for _, name := range names {
				f.gh.answers["https://objects.githubusercontent.com/files/"+name] = func() *http.Response {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(&zeros{size})}
				}
			}
			return s
		},
		"folder": func(t *testing.T) *Service {
			base := t.TempDir()
			writeReleaseFiles(t, base, f)
			for _, name := range names {
				if err := os.Truncate(filepath.Join(base, name), size); err != nil {
					t.Fatal(err)
				}
			}
			return folderService(t, t.TempDir(), base, f.public, "agent/x\n")
		},
		"mirror": func(t *testing.T) *Service {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				name := strings.TrimPrefix(r.URL.Path, "/")
				if body, ok := f.files[name]; !ok {
					http.NotFound(w, r)
				} else if isPackage(name) {
					_, _ = io.Copy(w, &zeros{size})
				} else {
					_, _ = w.Write(body)
				}
			}))
			t.Cleanup(srv.Close)
			return mirrorService(t, t.TempDir(), srv.URL, f.public, "agent/x\n", srv.Client())
		},
	} {
		t.Run(source, func(t *testing.T) {
			s := make(t)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			imported, err := s.Import(context.Background(), "")
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			// Everything allocated meanwhile, also what was freed again. The race
			// detector drops pooled buffers, also those of the test's own
			// mirror: 35 MB there. In memory it would be 120 MB at least
			if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 60 {
				t.Errorf("an import of %d MB allocated %d MB", len(names)*size>>20, used)
			}
			for _, name := range names {
				if info, err := os.Stat(filepath.Join(imported.Path, name)); err != nil || info.Size() != size {
					t.Errorf("%s: %v %v", name, info, err)
				}
			}
		})
	}
}
