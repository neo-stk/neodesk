package ndcli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/versions"
)

// The server names its version on the answers to API token requests
// (X-NeoDesk-Version). A command line older than the server says so on
// stderr, once per pair of versions: the pair it told about last is kept
// in the config folder (neodesk/version-notice). On a Linux host install
// that is the root-owned copy after an update from the console, which
// `sudo neodesk-setup --update` brings up to date. Without a usable config
// folder it says so once per run. Development builds and answers without
// a version say nothing.

const versionHeader = "X-NeoDesk-Version"

// setupCommand is the Linux installer's manager, which also updates the
// command line's copy.
const setupCommand = "/usr/local/sbin/neodesk-setup"

// releaseVersion is a version X.Y.Z with an optional pre-release suffix.
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?$`)

// olderVersion reports whether a is an older release than b; false when
// either is no release version.
func olderVersion(a, b string) bool {
	return releaseVersion.MatchString(a) && releaseVersion.MatchString(b) && versions.Compare(a, b) < 0
}

// noteServerVersion tells once when the command line is older than the
// server that answered.
func (c *conn) noteServerVersion(server string) {
	if c.env == nil || c.versionNoted || server == "" || !olderVersion(c.env.Version, server) {
		return
	}
	c.versionNoted = true
	pair := c.env.Version + " " + server
	var state string
	if dir, err := c.env.UserConfigDir(); err == nil {
		state = filepath.Join(dir, "neodesk", "version-notice")
		if data, err := os.ReadFile(state); err == nil && strings.TrimSpace(string(data)) == pair {
			return
		}
	}
	advice := "update it to the server's version"
	if _, err := os.Stat(setupCommand); err == nil {
		advice = "update it on this server with: sudo neodesk-setup --update"
	}
	fmt.Fprintf(c.env.Stderr, "neodesk: this command line (%s) is older than the server (%s): %s\n", c.env.Version, server, advice)
	if state != "" && os.MkdirAll(filepath.Dir(state), 0o700) == nil {
		_ = os.WriteFile(state, []byte(pair+"\n"), 0o600)
	}
}
