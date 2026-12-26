package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// versionTree is a repository whose version files all name version, in
// the shapes the real files have.
func versionTree(v string) map[string]string {
	return map[string]string{
		"VERSION":                                        v + "\n",
		"install/neodesk.sh":                             "#!/bin/bash\n#   NeoDesk Console Manager v" + v + "\nVERSION=\"" + v + "\"\necho \"NeoDesk Console Manager v$VERSION\"\n",
		"install/neodesk.ps1":                            "<#\n    NeoDesk Console Manager v" + v + " - All-in-One\n#>\n$script:VERSION = \"" + v + "\"\n",
		"install/neodesk-docker.sh":                      "#   NeoDesk Console Manager v" + v + " (Docker)\nVERSION=\"" + v + "\"\n",
		"docker/Dockerfile":                              "FROM alpine\nLABEL version=\"" + v + "\"\n",
		"docker/Dockerfile.server":                       "FROM alpine\nLABEL version=\"" + v + "\"\n",
		"install/install.sh":                             "#   --version TAG   Docker image tag / release baseline (default: " + v + ")\nNEODESK_VERSION=\"${NEODESK_VERSION:-" + v + "}\"\n",
		"docker/entrypoint.sh":                           "echo \"  Version: ${NEODESK_IMAGE_VERSION:-" + v + "}\"\n",
		"deploy/helm/neodesk/Chart.yaml":                 "version: 0.1.0\nappVersion: \"" + v + "\"\n",
		"deploy/kubernetes/neodesk.yaml":                 "    app.kubernetes.io/version: \"" + v + "\"\n---\n    app.kubernetes.io/version: \"" + v + "\"\n",
		"deploy/kubernetes/monitoring.yaml":              "    app.kubernetes.io/version: \"" + v + "\"\n",
		"neodesk-server/VERSION":                         v + "\n",
		"neodesk-server/internal/productversion/VERSION": v + "\n",
		"CHANGELOG.md": "## [Unreleased]\n\n### Changed\n- _(none yet)_\n\n---\n\n## [" + v + "] — 2026-11-21\n\n- x\n\n" +
			"[" + v + "]: https://github.com/neo-stk/neodesk/compare/v3.5.269...v" + v + "\n",
	}
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name := range versionTree("") {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err == nil {
			out[name] = string(data)
		}
	}
	return out
}

// Half past midnight in Berlin is still the day before in UTC
var bumpDay = time.Date(2026, 11, 23, 0, 30, 0, 0, time.FixedZone("CET", 3600))

// runBump runs bump-version on root with a fixed clock and environment.
func runBump(root string, env map[string]string, args ...string) result {
	var out, errOut bytes.Buffer
	b := versionBump{root: root, stdout: &out, stderr: &errOut, now: func() time.Time { return bumpDay }, getenv: func(k string) string { return env[k] }}
	code, err := b.run(args)
	if err != nil {
		errOut.WriteString("Error: " + err.Error() + "\n")
		code = 1
	}
	return result{code, out.String(), errOut.String()}
}

func TestBumpVersionVerify(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	runBump(root, nil, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (3.5.270).\n", "")
	runCommand(bumpVersion, root, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (3.5.270).\n", "")

	writeTree(t, root, map[string]string{
		"docker/Dockerfile":         "LABEL version=\"3.5.1\"\n",
		"install/neodesk.ps1":       "$script:VERSION = \"3.5.2\"\n",
		"install/neodesk-docker.sh": "  VERSION=\"3.5.3\"\n",
		"neodesk-server/VERSION":    "  3.5.270 \n",
		// README.md and the quick-start compose files are not version files
		"README.md": "img.shields.io/badge/version-1.0.0-blue",
		"install/docker-compose.quick.single.yml": "image: x:${NEODESK_IMAGE_TAG:-latest}\n",
	})
	if err := os.Remove(filepath.Join(root, "install/install.sh")); err != nil {
		t.Fatal(err)
	}
	runBump(root, nil, "--verify").want(t, 1, "", "Version mismatch detected (canonical VERSION = 3.5.270):\n"+
		"  - install/neodesk.ps1: expected 3.5.270, got 3.5.2\n"+
		"  - install/neodesk-docker.sh: expected 3.5.270, got (not found)\n"+
		"  - docker/Dockerfile: expected 3.5.270, got 3.5.1\n"+
		"  - install/install.sh: expected 3.5.270, got (missing file)\n")
}

func TestBumpVersionPatch(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	runBump(root, nil, "--patch").want(t, 0, "Version 3.5.270 → 3.5.271-dev.1\nUpdated files:\n"+
		"  - VERSION\n  - install/neodesk.sh\n  - install/neodesk.ps1\n  - install/neodesk-docker.sh\n  - docker/Dockerfile\n  - docker/Dockerfile.server\n"+
		"  - install/install.sh\n  - docker/entrypoint.sh\n  - deploy/helm/neodesk/Chart.yaml\n  - deploy/kubernetes/neodesk.yaml\n  - deploy/kubernetes/monitoring.yaml\n  - neodesk-server/VERSION\n  - neodesk-server/internal/productversion/VERSION\n", "")
	got := readTree(t, root)
	want := versionTree("3.5.271-dev.1")
	// The development build's bump opens no section in the changelog: what
	// is under Unreleased stays there until a release
	want["CHANGELOG.md"] = versionTree("3.5.270")["CHANGELOG.md"]
	for name, text := range want {
		if got[name] != text {
			t.Errorf("%s:\n%q\nwant:\n%q", name, got[name], text)
		}
	}
	runBump(root, nil, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (3.5.271-dev.1).\n", "")

	// Entries written under Unreleased survive any number of these bumps
	entries := "## [Unreleased]\n\n### Fixed\n- a\n\n---\n\n## [3.5.270] — 2026-11-21\n\n- x\n"
	writeTree(t, root, map[string]string{"CHANGELOG.md": entries})
	for range 3 {
		if r := runBump(root, nil, "--patch"); r.code != 0 || strings.Contains(r.stdout, "CHANGELOG") {
			t.Fatalf("got %+v", r)
		}
	}
	if got := readTree(t, root); got["VERSION"] != "3.5.271-dev.4\n" || got["CHANGELOG.md"] != entries {
		t.Errorf("after three bumps: VERSION %q, changelog:\n%q", got["VERSION"], got["CHANGELOG.md"])
	}
}

// A release (--set, --release) turns Unreleased into its section, with
// today's date (UTC) and the compare link, and opens a new Unreleased.
func TestBumpVersionReleaseOpensItsSection(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	runBump(root, nil, "--set", "3.5.271").want(t, 0, "Version 3.5.270 → 3.5.271\nUpdated files:\n"+
		"  - VERSION\n  - install/neodesk.sh\n  - install/neodesk.ps1\n  - install/neodesk-docker.sh\n  - docker/Dockerfile\n  - docker/Dockerfile.server\n"+
		"  - install/install.sh\n  - docker/entrypoint.sh\n  - deploy/helm/neodesk/Chart.yaml\n  - deploy/kubernetes/neodesk.yaml\n  - deploy/kubernetes/monitoring.yaml\n  - neodesk-server/VERSION\n  - neodesk-server/internal/productversion/VERSION\n"+
		"  - CHANGELOG.md\n", "")
	want := "## [Unreleased]\n\n### Changed\n- _(none yet)_\n\n---\n\n" +
		"## [3.5.271] — 2026-11-22\n\n### Changed\n- _(none yet)_\n\n---\n\n## [3.5.270] — 2026-11-21\n\n- x\n\n" +
		"[3.5.270]: https://github.com/neo-stk/neodesk/compare/v3.5.269...v3.5.270\n" +
		"[3.5.271]: https://github.com/neo-stk/neodesk/compare/v3.5.270...v3.5.271\n"
	if got := readTree(t, root)["CHANGELOG.md"]; got != want {
		t.Errorf("changelog:\n%q\nwant:\n%q", got, want)
	}
}

func TestBumpVersionReleaseInAFork(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	r := runBump(root, map[string]string{"GITHUB_REPOSITORY": "someone/fork"}, "--release")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Version 3.5.270 → 26.1.0\n") {
		t.Fatalf("got %+v", r)
	}
	if got := readTree(t, root)["CHANGELOG.md"]; !strings.HasSuffix(got, "\n[26.1.0]: https://github.com/someone/fork/compare/v3.5.270...v26.1.0\n") {
		t.Errorf("changelog:\n%s", got)
	}
}

func TestBumpVersionManagerScripts(t *testing.T) {
	root := t.TempDir()
	tree := versionTree("3.5.270")
	// Every version line and banner of a manager script changes; only the
	// first label, default and image version of the others do
	tree["install/neodesk.sh"] = "VERSION=\"3.5.270\"\nVERSION=\"3.5.270\"\n# NeoDesk Console Manager v3.5.270 x Console Manager v3.5.270\n"
	tree["docker/Dockerfile"] = "LABEL version=\"3.5.270\"\nLABEL version=\"3.5.270\"\n"
	tree["install/install.sh"] = "#   --version TAG  Docker image tag / release baseline (default: 3.5.270)\nNEODESK_VERSION=\"${NEODESK_VERSION:-3.5.270}\"\nNEODESK_VERSION=\"${NEODESK_VERSION:-3.5.270}\"\n"
	tree["docker/entrypoint.sh"] = "a ${NEODESK_IMAGE_VERSION:-3.5.270} b ${NEODESK_IMAGE_VERSION:-3.5.270}\n"
	writeTree(t, root, tree)
	if r := runBump(root, nil, "--set", "4.0.0"); r.code != 0 {
		t.Fatalf("got %+v", r)
	}
	got := readTree(t, root)
	for name, want := range map[string]string{
		"install/neodesk.sh":   "VERSION=\"4.0.0\"\nVERSION=\"4.0.0\"\n# NeoDesk Console Manager v4.0.0 x Console Manager v3.5.270\n",
		"docker/Dockerfile":    "LABEL version=\"4.0.0\"\nLABEL version=\"3.5.270\"\n",
		"install/install.sh":   "#   --version TAG  Docker image tag / release baseline (default: 4.0.0)\nNEODESK_VERSION=\"${NEODESK_VERSION:-4.0.0}\"\nNEODESK_VERSION=\"${NEODESK_VERSION:-3.5.270}\"\n",
		"docker/entrypoint.sh": "a ${NEODESK_IMAGE_VERSION:-4.0.0} b ${NEODESK_IMAGE_VERSION:-3.5.270}\n",
	} {
		if got[name] != want {
			t.Errorf("%s:\n%q\nwant:\n%q", name, got[name], want)
		}
	}
}

func TestBumpVersionSync(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	runBump(root, nil, "--sync").want(t, 0, "All Tier 1/2 files already match VERSION (3.5.270).\n", "")

	writeTree(t, root, map[string]string{"docker/Dockerfile": "LABEL version=\"3.5.1\"\n", "neodesk-server/VERSION": "  3.5.270 \n"})
	runBump(root, nil, "--sync", "--dry-run").want(t, 0, "[dry-run] Synced drifted files to VERSION (3.5.270):\n  - docker/Dockerfile\n  - neodesk-server/VERSION\n", "")
	if got := readTree(t, root)["docker/Dockerfile"]; got != "LABEL version=\"3.5.1\"\n" {
		t.Errorf("a dry run wrote %q", got)
	}
	runBump(root, nil, "--sync").want(t, 0, "Synced drifted files to VERSION (3.5.270):\n  - docker/Dockerfile\n  - neodesk-server/VERSION\n", "")
	got := readTree(t, root)
	if got["docker/Dockerfile"] != "LABEL version=\"3.5.270\"\n" || got["neodesk-server/VERSION"] != "3.5.270\n" || got["CHANGELOG.md"] != versionTree("3.5.270")["CHANGELOG.md"] {
		t.Errorf("synced: %q %q", got["docker/Dockerfile"], got["neodesk-server/VERSION"])
	}
}

func TestBumpVersionArguments(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.270"))
	runBump(root, nil, "--list-paths", "--verify").want(t, 0, "VERSION\ninstall/neodesk.sh\ninstall/neodesk.ps1\ninstall/neodesk-docker.sh\ndocker/Dockerfile\ndocker/Dockerfile.server\n"+
		"install/install.sh\ndocker/entrypoint.sh\ndeploy/helm/neodesk/Chart.yaml\ndeploy/kubernetes/neodesk.yaml\ndeploy/kubernetes/monitoring.yaml\nneodesk-server/VERSION\nneodesk-server/internal/productversion/VERSION\nCHANGELOG.md\n", "")
	runBump(root, nil, "--set", "4.0").want(t, 1, "", "Invalid --set version (expected X.Y.Z or X.Y.Z-suffix): 4.0\n")
	runBump(root, nil, "--set", "4.0.0-").want(t, 1, "", "Invalid --set version (expected X.Y.Z or X.Y.Z-suffix): 4.0.0-\n")
	runBump(root, nil, "--set").want(t, 1, bumpUsage, "")
	runBump(root, nil).want(t, 1, bumpUsage, "")
	runBump(root, nil, "--fast").want(t, 1, bumpUsage, "")
	// --patch goes before --release and --set
	if r := runBump(root, nil, "--dry-run", "--set", "9.9.9", "--release", "--patch"); !strings.HasPrefix(r.stdout, "[dry-run] Version 3.5.270 → 3.5.271-dev.1\n") {
		t.Errorf("got %+v", r)
	}
	runBump(root, nil, "--set", " 3.5.270 ").want(t, 0, "Version already 3.5.270; nothing to bump.\nVersion 3.5.270 → 3.5.270\nNo file changes required.\n", "")
	if got := readTree(t, root); got["VERSION"] != "3.5.270\n" || got["CHANGELOG.md"] != versionTree("3.5.270")["CHANGELOG.md"] {
		t.Error("a dry run or a bump to the same version wrote files")
	}
}

// A release candidate: --set takes 3.6.0-rc.1 and writes it into every
// version file, --verify passes on it (Version Verify), and the next
// --patch (Version Bump) makes the first development build of the next
// patch, 3.6.1-dev.1 (#1108; L235 made it 3.6.1).
func TestBumpVersionReleaseCandidate(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("3.5.272"))
	if r := runBump(root, nil, "--set", "3.6.0-rc.1"); r.code != 0 || !strings.HasPrefix(r.stdout, "Version 3.5.272 → 3.6.0-rc.1\n") {
		t.Fatalf("--set 3.6.0-rc.1: %+v", r)
	}
	got := readTree(t, root)
	for name, text := range versionTree("3.6.0-rc.1") {
		if name != "CHANGELOG.md" && got[name] != text {
			t.Errorf("%s:\n%q\nwant:\n%q", name, got[name], text)
		}
	}
	if !strings.Contains(got["CHANGELOG.md"], "## [3.6.0-rc.1] — 2026-11-22") ||
		!strings.HasSuffix(got["CHANGELOG.md"], "[3.6.0-rc.1]: https://github.com/neo-stk/neodesk/compare/v3.5.272...v3.6.0-rc.1\n") {
		t.Errorf("changelog:\n%s", got["CHANGELOG.md"])
	}
	runBump(root, nil, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (3.6.0-rc.1).\n", "")
	runBump(root, nil, "--sync").want(t, 0, "All Tier 1/2 files already match VERSION (3.6.0-rc.1).\n", "")
	if r := runBump(root, nil, "--patch"); r.code != 0 || !strings.HasPrefix(r.stdout, "Version 3.6.0-rc.1 → 3.6.1-dev.1\n") {
		t.Fatalf("--patch after the candidate: %+v", r)
	}
	runBump(root, nil, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (3.6.1-dev.1).\n", "")
}

// The year starts a new count, by UTC
func TestNextRelease(t *testing.T) {
	in2027 := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	newYearInBerlin := time.Date(2028, 1, 1, 0, 30, 0, 0, time.FixedZone("CET", 3600))
	for _, c := range []struct {
		major, minor, patch int
		suffix              string
		now                 time.Time
		want                string
	}{
		{4, 3, 2, "-dev.2", in2027, "27.1.0"},
		{27, 1, 0, "", in2027, "27.2.0"},
		{27, 1, 4, "-dev.9", in2027, "27.2.0"},
		{27, 2, 0, "-rc.1", in2027, "27.2.0"},
		{27, 9, 1, "", in2027, "27.10.0"},
		{27, 9, 1, "", newYearInBerlin, "27.10.0"},
		{27, 9, 1, "", newYearInBerlin.AddDate(0, 0, 1), "28.1.0"},
	} {
		if got := nextRelease(c.major, c.minor, c.patch, c.suffix, c.now); got != c.want {
			t.Errorf("after %d.%d.%d%s on %s: %s, want %s", c.major, c.minor, c.patch, c.suffix, c.now, got, c.want)
		}
	}
}

func TestBumpVersionChangelog(t *testing.T) {
	for name, c := range map[string]struct{ before, after string }{
		"no unreleased section": {
			"# Changelog\n\n## [3.5.270] — 2026-11-21\n- x\n\n\n  \n",
			"## [Unreleased]\n\n### Changed\n- _(none yet)_\n\n---\n\n## [3.5.271] — 2026-11-22\n\n### Changed\n- Version bump to 3.5.271.\n\n---\n\n# Changelog\n\n## [3.5.270] — 2026-11-21\n- x\n" +
				"[3.5.271]: https://github.com/neo-stk/neodesk/compare/v3.5.270...v3.5.271\n",
		},
		"the section exists": {
			"## [Unreleased]\n\n## [3.5.271] — 2026-11-22\n",
			"## [Unreleased]\n\n## [3.5.271] — 2026-11-22\n",
		},
		"the section exists with an earlier date": {
			"## [Unreleased]\n\n## [3.5.271] — 2026-11-20\n",
			"## [Unreleased]\n\n## [3.5.271] — 2026-11-20\n",
		},
		"the link exists, two unreleased sections": {
			"## [Unreleased]\n\n- a\n\n## [Unreleased]\n\n[3.5.271]: https://example.test\n",
			"## [Unreleased]\n\n### Changed\n- _(none yet)_\n\n---\n\n## [3.5.271] — 2026-11-22\n\n- a\n\n## [Unreleased]\n\n[3.5.271]: https://example.test\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tree := versionTree("3.5.270")
			tree["CHANGELOG.md"] = c.before
			writeTree(t, root, tree)
			r := runBump(root, nil, "--set", "3.5.271")
			if got := readTree(t, root)["CHANGELOG.md"]; got != c.after {
				t.Errorf("changelog:\n%q\nwant:\n%q", got, c.after)
			}
			if listed := strings.Contains(r.stdout, "  - CHANGELOG.md\n"); listed != (c.before != c.after) {
				t.Errorf("CHANGELOG.md listed %v:\n%s", listed, r.stdout)
			}
		})
	}

	// Without a changelog the files are bumped all the same
	root := t.TempDir()
	tree := versionTree("3.5.270")
	delete(tree, "CHANGELOG.md")
	writeTree(t, root, tree)
	if r := runBump(root, nil, "--patch"); r.code != 0 || strings.Contains(r.stdout, "CHANGELOG") || readTree(t, root)["VERSION"] != "3.5.271-dev.1\n" {
		t.Errorf("got %+v", r)
	}
}

func TestBumpVersionNeedsAVersionFile(t *testing.T) {
	root := t.TempDir()
	runCommand(bumpVersion, root, "--verify").want(t, 1, "", "Error: VERSION file not found\n")
	writeTree(t, root, map[string]string{"VERSION": "v3\n"})
	runCommand(bumpVersion, root, "--patch").want(t, 1, "", "Error: Invalid VERSION file content: v3\n")
	runCommand(bumpVersion, root, "--list-paths").want(t, 0, strings.Join(append(rulePaths(), "CHANGELOG.md"), "\n")+"\n", "")
}

func rulePaths() []string {
	var out []string
	for _, r := range versionRules {
		out = append(out, r.path)
	}
	return out
}

func TestBumpVersionOnTheRepository(t *testing.T) {
	r := runCommand(bumpVersion, repoRoot(t), "--verify")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "All Tier 1/2 version files match VERSION (") {
		t.Errorf("got %+v", r)
	}
}

// Development builds are pre-releases of the next patch (#1108): after a
// release --patch counts 4.0.1-dev.1, 4.0.1-dev.2; --set of a development
// number opens no changelog section; the release 4.0.1 opens its section
// and the next --patch starts 4.0.2-dev.1.
func TestBumpVersionDevelopmentBuilds(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("4.0.0"))
	unreleased := versionTree("4.0.0")["CHANGELOG.md"]
	for _, step := range []struct {
		args     []string
		from, to string
	}{
		{[]string{"--patch"}, "4.0.0", "4.0.1-dev.1"},
		{[]string{"--patch"}, "4.0.1-dev.1", "4.0.1-dev.2"},
		{[]string{"--set", "4.0.1-dev.9"}, "4.0.1-dev.2", "4.0.1-dev.9"},
		{[]string{"--patch"}, "4.0.1-dev.9", "4.0.1-dev.10"},
	} {
		r := runBump(root, nil, step.args...)
		if r.code != 0 || !strings.HasPrefix(r.stdout, "Version "+step.from+" → "+step.to+"\n") || strings.Contains(r.stdout, "CHANGELOG") {
			t.Fatalf("%v: %+v", step.args, r)
		}
		if got := readTree(t, root); got["VERSION"] != step.to+"\n" || got["CHANGELOG.md"] != unreleased {
			t.Fatalf("%v: VERSION %q, the changelog changed: %v", step.args, got["VERSION"], got["CHANGELOG.md"] != unreleased)
		}
	}
	runBump(root, nil, "--verify").want(t, 0, "All Tier 1/2 version files match VERSION (4.0.1-dev.10).\n", "")
	if r := runBump(root, nil, "--set", "4.0.1"); r.code != 0 || !strings.HasPrefix(r.stdout, "Version 4.0.1-dev.10 → 4.0.1\n") {
		t.Fatalf("--set 4.0.1: %+v", r)
	}
	if got := readTree(t, root)["CHANGELOG.md"]; !strings.Contains(got, "## [4.0.1] — ") {
		t.Errorf("the release opened no section:\n%s", got)
	}
	if r := runBump(root, nil, "--patch"); r.code != 0 || !strings.HasPrefix(r.stdout, "Version 4.0.1 → 4.0.2-dev.1\n") {
		t.Fatalf("--patch after 4.0.1: %+v", r)
	}
}

// A release's compare link starts at the release before it, not at the
// development build main is at, which has no tag (#1106).
func TestBumpVersionComparesWithTheLastRelease(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, versionTree("4.0.0-rc.3"))
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "release")
	git("tag", "v4.0.0-rc.3")
	git("tag", "client-9.9.9")
	if r := runBump(root, nil, "--patch"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	git("commit", "-qam", "development build")
	if r := runBump(root, nil, "--set", "4.0.0"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	want := "\n[4.0.0]: https://github.com/neo-stk/neodesk/compare/v4.0.0-rc.3...v4.0.0\n"
	if got := readTree(t, root)["CHANGELOG.md"]; !strings.HasSuffix(got, want) {
		t.Errorf("changelog:\n%s\nwant it to end with %s", got, want)
	}
}
