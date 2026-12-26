package fixedpath

import (
	"path/filepath"
	"runtime"
	"testing"
)

// Off Windows a fixed place is root's and counts.
func TestUsableOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows looks at the rights")
	}
	if !Usable("/opt/neodesk", "KEYS_PATH") {
		t.Fatal("a fixed folder is refused")
	}
}

// What lies in the program's folder is the program's own, but a whole
// drive is nobody's.
func TestWithin(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	own := filepath.Join(root, "own")
	for _, c := range []struct {
		folder, path string
		want         bool
	}{
		{own, own, true},
		{own, filepath.Join(own, "data", "x"), true},
		{own, filepath.Join(root, "other"), false},
		{own, own + "er", false},
		{root, own, false},
		{"", own, false},
		{".", own, false},
	} {
		if got := within(c.folder, c.path); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.folder, c.path, got)
		}
	}
}
