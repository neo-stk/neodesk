package branding

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/uverror"
)

// resolveChildPath returns the path of one entry of a folder. The name
// must be a single path element, and the result must lie in the folder,
// also after the symbolic links of what exists are resolved.
func resolveChildPath(root, name string) string {
	if name == "" || strings.ContainsAny(name, "\x00/\\") || name == "." || name == ".." {
		throw("Invalid path segment")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	target := filepath.Join(abs, name)
	rel, err := filepath.Rel(comparablePath(abs), comparablePath(target))
	if err != nil || (rel != "." && (strings.HasPrefix(rel, "..") || filepath.IsAbs(rel))) {
		throw("Path outside allowed directory")
	}
	return target
}

// comparablePath resolves the symbolic links of the part of a path that
// exists and keeps the rest as written.
func comparablePath(p string) string {
	var rest []string
	existing := p
	for !files.Exists(existing) {
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = parent
	}
	if files.Exists(existing) {
		if real, err := filepath.EvalSymlinks(existing); err == nil {
			p = filepath.Join(append([]string{real}, rest...)...)
		}
	}
	if runtime.GOOS == "windows" {
		p = strings.ToLower(strings.TrimPrefix(p, `\\?\`))
	}
	return p
}

// fsError words a file error the way Node does, because some answers
// carry the text: "ENOTDIR: not a directory, scandir '/x'".
func fsError(err error, call, path string) error {
	if err == nil {
		return nil
	}
	return &Error{Name: "Error", Message: uverror.Message(err, call, path), Err: err}
}
