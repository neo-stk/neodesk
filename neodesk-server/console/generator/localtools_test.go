package generator

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

// A source without the bridge files gets them from the generator the
// builder installs.
func TestBridgeFilesAreGenerated(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	runner := &fakeRunner{}
	runner.handle = func(c Command) (Result, error) {
		switch filepath.Base(c.Name) {
		case "cargo":
			tool := filepath.Join(root, "bin", "flutter_rust_bridge_codegen")
			must(t, os.MkdirAll(filepath.Dir(tool), 0o755))
			must(t, os.WriteFile(tool, nil, 0o755))
		case "flutter_rust_bridge_codegen":
			for _, name := range []string{"src/bridge_generated.rs", "flutter/lib/generated_bridge.dart"} {
				must(t, os.MkdirAll(filepath.Dir(filepath.Join(source, name)), 0o755))
				must(t, os.WriteFile(filepath.Join(source, name), nil, 0o644))
			}
		}
		return Result{}, nil
	}
	tools := t.TempDir()
	for _, name := range []string{"cargo", "flutter", "dart"} {
		must(t, os.WriteFile(filepath.Join(tools, name), nil, 0o755))
	}
	s := New(Options{DataDir: t.TempDir(), Run: runner, Env: func() []string { return nil }, GOOS: "linux", GOARCH: "amd64"})
	env := map[string]string{"NEODESK_CLIENT_BRIDGE_CODEGEN_ROOT": root, "NEODESK_CLIENT_TOOLCHAIN_BIN": tools}
	if err := s.newLocalBuilder(env).ensureFlutterRustBridge(context.Background(), source, env); err != nil {
		t.Fatal(err)
	}
}

// The build gets the environment Visual Studio's command file sets, with
// one search path.
func TestVisualStudioEnvironment(t *testing.T) {
	file := filepath.Join(t.TempDir(), "VsDevCmd.bat")
	must(t, os.WriteFile(file, nil, 0o644))
	runner := &fakeRunner{}
	code := 0
	runner.handle = func(c Command) (Result, error) {
		if c.Name != "cmd.exe" || !slices.Contains(c.Args, file) || !slices.Contains(c.Args, "-arch=amd64") {
			t.Errorf("ran %s %q", c.Name, c.Args)
		}
		for _, unit := range utf16.Encode([]rune("=C:=C:\\\r\nINCLUDE=C:\\Prüf\\include\r\nPath=C:\\vc;C:\\old\r\n")) {
			must(t, binary.Write(c.Stdout, binary.LittleEndian, unit))
		}
		return Result{Code: code}, nil
	}
	s := New(Options{DataDir: t.TempDir(), Run: runner, Env: func() []string { return nil }, GOOS: "windows", GOARCH: "amd64"})
	b := s.newLocalBuilder(map[string]string{"NEODESK_CLIENT_VSDEVCMD": file, "Path": `C:\system`, "PATH": `C:\build`})
	if got := strings.Join(envList(b.env), "\n"); strings.Contains(got, `C:\system`) || !strings.Contains(got, `PATH=C:\build`) {
		t.Errorf("the builder's search path:\n%s", got)
	}
	env, err := b.loadVisualStudioEnvironment(context.Background(), b.env)
	if err != nil || len(env) != 2 || env["INCLUDE"] != `C:\Prüf\include` || env["PATH"] != `C:\vc;C:\old` {
		t.Errorf("environment %q, %v", env, err)
	}
	code = 1
	if _, err := b.loadVisualStudioEnvironment(context.Background(), b.env); err == nil {
		t.Error("a command file that failed was taken")
	}
}
