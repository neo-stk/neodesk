package onboard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// runInstallScript runs the invite's Linux install script with stand-ins
// for the system's commands, which write their arguments to a log, and
// returns the log. installed is the version of NeoDesk the system has
// ("" for none), offered the one of the downloaded package; manager is
// apt-get, dnf or zypper.
func runInstallScript(t *testing.T, manager, installed, offered string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "log")
	state := filepath.Join(dir, "installed")
	if err := os.WriteFile(state, []byte(installed), 0o644); err != nil {
		t.Fatal(err)
	}
	// The tools the script needs beside the stand-ins; nothing else of the
	// system, so its own package manager is not found
	for _, tool := range []string{"mktemp", "chmod", "rm", "cat", "grep"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skip("no " + tool)
		}
		if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// down is what the stand-ins count as a downgrade: 1.5.0 to 1.5.0~rc.6
	const down = `down() { [ -s "$STATE" ] && [ "$(cat "$STATE")" != "$OFFERED" ] && case "$OFFERED" in *~*) true ;; *) false ;; esac; }`
	stub := func(name, body string) {
		script := "#!/bin/sh\nLOG='" + logFile + "'\nSTATE='" + state + "'\nOFFERED='" + offered + "'\n" + down + "\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("id", `echo 0`)
	stub("uname", `if [ "${1:-}" = -s ]; then echo Linux; else echo x86_64; fi`)
	stub("curl", `while [ $# -gt 1 ]; do [ "$1" = -o ] && : > "$2"; shift; done`)
	stub("neodesk", `echo "neodesk $*" >> "$LOG"`)
	// A package manager that installs what it is told, and refuses a
	// downgrade or does nothing for the same version the way apt and dnf do
	// without the flags that allow it
	stub("rpm", `for a in "$@"; do [ "$a" = '%{NAME}' ] && { printf neodesk; exit 0; }; done
case "$*" in
	*-qp*) printf 'neodesk-%s' "$OFFERED" ;;
	*-q*) [ -s "$STATE" ] && printf 'neodesk-%s' "$(cat "$STATE")" || exit 1 ;;
esac`)
	switch manager {
	case "apt-get":
		stub("apt-get", `echo "apt-get $*" >> "$LOG"
[ "$1" != update ] || exit 0
case " $* " in *" --allow-downgrades "*) ;; *) down && { echo "downgrade refused" >> "$LOG"; exit 100; } ;; esac
case " $* " in *" --reinstall "*) ;; *) [ "$(cat "$STATE")" = "$OFFERED" ] && { echo "already the newest version" >> "$LOG"; exit 0; } ;; esac
printf '%s' "$OFFERED" > "$STATE"`)
	case "dnf":
		stub("dnf", `echo "dnf $*" >> "$LOG"
case "$1" in
	install) down && { echo "higher version installed" >> "$LOG"; exit 0; }
		[ "$(cat "$STATE")" = "$OFFERED" ] && { echo "already installed" >> "$LOG"; exit 0; } ;;
esac
printf '%s' "$OFFERED" > "$STATE"`)
	case "zypper":
		stub("zypper", `echo "zypper $*" >> "$LOG"
case " $* " in *" --oldpackage "*) ;; *) down && exit 1 ;; esac
case " $* " in *" --force "*) ;; *) [ "$(cat "$STATE")" = "$OFFERED" ] && exit 0 ;; esac
printf '%s' "$OFFERED" > "$STATE"`)
	}
	// A NeoDesk on the machine that runs the test stays out of it
	script := systemPath.ReplaceAllString(InstallScript("http://10.10.10.74:5000", "ABCD2345"), "${1}"+dir+"${2}")
	cmd := exec.Command(sh, "-c", script)
	cmd.Env = []string{"PATH=" + bin, "HOME=" + dir}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s from %q to %q: %v\n%s", manager, installed, offered, err, out)
	}
	got, _ := os.ReadFile(state)
	if string(got) != offered {
		t.Errorf("%s from %q to %q: %q is installed", manager, installed, offered, got)
	}
	log, _ := os.ReadFile(logFile)
	if !strings.Contains(string(log), "neodesk --join http://10.10.10.74:5000/join/ABCD2345") {
		t.Errorf("%s: the computer did not join:\n%s", manager, log)
	}
	return string(log)
}

// TestTheInviteInstallsTheOfferedPackageWhateverIsThere: a computer with
// client rc.4 (version 1.5.0) gets the later 1.5.0~rc.6, which apt and
// dnf see as a downgrade, and the same version is installed again; a new
// computer and an upgrade work as before (L420).
func TestTheInviteInstallsTheOfferedPackageWhateverIsThere(t *testing.T) {
	for _, manager := range []string{"apt-get", "dnf", "zypper"} {
		for _, c := range []struct{ installed, offered string }{
			{"", "1.5.0~rc.6"},
			{"1.5.0", "1.5.0~rc.6"},
			{"1.5.0", "1.5.0"},
			{"1.4.6", "1.5.0"},
		} {
			runInstallScript(t, manager, c.installed, c.offered)
		}
	}
}

func TestInstallScriptDesktopLinux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	t.Run("desktop skips tar.gz and appends app=desktop", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		logFile := filepath.Join(dir, "log")
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"mktemp", "chmod", "rm", "grep"} {
			path, err := exec.LookPath(tool)
			if err != nil {
				t.Skip("no " + tool)
			}
			if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
		stub := func(name, body string) {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		stub("id", `echo 0`)
		stub("uname", `if [ "${1:-}" = -s ]; then echo Linux; else echo x86_64; fi`)
		stub("curl", `out=""
url=""
while [ $# -gt 0 ]; do
	if [ "$1" = -o ]; then out="$2"; shift 2; continue; fi
	url="$1"
	shift
done
echo "curl $url" >> '`+logFile+`'
: > "$out"`)
		stub("apt-get", `echo "apt-get $*" >> '`+logFile+`'`)
		stub("neodesk", `echo "neodesk $*" >> '`+logFile+`'`)

		cmd := exec.Command(sh, "-c", InstallScriptForApp("https://desk.example.com", "ABCD2345", "desktop"))
		cmd.Env = []string{"PATH=" + bin, "HOME=" + dir}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install desktop linux: %v\n%s", err, out)
		}
		logBytes, _ := os.ReadFile(logFile)
		log := string(logBytes)
		if !strings.Contains(log, "os=linux&arch=x64&format=deb&app=desktop") || strings.Contains(log, "format=tar.gz") {
			t.Errorf("unexpected desktop linux log:\n%s", log)
		}
	})
}

func TestInstallScriptMacOS(t *testing.T) {
	script := InstallScript("https://desk.example.com", "ABCD2345")
	for _, want := range []string{
		"Darwin)",
		"os=macos&arch=$arch&format=dmg$APP_QUERY",
		`hdiutil attach -nobrowse -quiet -mountpoint "$mnt" "$dmg"`,
		`/Applications/$bundle`,
		`hdiutil detach -quiet "$mnt"`,
		`"$bin" --join "$BASE/join/$CODE"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("macOS script lacks %q", want)
		}
	}
	desktop := InstallScriptForApp("https://desk.example.com", "ABCD2345", "desktop")
	if !strings.Contains(desktop, "APP='desktop'") || !strings.Contains(desktop, "APP_QUERY='&app=desktop'") {
		t.Errorf("desktop script lacks desktop app query")
	}
}

// The Mac's line installs the app the disk image has, under its own name:
// Companion, Desktop, or Desktop as it was called in older releases.
func TestTheInviteInstallsTheAppOfTheDiskImage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for name, app := range map[string]string{"NeoDesk Companion": "", "NeoDesk Desktop": "desktop", "NeoDesk": "desktop"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin, logFile := filepath.Join(dir, "bin"), filepath.Join(dir, "log")
			for _, d := range []string{bin, filepath.Join(dir, "Applications")} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, tool := range []string{"mktemp", "mkdir", "rm", "cp", "find", "head", "chmod"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skip("no " + tool)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			for tool, body := range map[string]string{
				"uname": `if [ "${1:-}" = -s ]; then echo Darwin; else echo arm64; fi`,
				"curl":  `echo "curl $*" >> '` + logFile + `'`,
				// attach puts the app where the script mounts the image
				"hdiutil": `[ "$1" = attach ] || exit 0
app="$5/` + name + `.app/Contents/MacOS"
mkdir -p "$app"
printf '#!/bin/sh\necho "$0 $*" >> "` + logFile + `"\n' > "$app/` + name + `"
chmod 755 "$app/` + name + `"`,
			} {
				if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(InstallScriptForApp("https://desk.example.com", "ABCD2345", app), "/Applications/", dir+"/Applications/")
			cmd := exec.Command(sh, "-c", script)
			cmd.Env = []string{"PATH=" + bin, "HOME=" + dir}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			log, _ := os.ReadFile(logFile)
			if want := dir + "/Applications/" + name + ".app/Contents/MacOS/" + name + " --join https://desk.example.com/join/ABCD2345\n"; !strings.HasSuffix(string(log), want) {
				t.Errorf("want %q in:\n%s", want, log)
			}
		})
	}
}

func TestWindowsInstallScript(t *testing.T) {
	ps := WindowsInstallScript("https://desk.example.com", "abcd-2345", "desk.example.com", "")
	for _, want := range []string{
		"$ErrorActionPreference = 'Stop'",
		"[System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture",
		"$env:PROCESSOR_ARCHITECTURE",
		"$base = 'https://desk.example.com'",
		"$code = 'ABCD2345'",
		"$fileName = 'NeoDesk-Setup-desk.example.com-ABCD2345.exe'",
		"$url = \"$base/api/onboard/public/$code/download?os=windows&arch=$arch&format=exe\"",
		"Join-Path $env:TEMP $fileName",
		"Start-Process -FilePath $out",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("windows script lacks %q:\n%s", want, ps)
		}
	}
	desktop := WindowsInstallScript("https://desk.example.com", "ABCD2345", "", "desktop")
	for _, want := range []string{
		"$fileName = 'NeoDesk-Setup-ABCD2345.exe'",
		"format=exe&app=desktop",
	} {
		if !strings.Contains(desktop, want) {
			t.Errorf("windows desktop script lacks %q:\n%s", want, desktop)
		}
	}
	escaped := WindowsInstallScript("https://it's.example.com", "ABCD2345", "it's.example.com", "")
	if !strings.Contains(escaped, "$base = 'https://it''s.example.com'") {
		t.Errorf("single quote not escaped:\n%s", escaped)
	}
}

// The quick support script starts the app from either package: NeoDesk
// Companion's, whose files lie below root/ as its Debian package installs
// them, and Desktop's portable one with neodesk at the top.
func TestTheRunScriptStartsEitherPackage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for name, program := range map[string]string{
		"companion": "root/usr/share/neodesk/neodesk",
		"desktop":   "neodesk",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin, pkg := filepath.Join(dir, "bin"), filepath.Join(dir, "pkg")
			logFile := filepath.Join(dir, "log")
			for _, d := range []string{bin, filepath.Join(pkg, filepath.Dir(program)), filepath.Join(pkg, "root", "usr", "bin")} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(pkg, program), []byte("#!/bin/sh\necho \"started $*\" >> '"+logFile+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			// the Debian package's link in usr/bin is no program to start
			_ = os.Symlink("/usr/share/neodesk/neodesk", filepath.Join(pkg, "root", "usr", "bin", "neodesk"))
			archive := filepath.Join(dir, "package.tar.gz")
			tarTool, err := exec.LookPath("tar")
			if err != nil {
				t.Skip("no tar")
			}
			if out, err := exec.Command(tarTool, "-czf", archive, "-C", pkg, ".").CombinedOutput(); err != nil {
				t.Fatalf("tar: %v %s", err, out)
			}
			for _, tool := range []string{"tar", "gzip", "rm", "mkdir", "find", "head"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skip("no " + tool)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			stub := func(name, body string) {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			stub("uname", `echo x86_64`)
			cp, _ := exec.LookPath("cp")
			stub("curl", `while [ $# -gt 1 ]; do [ "$1" = -o ] && "`+cp+`" '`+archive+`' "$2"; shift; done`)
			cmd := exec.Command(sh, "-c", RunScript("https://desk.example.com", "ABCD2345"))
			cmd.Env = []string{"PATH=" + bin, "HOME=" + dir}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run script: %v\n%s", err, out)
			}
			log, _ := os.ReadFile(logFile)
			if strings.TrimSpace(string(log)) != "started --join https://desk.example.com/s/ABCD2345" {
				t.Errorf("the app got %q", log)
			}
		})
	}
}

// companionSystem is a Linux computer in a folder for the Companion part of
// the script: /usr, /etc and /run lie below root, the package manager and
// the system's other commands are stand-ins that write their calls to log.
type companionSystem struct {
	t    *testing.T
	root string
	bin  string
	log  string
	// env goes to the stand-ins: JOIN is the exit code of the join, REFUSE
	// makes the package manager fail, DEAD the service
	env []string
	// app is the app the script is asked for, "" for the Companion
	app string
}

// newCompanionSystem is a new computer with systemd and the package manager
// manager ("" for one the script doesn't know), and a server that offers
// the Companion's archive as it is released: the program without a link in
// /usr/bin, and the service file beside the program.
func newCompanionSystem(t *testing.T, manager string) *companionSystem {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	c := &companionSystem{t: t, root: filepath.Join(dir, "system"), bin: filepath.Join(dir, "bin"), log: filepath.Join(dir, "log")}
	for _, tool := range []string{"mktemp", "chmod", "rm", "mkdir", "tar", "gzip", "cp", "ln", "find", "sed", "sort", "tr", "tail", "xargs", "cat", "grep"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skip("no " + tool)
		}
		if err := os.MkdirAll(c.bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(c.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	pkg := filepath.Join(dir, "pkg")
	c.write(filepath.Join(pkg, "root/usr/share/neodesk/neodesk"), companionProgram, 0o755)
	c.write(filepath.Join(pkg, "root/usr/share/neodesk/lib/libapp.so"), "library", 0o644)
	c.write(filepath.Join(pkg, "root/usr/share/neodesk/files/systemd/neodesk.service"), "[Service]\n", 0o644)
	c.write(filepath.Join(pkg, "root/usr/share/applications/neodesk.desktop"), "[Desktop Entry]\n", 0o644)
	if err := os.MkdirAll(filepath.Join(pkg, "root/usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "companion.tar.gz")
	if out, err := exec.Command("tar", "-czf", archive, "-C", pkg, "root").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	for _, d := range []string{"usr/bin", "usr/share", "usr/lib/systemd/system", "etc/systemd/system", "run/systemd/system"} {
		if err := os.MkdirAll(filepath.Join(c.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.stub("id", `echo 0`)
	c.stub("uname", `if [ "${1:-}" = -s ]; then echo Linux; else echo aarch64; fi`)
	c.stub("curl", `for url in "$@"; do :; done
echo "curl $url" >> "$LOG"
while [ $# -gt 1 ]; do [ "$1" = -o ] && cp '`+archive+`' "$2"; shift; done`)
	c.stub("systemctl", `echo "systemctl $*" >> "$LOG"
[ "$1" != is-active ] || [ -z "${DEAD:-}" ]`)
	c.stub("chown", `echo "chown $*" >> "$LOG"`)
	// Until the package manager ran, the program lacks GTK
	c.stub("ldd", `[ -e "$ROOT/libraries" ] || printf '\tlibgtk-3.so.0 => not found\n\tlibc.so.6 => /lib/libc.so.6 (0x0)\n'`)
	// The package managers read stdin, where the rest of the script waits
	install := `echo "$(basename "$0") $*" >> "$LOG"
cat > /dev/null
if [ -n "${REFUSE:-}" ]; then echo "the mirror does not answer" >&2; exit 100; fi
: > "$ROOT/libraries"`
	if path, err := exec.LookPath("basename"); err == nil {
		_ = os.Symlink(path, filepath.Join(c.bin, "basename"))
	}
	if manager != "" {
		c.stub(manager, install)
	}
	if manager != "" && manager != "apt-get" {
		c.stub("rpm", `[ "$1" = -q ] && [ -e "$ROOT/libraries" ]`)
	}
	return c
}

const companionProgram = "#!/bin/sh\necho \"neodesk $*\" >> \"$LOG\"\nexit \"${JOIN:-0}\"\n"

func (c *companionSystem) write(path, text string, mode os.FileMode) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		c.t.Fatal(err)
	}
}

func (c *companionSystem) stub(name, body string) {
	c.write(filepath.Join(c.bin, name), "#!/bin/sh\n"+body+"\n", 0o755)
}

func (c *companionSystem) path(name string) string { return filepath.Join(c.root, name) }

func (c *companionSystem) has(name string) bool {
	_, err := os.Lstat(c.path(name))
	return err == nil
}

// systemPath finds the system's folders in the script, not those of the
// unpacked archive ("$root/usr").
var systemPath = regexp.MustCompile(`(^|[^\w/])(/(?:usr|etc|run)\b)`)

// run runs the script the way the line in the console does, from stdin, and
// returns its output, the calls of this run and its exit code.
func (c *companionSystem) run() (out, log string, code int) {
	c.t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		c.t.Skip("no sh")
	}
	_ = os.Remove(c.log)
	script := systemPath.ReplaceAllString(InstallScriptForApp("https://desk.example.com", "ABCD2345", c.app), "${1}"+c.root+"${2}")
	cmd := exec.Command(sh)
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append([]string{"PATH=" + c.bin, "HOME=" + c.root, "LOG=" + c.log, "ROOT=" + c.root}, c.env...)
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		c.t.Fatal(err)
	}
	calls, _ := os.ReadFile(c.log)
	return string(b), string(calls), cmd.ProcessState.ExitCode()
}

const companionJoin = "neodesk --join https://desk.example.com/join/ABCD2345"

// TestTheInviteInstallsTheCompanionOnANewComputer: the archive has neither
// the command nor the service in place and names no libraries, so the
// script sees to all three before the computer joins (#1477).
func TestTheInviteInstallsTheCompanionOnANewComputer(t *testing.T) {
	for _, manager := range []string{"apt-get", "dnf", "yum", "zypper"} {
		t.Run(manager, func(t *testing.T) {
			c := newCompanionSystem(t, manager)
			out, log, code := c.run()
			if code != 0 {
				t.Fatalf("exit code %d\n%s", code, out)
			}
			if to, _ := os.Readlink(c.path("usr/bin/neodesk")); to != c.path("usr/share/neodesk/neodesk") {
				t.Errorf("/usr/bin/neodesk points to %q", to)
			}
			if !c.has("usr/lib/systemd/system/neodesk.service") || !c.has("usr/share/applications/neodesk.desktop") {
				t.Error("the service file or the menu entry is missing")
			}
			for _, want := range []string{
				"/api/onboard/public/ABCD2345/download?os=linux&arch=arm64&format=tar.gz",
				"libgtk-3",
				"systemctl enable --quiet --now neodesk.service",
				companionJoin,
			} {
				if !strings.Contains(log, want) {
					t.Errorf("missing %q in:\n%s", want, log)
				}
			}
			if strings.Contains(log, "format=deb") || strings.Contains(log, "format=rpm") {
				t.Errorf("Desktop's package was fetched too:\n%s", log)
			}
		})
	}
}

// A new Debian or Ubuntu has no package lists and may be fetching them
// itself: Desktop's line waits for that, fetches them and then installs
// (#1480). When the install fails, it says which source did not answer.
func TestTheInviteInstallsDesktopWithoutPackageLists(t *testing.T) {
	s := newCompanionSystem(t, "")
	s.app = "desktop"
	s.stub("neodesk", `echo "neodesk $*" >> "$LOG"`)
	s.stub("sleep", `echo "sleep $*" >> "$LOG"`)
	s.stub("apt-get", `echo "apt-get $1" >> "$LOG"
cat > /dev/null
if [ "$1" = update ]; then
	if [ ! -e "$ROOT/busy" ]; then
		: > "$ROOT/busy"
		echo "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 7 (apt-get)"
		exit 100
	fi
	if [ -n "${REFUSE:-}" ]; then echo "W: Failed to fetch http://deb.example.com/InRelease"; exit 0; fi
	: > "$ROOT/lists"
	exit 0
fi
[ -e "$ROOT/lists" ] || { echo "none of the choices are installable"; exit 100; }`)
	s.env = []string{"REFUSE=1"}
	if out, log, code := s.run(); code != 100 || !strings.Contains(out, "W: Failed to fetch http://deb.example.com/InRelease") || strings.Contains(log, "--join") {
		t.Errorf("a source that does not answer: exit code %d\n%s%s", code, out, log)
	}
	if err := os.Remove(s.path("busy")); err != nil {
		t.Fatal(err)
	}
	s.env = nil
	out, log, code := s.run()
	if code != 0 || !strings.HasSuffix(log, "apt-get update\nsleep 5\napt-get update\napt-get install\n"+companionJoin+"\n") {
		t.Errorf("exit code %d\n%s%s", code, out, log)
	}
}

// Without its libraries the Companion cannot start: the script says so and
// leaves the system as it is.
func TestTheInviteStopsWithoutTheCompanionsLibraries(t *testing.T) {
	for name, c := range map[string]struct{ manager, says string }{
		"the package manager fails":  {"apt-get", "NeoDesk Companion was not installed: apt-get could not install the libraries it needs."},
		"rpm packages do not come":   {"dnf", "NeoDesk Companion was not installed: dnf could not install the libraries it needs."},
		"no package manager it uses": {"", "NeoDesk Companion was not installed: there is no apt-get, dnf, yum or zypper to install the libraries it needs: libgtk-3.so.0."},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCompanionSystem(t, c.manager)
			s.env = []string{"REFUSE=1"}
			out, log, code := s.run()
			if code != 1 || !strings.Contains(out, c.says) {
				t.Errorf("exit code %d\n%s", code, out)
			}
			if c.manager != "" && !strings.Contains(out, "the mirror does not answer") {
				t.Errorf("the package manager's own words are missing:\n%s", out)
			}
			if s.has("usr/share/neodesk") || s.has("usr/bin/neodesk") || strings.Contains(log, "--join") {
				t.Errorf("something was installed or joined:\n%s", log)
			}
		})
	}
	t.Run("a system that has them needs no package manager", func(t *testing.T) {
		s := newCompanionSystem(t, "")
		s.write(s.path("libraries"), "", 0o644)
		if out, log, code := s.run(); code != 0 || !strings.Contains(log, companionJoin) {
			t.Errorf("exit code %d\n%s%s", code, out, log)
		}
	})
}

// NeoDesk Desktop from its package and NeoDesk Headless are not
// overwritten: the computer joins with the app it has. Desktop's packages
// do not own /usr/bin/neodesk, their install scripts make that link.
func TestTheInviteJoinsWithTheAppThatIsThere(t *testing.T) {
	for name, c := range map[string]struct{ manager, asks, program, says string }{
		"Desktop deb": {"apt-get", "dpkg-query", "usr/share/neodesk/neodesk", "NeoDesk Desktop is already installed"},
		"Desktop rpm": {"dnf", "rpm", "usr/share/neodesk/neodesk", "NeoDesk Desktop is already installed"},
		"Headless":    {"apt-get", "", "usr/bin/neodesk", "NeoDesk Headless is already installed"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCompanionSystem(t, c.manager)
			program := companionProgram + "# the installed one\n"
			s.write(s.path(c.program), program, 0o755)
			if c.asks != "" {
				if err := os.Symlink(s.path(c.program), s.path("usr/bin/neodesk")); err != nil {
					t.Fatal(err)
				}
				s.stub(c.asks, `[ "$2" = "$ROOT/usr/share/neodesk/neodesk" ]`)
			}
			s.env = []string{"JOIN=3"}
			out, log, code := s.run()
			if code != 3 || !strings.Contains(out, c.says) || !strings.HasSuffix(log, "format=tar.gz\n"+companionJoin+"\n") {
				t.Errorf("exit code %d\n%s%s", code, out, log)
			}
			if got, _ := os.ReadFile(s.path(c.program)); string(got) != program {
				t.Error("the installed program was overwritten")
			}
		})
	}
}

// The system's folders and NeoDesk's files belong to root before anything is
// installed or joined, whichever app the script installs or finds.
func TestTheInviteKeepsTheSystemsFoldersRoots(t *testing.T) {
	for name, c := range map[string]struct{ app, program, then string }{
		"Companion":     {"", "", "apt-get satisfy"},
		"Desktop there": {"", "usr/share/neodesk/neodesk", companionJoin},
		"Desktop":       {"desktop", "", "apt-get install"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCompanionSystem(t, "apt-get")
			s.app = c.app
			s.stub("neodesk", `echo "neodesk $*" >> "$LOG"`)
			if c.program != "" {
				s.write(s.path(c.program), companionProgram, 0o755)
				s.stub("dpkg-query", "")
			}
			s.write(s.path("usr/share/neodesk/a file"), "", 0o644)
			if os.Getuid() == 0 {
				// Everything here belongs to root already
				if out, err := exec.Command("chown", "-R", "nobody", s.root).CombinedOutput(); err != nil {
					t.Skipf("chown: %v %s", err, out)
				}
			}
			s.stub("chown", `for path in "$@"; do echo "chown $path" >> "$LOG"; done`)
			out, log, code := s.run()
			if code != 0 {
				t.Fatalf("exit code %d\n%s", code, out)
			}
			before, _, found := strings.Cut(log, c.then)
			if !found {
				t.Fatalf("no %q in:\n%s", c.then, log)
			}
			for _, path := range []string{"usr", "usr/bin", "usr/lib", "usr/share", "usr/share/neodesk", "usr/share/neodesk/a file"} {
				if !strings.Contains(before, "chown "+s.path(path)+"\n") {
					t.Errorf("%s is left out:\n%s", path, log)
				}
			}
		})
	}
}

// The second run over the first updates the program and joins again. A
// running program keeps its file; nothing of the old version stays.
func TestTheInviteUpdatesTheCompanion(t *testing.T) {
	s := newCompanionSystem(t, "apt-get")
	if out, _, code := s.run(); code != 0 {
		t.Fatalf("first run: exit code %d\n%s", code, out)
	}
	s.write(s.path("usr/share/neodesk/neodesk"), "old", 0o755)
	s.write(s.path("usr/share/neodesk/lib/libold.so"), "old", 0o644)
	if err := os.Link(s.path("usr/share/neodesk/neodesk"), s.path("running")); err != nil {
		t.Fatal(err)
	}
	out, log, code := s.run()
	if code != 0 || !strings.Contains(log, companionJoin) {
		t.Fatalf("second run: exit code %d\n%s%s", code, out, log)
	}
	if got, _ := os.ReadFile(s.path("usr/share/neodesk/neodesk")); string(got) != companionProgram {
		t.Errorf("the program is still %q", got)
	}
	if got, _ := os.ReadFile(s.path("running")); string(got) != "old" {
		t.Error("the script wrote into the running program")
	}
	if s.has("usr/share/neodesk/lib/libold.so") {
		t.Error("a file of the old version stayed")
	}
	if stop, start := strings.Index(log, "systemctl stop neodesk.service"), strings.Index(log, "--now neodesk.service"); stop < 0 || start < stop {
		t.Errorf("the service was not stopped and started again:\n%s", log)
	}
}

// The Companion's files are new ones: a link in the place of one goes, and the
// file it points to stays as it is.
func TestTheInvitePutsNewFilesInPlace(t *testing.T) {
	s := newCompanionSystem(t, "apt-get")
	s.write(s.path("other/file"), "other", 0o644)
	entry := s.path("usr/share/applications/neodesk.desktop")
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.path("other/file"), entry); err != nil {
		t.Fatal(err)
	}
	// A link to a folder, where ln would put the command into the folder
	if err := os.Symlink(s.path("other"), s.path("usr/bin/neodesk")); err != nil {
		t.Fatal(err)
	}
	if out, _, code := s.run(); code != 0 {
		t.Fatalf("exit code %d\n%s", code, out)
	}
	if got, _ := os.ReadFile(s.path("other/file")); string(got) != "other" {
		t.Errorf("the file behind the link is now %q", got)
	}
	if info, err := os.Lstat(entry); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the menu entry is no file of its own: %v %v", info, err)
	}
	if to, _ := os.Readlink(s.path("usr/bin/neodesk")); to != s.path("usr/share/neodesk/neodesk") {
		t.Errorf("/usr/bin/neodesk points to %q", to)
	}
}

// Where one of the archive's folders is no folder, the script says so and
// leaves the system as it is.
func TestTheInviteStopsWhereAFolderIsNone(t *testing.T) {
	s := newCompanionSystem(t, "apt-get")
	s.write(s.path("usr/share/neodesk/neodesk"), "old", 0o755)
	if err := os.MkdirAll(s.path("other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.path("other"), s.path("usr/share/applications")); err != nil {
		t.Fatal(err)
	}
	out, log, code := s.run()
	if code != 1 || !strings.Contains(out, "not a folder: "+s.path("usr/share/applications")+"\n") {
		t.Errorf("exit code %d\n%s", code, out)
	}
	if got, _ := os.ReadFile(s.path("usr/share/neodesk/neodesk")); string(got) != "old" || strings.Contains(log, "apt-get") {
		t.Errorf("the system changed, the program is %q:\n%s", got, log)
	}
}

// systemd calls a service started before its program runs, so the script
// looks again after the join.
func TestTheInviteSaysThatTheServiceDoesNotRun(t *testing.T) {
	const says = "NeoDesk Companion's service does not run"
	s := newCompanionSystem(t, "apt-get")
	if out, _, code := s.run(); code != 0 || strings.Contains(out, says) {
		t.Errorf("with a service that runs: exit code %d\n%s", code, out)
	}
	s.env = []string{"DEAD=1"}
	if out, log, code := s.run(); code != 0 || !strings.Contains(out, says) || !strings.Contains(log, companionJoin) {
		t.Errorf("with one that does not: exit code %d\n%s%s", code, out, log)
	}
}

// Without systemd the computer still joins, and the script says that
// nothing starts the Companion there.
func TestTheInviteSaysThatThereIsNoSystemd(t *testing.T) {
	s := newCompanionSystem(t, "apt-get")
	if err := os.RemoveAll(s.path("run/systemd")); err != nil {
		t.Fatal(err)
	}
	s.env = []string{"JOIN=3"}
	out, log, code := s.run()
	if code != 3 || !strings.Contains(out, "This system does not run systemd") || !strings.Contains(log, companionJoin) || strings.Contains(log, "systemctl") {
		t.Errorf("exit code %d\n%s%s", code, out, log)
	}
}
