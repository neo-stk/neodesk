package generator

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// On Windows the builder's usual folders count when they may be used, the
// ones a setting or PATH names always do. The names of the folders are
// made as they are in a temporary working folder.
func TestFixedFoldersOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the folders are looked up on the real drive here")
	}
	t.Chdir(t.TempDir())
	file := func(folder, name string) string {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	flutter := file(flutterBin, "flutter.bat")
	clang := file(filepath.Join(llvmFolder, "bin"), "clang.exe")
	file(filepath.Join(llvmFolder, "bin"), "libclang.dll")
	file(`C:\vcpkg`, "vcpkg.exe")
	named := file("named", "flutter.bat")
	data := t.TempDir()
	s := New(Options{DataDir: data, GOOS: "windows", Env: func() []string { return nil }})
	b := s.newLocalBuilder(map[string]string{})

	defer func(f func(string, string) bool) { usable = f }(usable)
	settings := map[string]bool{}
	for _, allowed := range []bool{true, false} {
		usable = func(_, setting string) bool { settings[setting] = true; return allowed }
		want := func(path string) string {
			if allowed {
				return path
			}
			return ""
		}
		for what, got := range map[string][2]string{
			"flutter": {b.toolPath("flutter", ""), want(flutter)},
			"clang":   {b.toolPath("clang", ""), want(clang)},
			"vcpkg":   {b.resolveVcpkgRoot(), want(`C:\vcpkg`)},
			"LLVM":    {b.llvmBin(), want(filepath.Join(llvmFolder, "bin"))},
		} {
			if got[0] != got[1] {
				t.Errorf("may be used %v: %s is %q, want %q", allowed, what, got[0], got[1])
			}
		}
	}
	for _, name := range []string{"NEODESK_CLIENT_TOOLCHAIN_ROOT", "VCPKG_ROOT", "NEODESK_CLIENT_LLVM_ROOT"} {
		if !settings[name] {
			t.Errorf("%s is not named", name)
		}
	}
	// One from PATH counts and is asked about, a configured one is not
	defer func(f func(string, string)) { warn = f }(warn)
	var asked []string
	warn = func(path, setting string) { asked = append(asked, path+" "+setting) }
	path := s.newLocalBuilder(map[string]string{"PATH": "named"})
	if got := path.toolPath("flutter", ""); got != named || strings.Join(asked, ", ") != named+" PATH" {
		t.Errorf("a folder of PATH: %q, asked about %q", got, asked)
	}
	if got := path.toolPath("flutter", clang); got != clang || len(asked) != 1 {
		t.Errorf("a configured tool: %q, asked about %q", got, asked)
	}
	// git, which the source is fetched with
	git := file(filepath.Join(data, "bin"), "git")
	t.Setenv("PATH", filepath.Dir(git))
	s.opts.Run, asked = &fakeRunner{}, nil
	if _, _ = s.runCommand(t.Context(), "git", nil, "", nil); strings.Join(asked, ", ") != git+" PATH" {
		t.Errorf("git: asked about %q", asked)
	}
	if got := b.toolchainRoot(); got != filepath.Join(data, "toolchain") {
		t.Errorf("the toolchain is kept in %q", got)
	}
}

// The build environment file on Windows is the one a setting names.
func TestBuildEnvironmentFileOnWindows(t *testing.T) {
	file := filepath.Join(t.TempDir(), "build.env")
	if err := os.WriteFile(file, []byte("VCPKG_ROOT=/mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Options{DataDir: t.TempDir(), GOOS: "windows", Env: func() []string { return []string{"NEODESK_BUILD_ENV_FILE=" + file} }})
	if s.env["VCPKG_ROOT"] != "/mine" {
		t.Errorf("the named file gives %v", s.env)
	}
}
