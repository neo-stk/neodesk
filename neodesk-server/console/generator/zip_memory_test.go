package generator

import (
	"archive/zip"
	"bytes"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Packing a folder keeps neither its files nor the archive in memory (a
// package of 100 MB took about 300 MB before, #1468), and what comes out
// unpacks to the same bytes.
func TestPackingAFolderDoesNotHoldItInMemory(t *testing.T) {
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "made", "out.zip")
	// random bytes don't shrink, so the archive is as large as the files
	const size = 16 << 20
	big := make([]byte, size)
	rand.New(rand.NewSource(1)).Read(big)
	for _, name := range []string{"a.bin", "b.bin"} {
		if err := os.WriteFile(filepath.Join(dir, name), big, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := writeFolderZip(dir, "root", out); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > size/2 {
		t.Errorf("packing two files of %d bytes took %d bytes of memory", size, used)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || !bytes.Equal(got, big) {
			t.Errorf("%s: %d bytes, %v; want the file's %d", f.Name, len(got), err, size)
		}
	}
	if left, _ := os.ReadDir(filepath.Dir(out)); len(left) != 1 {
		t.Errorf("%d files beside the archive, want none", len(left)-1)
	}
}

// A file that can't be read leaves no half archive behind.
func TestAFailedZipLeavesNoArchive(t *testing.T) {
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "out.zip")
	name := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(name, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(name); err == nil {
		f.Close()
		t.Skip("this account reads every file")
	}
	if err := writeFolderZip(dir, "root", out); err == nil {
		t.Fatal("no error for a file that can't be read")
	}
	if left, _ := os.ReadDir(filepath.Dir(out)); len(left) != 0 {
		t.Errorf("%d files left, want none", len(left))
	}
}
