package updater

import (
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/versions"
)

// Channels and their branches. UPDATE_GITHUB_BRANCH holds the branch.
const (
	ChannelStable      = "stable"
	ChannelDevelopment = "development"
	BranchStable       = "main"
	BranchDevelopment  = "dev"
)

// ChannelOf maps a branch to its channel: "dev" is development,
// everything else stable (branchToChannel).
func ChannelOf(branch string) string {
	if branch == BranchDevelopment {
		return ChannelDevelopment
	}
	return ChannelStable
}

// BranchOf maps a channel to its branch, "" for an unknown channel.
func BranchOf(channel string) string {
	switch channel {
	case ChannelStable:
		return BranchStable
	case ChannelDevelopment:
		return BranchDevelopment
	}
	return ""
}

// ChannelLabel is the name the panel shows for a channel.
func ChannelLabel(channel string) string {
	switch channel {
	case ChannelStable:
		return "Stable"
	case ChannelDevelopment:
		return "Development"
	}
	return channel
}

// CompareVersions compares two versions X.Y.Z[-suffix]: -1, 0 or 1. A
// version with a suffix comes before the same version without one; two
// suffixes compare as semver orders pre-releases, identifier by
// identifier, numbers as numbers (rc.9 before rc.10). A version that is
// not of that form (a development build's "dev") comes before every
// version that is.
func CompareVersions(a, b string) int {
	okA, okB := reVersion.MatchString(a), reVersion.MatchString(b)
	switch {
	case !okA && !okB:
		return strings.Compare(a, b)
	case !okA:
		return -1
	case !okB:
		return 1
	}
	return versions.Compare(a, b)
}

// reVersionLine reads what "neodesk-server -version" prints:
// "neodesk-server 3.6.0 (built 2026-11-18, commit <hex>)". Builds
// without a commit leave ", commit ..." out.
var reVersionLine = regexp.MustCompile(`^neodesk-server (\S+) \(built [^,)]*(?:, commit ([0-9a-f]{7,40}))?\)\s*$`)

// ParseVersionOutput reads the version and the commit from the output of
// -version. ok is false when the output is not that line.
func ParseVersionOutput(out string) (ver, commit string, ok bool) {
	m := reVersionLine.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// AssetName is the name of the binary for a platform:
// neodesk-server-<goos>-<arch>, with armv7 for 32-bit ARM and ".exe"
// on Windows.
func AssetName(goos, goarch string) string {
	arch := goarch
	if goarch == "arm" {
		arch = "armv7"
	}
	name := Product + "-" + goos + "-" + arch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// shaMatches is the updater's rule for "the same commit": equal, or one
// starts with the first seven characters of the other, ignoring case
// (updateResultStore.shaMatches).
func shaMatches(a, b string) bool {
	left, right := strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if left == "" || right == "" {
		return false
	}
	return left == right || strings.HasPrefix(left, ShortSHA(right)) || strings.HasPrefix(right, ShortSHA(left))
}

// ShortSHA is the first seven characters of a commit.
func ShortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// reSHA is what the routes accept as a commit: 7 to 40 hex digits.
var reSHA = regexp.MustCompile(`^(?i)[0-9a-f]{7,40}$`)

// ValidSHA reports a commit as the routes accept it.
func ValidSHA(s string) bool { return reSHA.MatchString(s) }
