package updater

import (
	"os"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

// defaultCLICopy is where the Linux installer keeps the command line: a
// root-owned copy of the server binary that every user may run.
const defaultCLICopy = "/usr/local/bin/neodesk"

// cliCopyOutdated reports whether a Linux host install's command line is
// an older binary than the running server: an update from the console
// replaces only the server binary, and the root-owned copy needs
// `sudo neodesk-setup --update` once. A link (older layouts), no copy,
// another system and Docker answer false.
func (s *Service) cliCopyOutdated() bool {
	if s.ImageMode() || s.opts.Docker || s.opts.GOOS != "linux" {
		return false
	}
	path := s.opts.CLICopy
	if path == "" {
		path = defaultCLICopy
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	paths, err := ResolveBinaryPaths(s.opts.Executable)
	if err != nil {
		return false
	}
	mine, _, err := files.SHA256(paths.Binary)
	if err != nil {
		return false
	}
	theirs, _, err := files.SHA256(path)
	if err != nil {
		return false
	}
	return mine != theirs
}
