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
	const key, api = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", "http://192.168.1.5:21121"
	// A NeoDesk on the machine that runs the test stays out of it
	script := systemPath.ReplaceAllString(InstallScriptForApp("http://10.10.10.74:5000", "ABCD2345", "", JoinServer{Key: key, API: api}), "${1}"+dir+"${2}")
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
	if !strings.Contains(string(log), "neodesk --join http://10.10.10.74:5000/join/ABCD2345 --key "+key+" --api "+api+"\n") {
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

		cmd := exec.Command(sh, "-c", InstallScriptForApp("https://desk.example.com", "ABCD2345", "desktop", JoinServer{}))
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
	desktop := InstallScriptForApp("https://desk.example.com", "ABCD2345", "desktop", JoinServer{})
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
			script := strings.ReplaceAll(InstallScriptForApp("https://desk.example.com", "ABCD2345", app, JoinServer{}), "/Applications/", dir+"/Applications/")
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

// TestInstallScriptMacOSNamesTheServer: the join on a Mac names the key and the
// API address it is given.
func TestInstallScriptMacOSNamesTheServer(t *testing.T) {
	const join = `"$bin" --join "$BASE/join/$CODE" ${KEY:+--key "$KEY"} ${API:+--api "$API"}` + "\n"
	for _, app := range []string{"", "desktop"} {
		if script := InstallScriptForApp("http://desk.lan:5000", "ABCD2345", app, JoinServer{Key: "k", API: "a"}); !strings.Contains(script, join) {
			t.Errorf("app %q: the Mac's join lacks the server:\n%s", app, script)
		}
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

// linuxSystem is a Linux computer in a folder: /usr, /etc and /run lie below
// root, the package manager and the system's other commands are stand-ins
// that write their calls to log.
type linuxSystem struct {
	t    *testing.T
	root string
	bin  string
	log  string
	// env goes to the stand-ins: JOIN is the exit code of the join, REFUSE
	// makes the package manager fail
	env []string
	// app is the app the script is asked for
	app string
}

// The file of a package, beside the program: package managers list both.
const packageFile = "usr/share/neodesk/lib/libapp.so"

// newLinuxSystem is a computer with systemd and the package manager manager
// ("" for one the script doesn't know), which installs the program.
func newLinuxSystem(t *testing.T, manager string) *linuxSystem {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	c := &linuxSystem{t: t, root: filepath.Join(dir, "system"), bin: filepath.Join(dir, "bin"), log: filepath.Join(dir, "log")}
	for _, d := range []string{c.bin, filepath.Join(c.root, "usr/bin"), filepath.Join(c.root, "usr/lib")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"mktemp", "chmod", "rm", "mkdir", "find", "tail", "cat", "grep", "ln"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skip("no " + tool)
		}
		if err := os.Symlink(path, filepath.Join(c.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	c.stub("id", `echo 0`)
	c.stub("uname", `if [ "${1:-}" = -s ]; then echo Linux; else echo aarch64; fi`)
	c.stub("curl", `for url in "$@"; do :; done
echo "curl $url" >> "$LOG"
while [ $# -gt 1 ]; do [ "$1" = -o ] && : > "$2"; shift; done`)
	c.stub("systemctl", `echo "systemctl $*" >> "$LOG"`)
	c.stub("chown", `echo "chown $*" >> "$LOG"`)
	c.stub("neodesk", `echo "neodesk $*" >> "$LOG"`)
	if manager != "" {
		c.manager(manager)
	}
	return c
}

// manager adds a package manager. It reads stdin, where the rest of the
// script waits, and lists the package's files once it is installed.
func (c *linuxSystem) manager(name string) {
	c.stub(name, `echo "`+name+` $1 $2" >> "$LOG"
cat > /dev/null
[ "$1" != update ] || exit 0
if [ -n "${REFUSE:-}" ]; then echo "the mirror does not answer" >&2; exit 100; fi
mkdir -p "$ROOT/usr/share/neodesk/lib"
echo new > "$ROOT/`+packageFile+`"
echo new > "$ROOT/usr/share/neodesk/neodesk"
: > "$ROOT/package"`)
	files := `[ -e "$ROOT/package" ] || exit 1
echo "$ROOT/usr/share/neodesk"
echo "$ROOT/usr/share/neodesk/neodesk"
echo "$ROOT/` + packageFile + `"`
	if name == "apt-get" {
		c.stub("dpkg-query", files)
		return
	}
	c.stub("rpm", `case "$1" in
-ql) ;;
-qp) printf 'neodesk'; exit 0 ;;
*) [ -e "$ROOT/package" ] && printf 'neodesk'; exit 0 ;;
esac
`+files)
}

const neodeskProgram = "#!/bin/sh\necho \"neodesk $*\" >> \"$LOG\"\nexit \"${JOIN:-0}\"\n"

func (c *linuxSystem) write(path, text string, mode os.FileMode) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		c.t.Fatal(err)
	}
}

func (c *linuxSystem) stub(name, body string) {
	c.write(filepath.Join(c.bin, name), "#!/bin/sh\n"+body+"\n", 0o755)
}

func (c *linuxSystem) path(name string) string { return filepath.Join(c.root, name) }

func (c *linuxSystem) has(name string) bool {
	_, err := os.Lstat(c.path(name))
	return err == nil
}

// systemPath finds the system's folders in the script.
var systemPath = regexp.MustCompile(`(^|[^\w/])(/(?:usr|etc|run)\b)`)

// run runs the script the way the line in the console does, from stdin, and
// returns its output, the calls of this run and its exit code.
func (c *linuxSystem) run() (out, log string, code int) {
	c.t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		c.t.Skip("no sh")
	}
	_ = os.Remove(c.log)
	script := systemPath.ReplaceAllString(InstallScriptForApp("https://desk.example.com", "ABCD2345", c.app, JoinServer{}), "${1}"+c.root+"${2}")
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

const lineJoin = "neodesk --join https://desk.example.com/join/ABCD2345"

// TestTheInviteInstallsDesktopFromItsPackage: with and without ?app=desktop
// the line takes the system's package of NeoDesk Desktop. openSUSE has its
// own, also where dnf is there beside zypper.
func TestTheInviteInstallsDesktopFromItsPackage(t *testing.T) {
	for _, app := range []string{"", "desktop"} {
		for name, c := range map[string]struct {
			managers []string
			release  string
			format   string
			then     string
		}{
			"Debian":            {[]string{"apt-get"}, "ID=debian\n", "deb", "apt-get install"},
			"Fedora":            {[]string{"dnf"}, "ID=fedora\n", "rpm", "dnf install"},
			"an old RHEL":       {[]string{"yum"}, "ID=\"rhel\"\nID_LIKE=\"fedora\"\n", "rpm", "yum install"},
			"Fedora and zypper": {[]string{"dnf", "zypper"}, "ID=fedora\n", "rpm", "dnf install"},
			"openSUSE":          {[]string{"zypper"}, "ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n", "suse.rpm", "zypper --non-interactive install"},
			"openSUSE and dnf":  {[]string{"dnf", "zypper"}, "ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n", "suse.rpm", "zypper --non-interactive install"},
		} {
			t.Run(name+" "+app, func(t *testing.T) {
				s := newLinuxSystem(t, "")
				s.app = app
				for _, m := range c.managers {
					s.manager(m)
				}
				s.write(s.path("etc/os-release"), "NAME=x\n"+c.release, 0o644)
				out, log, code := s.run()
				if code != 0 || !strings.HasSuffix(log, lineJoin+"\n") {
					t.Fatalf("exit code %d\n%s%s", code, out, log)
				}
				query := "download?os=linux&arch=arm64&format=" + c.format
				if app != "" {
					query += "&app=" + app
				}
				if !strings.Contains(log, query+"\n") || strings.Count(log, "curl ") != 1 || !strings.Contains(log, c.then) {
					t.Errorf("want %q and %q in:\n%s", query, c.then, log)
				}
				if strings.Contains(log, "systemctl") {
					t.Errorf("the service is the package's matter:\n%s", log)
				}
			})
		}
	}
}

// A new Debian or Ubuntu has no package lists and may be fetching them
// itself: the line waits for that, fetches them and then installs
// (#1480). When the install fails, it says which source did not answer.
func TestTheInviteInstallsWithoutPackageLists(t *testing.T) {
	s := newLinuxSystem(t, "")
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
	if code != 0 || !strings.HasSuffix(log, "apt-get update\nsleep 5\napt-get update\napt-get install\n"+lineJoin+"\n") {
		t.Errorf("exit code %d\n%s%s", code, out, log)
	}
}

// The line used to unpack an archive, whose files no package owns. The package
// comes over them, what it doesn't have goes, and the service starts with
// the new program. When the install fails, the old files stay.
func TestTheInviteInstallsOverTheUnpackedFiles(t *testing.T) {
	for _, manager := range []string{"apt-get", "dnf", "zypper"} {
		t.Run(manager, func(t *testing.T) {
			s := newLinuxSystem(t, manager)
			old := []string{"usr/share/neodesk/neodesk", packageFile, "usr/share/neodesk/lib/libold.so", "usr/share/neodesk/an old file", "usr/lib/neodesk/libold.so.0"}
			for _, name := range old {
				s.write(s.path(name), "old", 0o755)
			}
			if err := os.Symlink(s.path("usr/share/neodesk/neodesk"), s.path("usr/bin/neodesk")); err != nil {
				t.Fatal(err)
			}
			s.env = []string{"REFUSE=1"}
			if out, log, code := s.run(); code == 0 || strings.Contains(log, "--join") {
				t.Errorf("a failed install: exit code %d\n%s%s", code, out, log)
			}
			for _, name := range old {
				if !s.has(name) {
					t.Errorf("a failed install took %s", name)
				}
			}
			s.env = nil
			out, log, code := s.run()
			if code != 0 || !strings.HasSuffix(log, "systemctl restart neodesk.service\n"+lineJoin+"\n") {
				t.Errorf("exit code %d\n%s%s", code, out, log)
			}
			for i, name := range old {
				if s.has(name) != (i < 2) {
					t.Errorf("%s is there: %v", name, s.has(name))
				}
			}
			// The package's own files are left alone from now on
			if out, log, code := s.run(); code != 0 || strings.Contains(log, "systemctl") {
				t.Errorf("the next run: exit code %d\n%s%s", code, out, log)
			}
		})
	}
}

// NeoDesk Headless is not overwritten, whichever app the line asks for: the
// computer joins with the app it has. So does one whose package manager the
// line doesn't know.
func TestTheInviteJoinsWithTheAppThatIsThere(t *testing.T) {
	for name, c := range map[string]struct{ app, manager, program, says string }{
		"Headless":                      {"", "apt-get", "usr/bin/neodesk", "NeoDesk Headless is already installed"},
		"Headless, asked for Desktop":   {"desktop", "dnf", "usr/bin/neodesk", "NeoDesk Headless is already installed"},
		"another system's own packages": {"", "", "usr/share/neodesk/neodesk", "NeoDesk is already installed"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newLinuxSystem(t, c.manager)
			s.app = c.app
			s.write(s.path(c.program), neodeskProgram, 0o755)
			s.env = []string{"JOIN=3"}
			out, log, code := s.run()
			if code != 3 || !strings.Contains(out, c.says) || !strings.HasSuffix(log, lineJoin+"\n") || strings.Contains(log, "curl") {
				t.Errorf("exit code %d\n%s%s", code, out, log)
			}
			if got, _ := os.ReadFile(s.path(c.program)); string(got) != neodeskProgram {
				t.Error("the installed program was overwritten")
			}
		})
	}
}

// A system with none of the package managers gets nothing, and the line says
// which ones it needs.
func TestTheInviteStopsWithoutAPackageManager(t *testing.T) {
	s := newLinuxSystem(t, "")
	out, log, code := s.run()
	if code != 1 || !strings.Contains(out, "NeoDesk was not installed: this needs apt-get, dnf, yum or zypper") || strings.Contains(log, "curl") || strings.Contains(log, "--join") {
		t.Errorf("exit code %d\n%s%s", code, out, log)
	}
}

// The system's folders and NeoDesk's files belong to root before anything is
// installed or joined, whichever app the script installs or finds.
func TestTheInviteKeepsTheSystemsFoldersRoots(t *testing.T) {
	for name, c := range map[string]struct{ app, program, then string }{
		"no app":   {"", "", "apt-get install"},
		"Desktop":  {"desktop", "", "apt-get install"},
		"Headless": {"", "usr/bin/neodesk", lineJoin},
	} {
		t.Run(name, func(t *testing.T) {
			s := newLinuxSystem(t, "apt-get")
			s.app = c.app
			if c.program != "" {
				s.write(s.path(c.program), neodeskProgram, 0o755)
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
