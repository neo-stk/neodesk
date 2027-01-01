package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// bumpVersion is "bump-version": the product version lives in VERSION
// and is repeated in the files of versionRules. --verify checks that they
// all name VERSION's version, --sync writes it into those that drifted,
// and --patch, --release and --set X.Y.Z bump it everywhere. --release and
// --set make a release and open its section in CHANGELOG.md. --patch is
// the development build's bump after every push to main: it leaves the
// changelog alone, so entries stay under Unreleased until a release. A
// version may carry a pre-release suffix (3.6.0-rc.1, for a release
// candidate tagged v3.6.0-rc.1).
//
// Development builds are pre-releases of the next patch release,
// X.Y.Z-dev.N, so the in-app updater orders them before it (#1108):
// --patch makes 4.0.0 (or 4.0.0-rc.3) 4.0.1-dev.1 and 4.0.1-dev.7
// 4.0.1-dev.8, and the release 4.0.1 is newer than every 4.0.1-dev build
// and older than 4.0.2-dev.1. --set X.Y.Z-dev.N sets a development number
// without a changelog section. --list-paths prints
// the files a bump can write, for "git add" in the bump workflows.
func bumpVersion(root string, args []string, stdout, stderr io.Writer) int {
	b := versionBump{root: root, stdout: stdout, stderr: stderr, now: time.Now, getenv: os.Getenv}
	code, err := b.run(args)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return code
}

const bumpUsage = `Usage: go run ./cmd/repotool bump-version [--patch | --release | --set X.Y.Z[-suffix]] [--dry-run] [--verify] [--list-paths]

  --patch       Next development build: 4.0.0 or 4.0.0-rc.3 becomes 4.0.1-dev.1, 4.0.1-dev.7 becomes 4.0.1-dev.8; CHANGELOG.md stays as it is
  --release     Next feature release, year.release.fix: 27.1.3 becomes 27.2.0, the first one of 2028 is 28.1.0; opens its CHANGELOG.md section
  --set X.Y.Z   Set explicit version, or X.Y.Z-suffix for a pre-release (3.6.0-rc.1), and open its CHANGELOG.md section;
                a development number (X.Y.Z-dev.N) opens none
  --verify      Exit 1 if Tier 1/2 files disagree with VERSION
  --sync        Align drifted Tier 1/2 files to canonical VERSION (no bump)
  --list-paths  Print managed file paths (one per line) for CI git add
  --dry-run     Print planned version without writing files
`

// reDevelopment is a development build's version, X.Y.Z-dev.N.
var reDevelopment = regexp.MustCompile(`^\d+\.\d+\.\d+-dev\.(\d+)$`)

// nextDevelopment is the development build after major.minor.patch with
// suffix (empty, "-dev.N" or another pre-release such as "-rc.3"): the
// next dev number of the same patch, or the first of the next patch.
func nextDevelopment(major, minor, patch int, suffix string) string {
	if m := regexp.MustCompile(`^-dev\.(\d+)$`).FindStringSubmatch(suffix); m != nil {
		n, _ := strconv.Atoi(m[1])
		return fmt.Sprintf("%d.%d.%d-dev.%d", major, minor, patch, n+1)
	}
	return fmt.Sprintf("%d.%d.%d-dev.1", major, minor, patch+1)
}

// nextRelease is the next feature release after major.minor.patch with the
// pre-release suffix (empty, "-dev.N", "-rc.N"). Versions are YY.R.F: the
// release's year, its number in that year and the fix. The first release of
// a year is YY.1.0, and a candidate of YY.R.0 becomes YY.R.0.
func nextRelease(major, minor, patch int, suffix string, now time.Time) string {
	year := now.UTC().Year() % 100
	switch {
	case major < year:
		return fmt.Sprintf("%d.1.0", year)
	case patch == 0 && suffix != "":
		return fmt.Sprintf("%d.%d.0", major, minor)
	}
	return fmt.Sprintf("%d.%d.0", major, minor+1)
}

// reSemver is a version: X.Y.Z, with a pre-release suffix of semver's
// dot-separated identifiers (3.6.0-rc.1) or without.
var reSemver = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// versionRule is a file that carries the version: extract reads it (""
// when the file names none), apply writes another.
type versionRule struct {
	path    string
	extract func(content string) string
	apply   func(content, version string) string
}

var (
	reShellVersion      = regexp.MustCompile(`(?m)^VERSION="([^"]+)"`)
	rePowerShellVersion = regexp.MustCompile(`(?m)^\$script:VERSION = "([^"]+)"`)
	reLabelVersion      = regexp.MustCompile(`LABEL version="([^"]+)"`)
	reInstallVersion    = regexp.MustCompile(`NEODESK_VERSION="\$\{NEODESK_VERSION:-([^}]+)\}"`)
	reInstallBaseline   = regexp.MustCompile(`(Docker image tag / release baseline \(default: )[^)]+(\))`)
	reImageVersion      = regexp.MustCompile(`\$\{NEODESK_IMAGE_VERSION:-([^}]+)\}`)
	reChartAppVersion   = regexp.MustCompile(`(?m)^appVersion: "([^"]+)"`)
	reManifestVersion   = regexp.MustCompile(`app\.kubernetes\.io/version: "([^"]+)"`)
)

// versionRules are the files besides VERSION that name the version.
// README.md is not one of them: its version badge is a picture
// (docs/assets/badges/*/version.svg) that is redrawn by hand for a
// release. Nor are the quick-start compose files, whose image tag is
// "latest" unless NEODESK_IMAGE_TAG pins a release.
var versionRules = []versionRule{
	{path: "VERSION", extract: httpx.TrimJS, apply: wholeFile},
	{path: "install/neodesk.sh", extract: firstGroup(reShellVersion), apply: managerVersion(reShellVersion, `VERSION="%s"`)},
	{path: "install/neodesk.ps1", extract: firstGroup(rePowerShellVersion), apply: managerVersion(rePowerShellVersion, `$script:VERSION = "%s"`)},
	{path: "install/neodesk-docker.sh", extract: firstGroup(reShellVersion), apply: managerVersion(reShellVersion, `VERSION="%s"`)},
	{path: "docker/Dockerfile", extract: firstGroup(reLabelVersion), apply: replaceFirstOf(reLabelVersion, `LABEL version="%s"`)},
	{path: "docker/Dockerfile.server", extract: firstGroup(reLabelVersion), apply: replaceFirstOf(reLabelVersion, `LABEL version="%s"`)},
	{path: "install/install.sh", extract: firstGroup(reInstallVersion), apply: installVersion},
	{path: "docker/entrypoint.sh", extract: firstGroup(reImageVersion), apply: replaceFirstOf(reImageVersion, `${NEODESK_IMAGE_VERSION:-%s}`)},
	{path: "deploy/helm/neodesk/Chart.yaml", extract: firstGroup(reChartAppVersion), apply: replaceFirstOf(reChartAppVersion, `appVersion: "%s"`)},
	// Rendered from the chart (deploy/kubernetes/render.sh)
	{path: "deploy/kubernetes/neodesk.yaml", extract: firstGroup(reManifestVersion), apply: manifestVersion},
	{path: "deploy/kubernetes/monitoring.yaml", extract: firstGroup(reManifestVersion), apply: manifestVersion},
	{path: "neodesk-server/VERSION", extract: httpx.TrimJS, apply: wholeFile},
	{path: "neodesk-server/internal/productversion/VERSION", extract: httpx.TrimJS, apply: wholeFile},
}

const changelogPath = "CHANGELOG.md"

func wholeFile(_, version string) string { return version + "\n" }

func firstGroup(re *regexp.Regexp) func(string) string {
	return func(content string) string {
		if m := re.FindStringSubmatch(content); m != nil {
			return m[1]
		}
		return ""
	}
}

// managerVersion is the rule of the manager scripts: every copy of the
// version line and of the banner "NeoDesk Console Manager vX" changes.
func managerVersion(re *regexp.Regexp, line string) func(string, string) string {
	return func(content, version string) string {
		old := firstGroup(re)(content)
		if old == "" || old == version {
			return content
		}
		for _, pair := range [][2]string{
			{fmt.Sprintf(line, old), fmt.Sprintf(line, version)},
			{"NeoDesk Console Manager v" + old, "NeoDesk Console Manager v" + version},
		} {
			content = strings.ReplaceAll(content, pair[0], pair[1])
		}
		return content
	}
}

// replaceFirstOf changes the first text of the version (format with the
// old version) into the new one.
func replaceFirstOf(re *regexp.Regexp, text string) func(string, string) string {
	return func(content, version string) string {
		old := firstGroup(re)(content)
		if old == "" || old == version {
			return content
		}
		return strings.Replace(content, fmt.Sprintf(text, old), fmt.Sprintf(text, version), 1)
	}
}

// manifestVersion writes the version into every object's label.
func manifestVersion(content, version string) string {
	return reManifestVersion.ReplaceAllLiteralString(content, `app.kubernetes.io/version: "`+version+`"`)
}

// installVersion writes install.sh's default version and the one its help
// names, whatever they were.
func installVersion(content, version string) string {
	if loc := reInstallVersion.FindStringIndex(content); loc != nil {
		content = content[:loc[0]] + `NEODESK_VERSION="${NEODESK_VERSION:-` + version + `}"` + content[loc[1]:]
	}
	if m := reInstallBaseline.FindStringSubmatchIndex(content); m != nil {
		content = content[:m[0]] + content[m[2]:m[3]] + version + content[m[4]:m[5]] + content[m[1]:]
	}
	return content
}

// versionBump runs the command; now and getenv are the clock and the
// environment, which tests replace.
type versionBump struct {
	root           string
	stdout, stderr io.Writer
	now            func() time.Time
	getenv         func(string) string
}

func (b versionBump) run(args []string) (int, error) {
	dryRun := slices.Contains(args, "--dry-run")
	prefix := ""
	if dryRun {
		prefix = "[dry-run] "
	}

	if slices.Contains(args, "--list-paths") {
		for _, r := range versionRules {
			fmt.Fprintln(b.stdout, r.path)
		}
		fmt.Fprintln(b.stdout, changelogPath)
		return 0, nil
	}
	if slices.Contains(args, "--verify") {
		return b.verify()
	}
	if slices.Contains(args, "--sync") {
		canonical, err := b.canonical()
		if err != nil {
			return 1, err
		}
		changed, err := b.applyToFiles(canonical, dryRun)
		if err != nil {
			return 1, err
		}
		if len(changed) > 0 {
			fmt.Fprintf(b.stdout, "%sSynced drifted files to VERSION (%s):\n", prefix, canonical)
			for _, f := range changed {
				fmt.Fprintf(b.stdout, "  - %s\n", f)
			}
		} else {
			fmt.Fprintf(b.stdout, "%sAll Tier 1/2 files already match VERSION (%s).\n", prefix, canonical)
		}
		return 0, nil
	}

	next := ""
	// Only a release gets a section in the changelog
	release := !slices.Contains(args, "--patch")
	switch {
	case slices.Contains(args, "--patch"), slices.Contains(args, "--release"):
		canonical, err := b.canonical()
		if err != nil {
			return 1, err
		}
		m := reSemver.FindStringSubmatch(canonical)
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		patch, _ := strconv.Atoi(m[3])
		if slices.Contains(args, "--patch") {
			next = nextDevelopment(major, minor, patch, m[4])
		} else {
			next = nextRelease(major, minor, patch, m[4], b.now())
		}
	default:
		if i := slices.Index(args, "--set"); i >= 0 && i+1 < len(args) && args[i+1] != "" {
			next = httpx.TrimJS(args[i+1])
			if !reSemver.MatchString(next) {
				fmt.Fprintln(b.stderr, "Invalid --set version (expected X.Y.Z or X.Y.Z-suffix):", next)
				return 1, nil
			}
			// A development number is no release
			release = !reDevelopment.MatchString(next)
		}
	}
	if next == "" {
		fmt.Fprint(b.stdout, bumpUsage)
		return 1, nil
	}

	old, changed, err := b.apply(next, release, dryRun)
	if err != nil {
		return 1, err
	}
	fmt.Fprintf(b.stdout, "%sVersion %s → %s\n", prefix, old, next)
	if len(changed) > 0 {
		fmt.Fprintf(b.stdout, "%sUpdated files:\n", prefix)
		for _, f := range changed {
			fmt.Fprintf(b.stdout, "  - %s\n", f)
		}
	} else {
		fmt.Fprintf(b.stdout, "%sNo file changes required.\n", prefix)
	}
	return 0, nil
}

// canonical is the version in VERSION.
func (b versionBump) canonical() (string, error) {
	data, err := os.ReadFile(filepath.Join(b.root, "VERSION"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("VERSION file not found")
	}
	if err != nil {
		return "", err
	}
	version := httpx.TrimJS(string(data))
	if !reSemver.MatchString(version) {
		return "", fmt.Errorf("Invalid VERSION file content: %s", version)
	}
	return version, nil
}

// readRule is a rule's file, or false when it does not exist.
func (b versionBump) readRule(r versionRule) (string, bool, error) {
	data, err := os.ReadFile(filepath.Join(b.root, filepath.FromSlash(r.path)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	return string(data), err == nil, err
}

func (b versionBump) verify() (int, error) {
	canonical, err := b.canonical()
	if err != nil {
		return 1, err
	}
	var mismatches []string
	for _, r := range versionRules {
		content, ok, err := b.readRule(r)
		switch {
		case err != nil:
			return 1, err
		case !ok:
			mismatches = append(mismatches, fmt.Sprintf("  - %s: expected %s, got (missing file)", r.path, canonical))
		default:
			if v := r.extract(content); v != canonical {
				if v == "" {
					v = "(not found)"
				}
				mismatches = append(mismatches, fmt.Sprintf("  - %s: expected %s, got %s", r.path, canonical, v))
			}
		}
	}
	if len(mismatches) > 0 {
		fmt.Fprintf(b.stderr, "Version mismatch detected (canonical VERSION = %s):\n", canonical)
		for _, m := range mismatches {
			fmt.Fprintln(b.stderr, m)
		}
		return 1, nil
	}
	fmt.Fprintf(b.stdout, "All Tier 1/2 version files match VERSION (%s).\n", canonical)
	return 0, nil
}

// applyToFiles writes version into every rule's file that exists and
// names another one, and returns those files.
func (b versionBump) applyToFiles(version string, dryRun bool) ([]string, error) {
	var changed []string
	for _, r := range versionRules {
		content, ok, err := b.readRule(r)
		if err != nil {
			return changed, err
		}
		if !ok {
			continue
		}
		if updated := r.apply(content, version); updated != content {
			changed = append(changed, r.path)
			if !dryRun {
				if err := os.WriteFile(filepath.Join(b.root, filepath.FromSlash(r.path)), []byte(updated), 0o644); err != nil {
					return changed, err
				}
			}
		}
	}
	return changed, nil
}

// apply bumps to next: the files, then for a release CHANGELOG.md.
func (b versionBump) apply(next string, release, dryRun bool) (string, []string, error) {
	old, err := b.canonical()
	if err != nil {
		return "", nil, err
	}
	if old == next {
		fmt.Fprintf(b.stdout, "Version already %s; nothing to bump.\n", next)
		return old, nil, nil
	}
	changed, err := b.applyToFiles(next, dryRun)
	if err != nil {
		return old, changed, err
	}
	if !release {
		return old, changed, nil
	}
	updated, err := b.updateChangelog(old, next, dryRun)
	if err != nil {
		return old, changed, err
	}
	if updated {
		changed = append(changed, changelogPath)
	}
	return old, changed, nil
}

// releaseBefore is the tag of the release before HEAD, where a release's
// compare link starts: the version in VERSION is mostly a development
// build's, which has no tag. Without a release tag (or without git) it is
// the tag old would have.
func (b versionBump) releaseBefore(old string) string {
	cmd := exec.Command("git", "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", "HEAD")
	cmd.Dir = b.root
	if out, err := cmd.Output(); err == nil {
		if tag := strings.TrimSpace(string(out)); tag != "" {
			return tag
		}
	}
	return "v" + old
}

// updateChangelog turns the Unreleased section into the new version's
// (or adds one), adds its compare link at the end and opens a new
// Unreleased section. A changelog that has the version's section already
// stays as it is.
func (b versionBump) updateChangelog(old, next string, dryRun bool) (bool, error) {
	path := filepath.Join(b.root, changelogPath)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	content := string(data)
	today := b.now().UTC().Format("2006-01-02")
	const unreleased = "## [Unreleased]"
	section := "## [" + next + "]"
	if strings.Contains(content, section) {
		return false, nil
	}
	header := section + " — " + today
	if strings.Contains(content, unreleased) {
		content = strings.Replace(content, unreleased, header, 1)
	} else {
		content = header + "\n\n### Changed\n- Version bump to " + next + ".\n\n---\n\n" + content
	}
	// The compare link points at the repository the workflow runs in
	repository := b.getenv("GITHUB_REPOSITORY")
	if repository == "" {
		repository = "neo-stk/neodesk"
	}
	if !strings.Contains(content, "["+next+"]:") {
		content = strings.TrimRightFunc(content, httpx.IsJSSpace) + "\n[" + next + "]: https://github.com/" + repository + "/compare/" + b.releaseBefore(old) + "...v" + next + "\n"
	}
	content = "## [Unreleased]\n\n### Changed\n- _(none yet)_\n\n---\n\n" + content
	if !dryRun {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return false, err
		}
	}
	return true, nil
}
