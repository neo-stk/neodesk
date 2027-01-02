package generator

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/neo-stk/neodesk/neodesk-server/humanize"
	"github.com/neo-stk/neodesk/neodesk-server/internal/diskfree"
	"github.com/neo-stk/neodesk/neodesk-server/internal/files"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
)

// runLocalBuilder runs one build request with the local provider and
// answers as its process did: exit code 0, or 1 with the error on
// stderr.
func (s *Service) runLocalBuilder(ctx context.Context, requestPath, sourceDir, outputDir string, env []string, progress Progress) Result {
	envMap := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	timeout := s.buildTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b := s.newLocalBuilder(envMap)
	err := b.main(ctx, s.absPath(requestPath), s.absPath(sourceDir), s.absPath(outputDir), progress)
	var res Result
	if ctx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
	}
	if err != nil {
		res.Code = 1
		res.Stderr = errorName(err) + ": " + err.Error() + "\n"
	}
	return res
}

// errorName is the name of the JavaScript error class the old provider
// printed in front of a message.
func errorName(err error) string {
	var te typeError
	if errors.As(err, &te) {
		return "TypeError"
	}
	if errors.Is(err, errJSON) {
		return "SyntaxError"
	}
	return "Error"
}

func (b *localBuilder) main(ctx context.Context, requestPath, sourceDir, outputDir string, progress Progress) error {
	if !files.Exists(requestPath) || !files.Exists(filepath.Join(sourceDir, "build.py")) {
		return codeError("local_builder_source_or_request_missing")
	}
	raw, err := os.ReadFile(requestPath)
	if err != nil {
		return nodeFSError(err, "open", requestPath)
	}
	request, err := parseJSON(strings.TrimPrefix(decodeUTF8(raw), "\uFEFF"))
	if err != nil {
		return err
	}
	if request == nil {
		return typeError("Cannot read properties of null (reading 'product_sku')")
	}
	if prop(request, "product_sku") != ProductCompanion || !truthy(prop(request, "signed_config_b64")) {
		return codeError("local_builder_support_payload_required")
	}
	requested, _ := prop(request, "targets").([]any)
	if len(requested) == 0 {
		return codeError("local_builder_targets_required")
	}
	hostPlatform, hostArch := b.hostTarget()
	var targets []*goapi.Object
	for _, c := range requested {
		if prop(c, "platform") == hostPlatform && prop(c, "arch") == hostArch {
			t := spread(goapi.NewObject(), c)
			t.Set("format", goapi.Or(prop(c, "format"), "portable"))
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		first := requested[0]
		return codeError("local_builder_target_unsupported:" + goapi.String(goapi.Or(prop(first, "platform"), "unknown")) + "/" + goapi.String(goapi.Or(prop(first, "arch"), "unknown")))
	}
	available := map[string]bool{}
	caps := b.capabilities()
	list, _ := caps.Get("targets").([]any)
	for _, t := range list {
		available[goapi.String(prop(t, "platform"))+"/"+goapi.String(prop(t, "arch"))+"/"+goapi.String(prop(t, "format"))] = true
	}
	for _, t := range targets {
		if !available[goapi.String(t.Get("platform"))+"/"+goapi.String(t.Get("arch"))+"/"+goapi.String(t.Get("format"))] {
			return codeError("local_builder_format_unsupported:" + goapi.String(goapi.Or(t.Get("format"), "portable")))
		}
	}
	if err := os.MkdirAll(outputDir, 0o777); err != nil {
		return nodeFSError(err, "mkdir", outputDir)
	}
	if err := b.ensureBuildCapacity(outputDir); err != nil {
		return err
	}
	toolchain, err := b.buildEnvironment()
	if err != nil {
		return err
	}
	if toolchain, err = b.loadVisualStudioEnvironment(ctx, toolchain); err != nil {
		return err
	}
	progress(5, "preparing")
	if err := b.ensureFlutterRustBridge(ctx, sourceDir, toolchain); err != nil {
		return err
	}
	python := b.toolPath(b.pythonName(), toolchain["NEODESK_CLIENT_PYTHON"])
	args := []string{"build.py", "--flutter"}
	if strings.ToLower(httpx.TrimJS(b.get("NEODESK_CLIENT_BUILD_HWCODEC"))) == "on" && toolchain["VCPKG_ROOT"] != "" {
		args = append(args, "--hwcodec")
	}
	if b.windows {
		args = append(args, "--skip-portable-pack")
	}
	progress(10, "compiling")
	toolchain["NEODESK_SUPPORT_CONFIG_B64"] = goapi.String(prop(request, "signed_config_b64"))
	toolchain["NEODESK_FORCE_LOCAL_CARGO_TARGET"] = "1"
	build, err := b.run(ctx, python, args, sourceDir, toolchain)
	if err != nil {
		return err
	}
	if build.Code != 0 {
		return codeError("local_builder_compile_failed:" + httpx.JSLast(build.Stderr, 4000))
	}
	progress(78, "packaging")
	type artifact struct {
		target *goapi.Object
		path   string
	}
	var artifacts []artifact
	for _, t := range targets {
		p, err := b.packageTarget(ctx, request, t, sourceDir, outputDir)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, artifact{t, p})
	}
	progress(94, "verifying")
	assets := []any{}
	for _, a := range artifacts {
		sum, err := sha256File(a.path)
		if err != nil {
			return err
		}
		info, err := os.Stat(a.path)
		if err != nil {
			return nodeFSError(err, "stat", a.path)
		}
		assets = append(assets, goapi.NewObject(
			"name", filepath.Base(a.path),
			"sha256", sum,
			"size", float64(info.Size()),
			"platform", a.target.Get("platform"),
			"arch", providerArch(goapi.String(a.target.Get("arch"))),
			"format", goapi.Or(a.target.Get("format"), "portable"),
		))
	}
	manifest := goapi.NewObject(
		"schema_version", float64(1),
		"sku", ProductCompanion,
		"generation_id", prop(request, "generationId"),
		"client_commit", goapi.Or(prop(request, "clientCommit"), nil),
		"external_config", false,
		"assets", assets,
		"builder", "neodesk-local",
	)
	if protocol, err := os.ReadFile(filepath.Join(sourceDir, "res", "neodesk", "companion-rollout-protocol")); err == nil &&
		strings.TrimSpace(string(protocol)) == "1" {
		manifest.Set("rollout_protocol", float64(1))
	}
	if err := writeFileMode(filepath.Join(outputDir, "manifest.json"), []byte(jsjson.WellFormed(stringifyIndent(manifest)+"\n")), 0o600); err != nil {
		return err
	}
	progress(100, "complete")
	return nil
}

// ensureBuildCapacity needs NEODESK_CLIENT_BUILD_MIN_FREE_MB
// (minFreeMB) free below the output folder.
func (b *localBuilder) ensureBuildCapacity(outputDir string) error {
	free, _, err := diskfree.Bytes(outputDir)
	if err != nil {
		return nodeFSError(err, "statfs", outputDir)
	}
	minimum := minFreeMB(b.get("NEODESK_CLIENT_BUILD_MIN_FREE_MB"))
	// MB as people type them: 1 MB is 1,000,000 bytes
	if int64(free) < minimum*1_000_000 {
		system := humanize.System(time.UTC)
		return codeError("local_builder_disk_space_insufficient:" + system.Bytes(int64(free)) + "<" + system.Bytes(minimum*1_000_000))
	}
	return nil
}

// minFreeMB is the space in MB a build needs, from the setting's text:
// at least 512, and 3072 when the setting is empty or no number.
func minFreeMB(raw string) int64 {
	n, ok := httpx.ParseJSInt64(raw)
	if !ok {
		return 3072
	}
	return max(512, n)
}

// loadVisualStudioEnvironment is env with what Visual Studio's command file
// in NEODESK_CLIENT_VSDEVCMD sets for a build for this machine, on Windows.
// The command shell runs here only, with this one command: it is not on the
// provider's list of tools.
func (b *localBuilder) loadVisualStudioEnvironment(ctx context.Context, env map[string]string) (map[string]string, error) {
	if !b.windows {
		return env, nil
	}
	vsDevCmd := env["NEODESK_CLIENT_VSDEVCMD"]
	if vsDevCmd == "" {
		vsDevCmd = b.get("NEODESK_CLIENT_VSDEVCMD")
	}
	if vsDevCmd == "" {
		return env, nil
	}
	if !files.Exists(vsDevCmd) {
		return nil, codeError("local_builder_toolchain_invalid:NEODESK_CLIENT_VSDEVCMD")
	}
	arch := "amd64"
	if b.s.opts.GOARCH == "arm64" {
		arch = "arm64"
	}
	// /u has set write UTF-16, so names and paths keep every letter
	var out bytes.Buffer
	res, err := b.s.opts.Run.Run(ctx, Command{
		Name: "cmd.exe",
		Args: []string{"/u", "/d", "/c", "call", vsDevCmd, "-no_logo", "-arch=" + arch, "-host_arch=" + arch, ">nul", "&&", "set"},
		Dir:  filepath.Dir(vsDevCmd), Env: envList(env), Stdout: &out,
	})
	if err != nil {
		return nil, err
	}
	loaded := environmentOf(out.Bytes())
	if res.Code != 0 || len(loaded) == 0 {
		return nil, codeError("local_builder_toolchain_invalid:NEODESK_CLIENT_VSDEVCMD")
	}
	return loaded, nil
}

// environmentOf reads the NAME=value lines cmd's set writes as UTF-16. The
// search path is PATH, however Windows spells it.
func environmentOf(raw []byte) map[string]string {
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	env := map[string]string{}
	for line := range strings.Lines(string(utf16.Decode(units))) {
		name, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if !ok || name == "" {
			continue
		}
		if strings.EqualFold(name, "PATH") {
			name = "PATH"
		}
		env[name] = value
	}
	return env
}

// ensureFlutterRustBridge generates the Rust and Dart bridge files when
// the source lacks them.
func (b *localBuilder) ensureFlutterRustBridge(ctx context.Context, sourceDir string, env map[string]string) error {
	bridgeRust := filepath.Join(sourceDir, "src", "bridge_generated.rs")
	bridgeDart := filepath.Join(sourceDir, "flutter", "lib", "generated_bridge.dart")
	if files.Exists(bridgeRust) && files.Exists(bridgeDart) {
		return nil
	}
	codegenRoot := b.get("NEODESK_CLIENT_BRIDGE_CODEGEN_ROOT")
	if codegenRoot == "" {
		codegenRoot = filepath.Join(b.toolchainRoot(), "bridge-codegen")
	}
	installed := filepath.Join(codegenRoot, "bin", b.executableNames("flutter_rust_bridge_codegen")[0])
	codegen := b.toolPath("flutter_rust_bridge_codegen", installed)
	cargo := b.toolPath("cargo", env["NEODESK_CLIENT_CARGO"])
	flutter := b.toolPath("flutter", env["NEODESK_CLIENT_FLUTTER"])
	dart := b.toolPath("dart", filepath.Join(filepath.Dir(flutter), "cache", "dart-sdk", "bin", "dart"))
	if err := os.MkdirAll(codegenRoot, 0o777); err != nil {
		return nodeFSError(err, "mkdir", codegenRoot)
	}
	if !files.Exists(codegen) {
		install, err := b.run(ctx, cargo, []string{"install", "flutter_rust_bridge_codegen", "--version", "1.80.1", "--features", "uuid", "--locked", "--root", codegenRoot}, sourceDir, env)
		if err != nil {
			return err
		}
		if install.Code != 0 {
			return codeError("local_builder_bridge_codegen_install_failed:" + httpx.JSLast(install.Stderr, 4000))
		}
		codegen = installed
	}
	pub, err := b.run(ctx, flutter, []string{"pub", "get"}, filepath.Join(sourceDir, "flutter"), env)
	if err != nil {
		return err
	}
	if pub.Code != 0 {
		return codeError("local_builder_flutter_pub_get_failed:" + httpx.JSLast(pub.Stderr, 4000))
	}
	ffigen, err := b.run(ctx, dart, []string{"pub", "global", "activate", "ffigen", "--version", "5.0.1"}, sourceDir, env)
	if err != nil {
		return err
	}
	if ffigen.Code != 0 {
		return codeError("local_builder_ffigen_install_failed:" + httpx.JSLast(ffigen.Stderr, 4000))
	}
	args := []string{"--rust-input", "./src/flutter_ffi.rs", "--dart-output", "./flutter/lib/generated_bridge.dart", "--c-output", "./flutter/macos/Runner/bridge_generated.h"}
	if b.windows && env["LIBCLANG_PATH"] != "" {
		args = append(args, "--llvm-path", filepath.Dir(env["LIBCLANG_PATH"]))
	} else if files.Exists("/usr/lib/llvm-18") {
		args = append(args, "--llvm-path", "/usr/lib/llvm-18")
	}
	generated, err := b.run(ctx, codegen, args, sourceDir, env)
	if err != nil {
		return err
	}
	if generated.Code != 0 {
		return codeError("local_builder_bridge_codegen_failed:" + httpx.JSLast(generated.Stderr, 4000))
	}
	macHeader := filepath.Join(sourceDir, "flutter", "macos", "Runner", "bridge_generated.h")
	if files.Exists(macHeader) {
		if err := copyFile(macHeader, filepath.Join(sourceDir, "flutter", "ios", "Runner", "bridge_generated.h")); err != nil {
			return err
		}
	}
	if !files.Exists(bridgeRust) || !files.Exists(bridgeDart) {
		return codeError("local_builder_bridge_codegen_incomplete")
	}
	return nil
}

// assertNoExternalConfig refuses a tree with a custom.txt (any case) or a
// marker for one: a Support build carries its configuration inside.
func assertNoExternalConfig(root string) error {
	stack := []string{root}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := os.ReadDir(current)
		if err != nil {
			return nodeFSError(err, "scandir", current)
		}
		for _, e := range entries {
			full := filepath.Join(current, e.Name())
			if e.IsDir() {
				stack = append(stack, full)
			} else if strings.ToLower(e.Name()) == "custom.txt" || e.Name() == ".custom-txt-here" {
				return codeError("local_builder_external_config_present")
			}
		}
	}
	return nil
}

// packageVersion is 0.0.0.<first 12 hex digits of the commit>, or
// 0.0.0.local.
func packageVersion(request any) string {
	commit := strings.ToLower(goapi.String(goapi.Or(prop(request, "clientCommit"), "")))
	commit = jsjson.Slice(commit, 12)
	var b strings.Builder
	for _, c := range commit {
		if (c >= 'a' && c <= 'f') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "0.0.0.local"
	}
	return "0.0.0." + b.String()
}

type linuxBundle struct {
	arch, targetName, stage string
}

func generationOf(request any) string { return goapi.String(prop(request, "generationId")) }

// The name of the Linux packages of a Companion bundle and their folder
// below /opt, and the package name from before the rename, which a new
// package replaces in place.
const (
	linuxPackage    = "neodesk-companion"
	oldLinuxPackage = "neodesk-support"
)

// stageLinuxRoot lays the bundle out below root as a package installs it:
// the folder below /opt and the command in /usr/bin.
func stageLinuxRoot(root string, bundle linuxBundle) error {
	opt := filepath.Join(root, "opt", linuxPackage)
	if err := os.MkdirAll(opt, 0o777); err != nil {
		return nodeFSError(err, "mkdir", opt)
	}
	if err := copyTree(filepath.Join(bundle.stage, "bundle"), opt); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o777); err != nil {
		return err
	}
	if err := os.Symlink("/opt/"+linuxPackage+"/neodesk", filepath.Join(root, "usr", "bin", "neodesk")); err != nil {
		return nodeFSError(err, "symlink", "/opt/"+linuxPackage+"/neodesk")
	}
	return nil
}

func (b *localBuilder) packageLinuxDeb(ctx context.Context, request any, target *goapi.Object, bundle linuxBundle, outputDir string) (string, error) {
	root := filepath.Join(outputDir, "packages", bundle.targetName+"-deb")
	_ = os.RemoveAll(root)
	debian := filepath.Join(root, "DEBIAN")
	if err := os.MkdirAll(debian, 0o777); err != nil {
		return "", nodeFSError(err, "mkdir", debian)
	}
	if err := stageLinuxRoot(root, bundle); err != nil {
		return "", err
	}
	debArch := "amd64"
	if target.Get("arch") == "arm64" {
		debArch = "arm64"
	}
	control := strings.Join([]string{
		"Package: " + linuxPackage,
		"Version: " + packageVersion(request),
		"Architecture: " + debArch,
		"Section: net",
		"Priority: optional",
		"Maintainer: NeoDesk",
		"Replaces: " + oldLinuxPackage,
		"Conflicts: " + oldLinuxPackage,
		"Provides: " + oldLinuxPackage,
		"Description: NeoDesk Companion",
		" NeoDesk Companion with signed server configuration.",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(root, "DEBIAN", "control"), []byte(control), 0o666); err != nil {
		return "", err
	}
	artifact := filepath.Join(outputDir, linuxPackage+"-"+generationOf(request)+"-linux-"+bundle.arch+".deb")
	res, err := b.run(ctx, "dpkg-deb", []string{"--build", root, artifact}, "", nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", codeError("local_builder_deb_failed:" + httpx.JSLast(res.Stderr, 2000))
	}
	return artifact, nil
}

func (b *localBuilder) packageLinuxRpm(ctx context.Context, request any, bundle linuxBundle, outputDir string) (string, error) {
	top := filepath.Join(outputDir, "packages", bundle.targetName+"-rpm")
	specDir, sources := filepath.Join(top, "SPECS"), filepath.Join(top, "SOURCES")
	_ = os.RemoveAll(top)
	for _, dir := range []string{specDir, sources} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return "", nodeFSError(err, "mkdir", dir)
		}
	}
	if err := copyTree(bundle.stage, filepath.Join(sources, "bundle")); err != nil {
		return "", err
	}
	version := packageVersion(request)
	spec := strings.Join([]string{
		"Name: " + linuxPackage,
		"Version: " + version,
		"Release: 1",
		"Summary: NeoDesk Companion",
		"License: AGPL-3.0",
		"BuildArch: " + bundle.arch,
		"Obsoletes: " + oldLinuxPackage,
		"Provides: " + oldLinuxPackage,
		"%description",
		"NeoDesk Companion with signed server configuration.",
		"%prep",
		"%build",
		"%install",
		"mkdir -p %{buildroot}/opt/" + linuxPackage,
		"cp -a %{_sourcedir}/bundle/bundle/. %{buildroot}/opt/" + linuxPackage + "/",
		"mkdir -p %{buildroot}/usr/bin",
		"ln -s /opt/" + linuxPackage + "/neodesk %{buildroot}/usr/bin/neodesk",
		"%files",
		"/opt/" + linuxPackage,
		"/usr/bin/neodesk",
		"%changelog",
		"* Mon Oct 05 2026 NeoDesk <support@neodesk.local> - 0.0.0-1",
		"- Build signed NeoDesk Companion.",
		"",
	}, "\n")
	specPath := filepath.Join(specDir, linuxPackage+".spec")
	if err := os.WriteFile(specPath, []byte(spec), 0o666); err != nil {
		return "", err
	}
	res, err := b.run(ctx, "rpmbuild", []string{"--define", "_topdir " + top, "-bb", specPath}, "", nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", codeError("local_builder_rpm_failed:" + httpx.JSLast(res.Stderr, 2000))
	}
	artifact := filepath.Join(outputDir, linuxPackage+"-"+generationOf(request)+"-linux-"+bundle.arch+".rpm")
	built := filepath.Join(top, "RPMS", bundle.arch, linuxPackage+"-"+version+"-1."+bundle.arch+".rpm")
	if !files.Exists(built) {
		return "", codeError("local_builder_rpm_output_missing:" + built)
	}
	if err := os.Rename(built, artifact); err != nil {
		return "", nodeFSError(err, "rename", built)
	}
	return artifact, nil
}

func (b *localBuilder) packageLinuxArch(ctx context.Context, request any, bundle linuxBundle, outputDir string) (string, error) {
	root := filepath.Join(outputDir, "packages", bundle.targetName+"-arch")
	_ = os.RemoveAll(root)
	if err := stageLinuxRoot(root, bundle); err != nil {
		return "", err
	}
	info := strings.Join([]string{
		"pkgname = " + linuxPackage,
		"pkgbase = " + linuxPackage,
		"pkgver = 0.0.0-1",
		"pkgdesc = NeoDesk Companion",
		"replaces = " + oldLinuxPackage,
		"conflicts = " + oldLinuxPackage,
		"provides = " + oldLinuxPackage,
		"url = https://neodesk.eu",
		"builddate = 1791158400",
		"packager = NeoDesk",
		"arch = " + bundle.arch,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(root, ".PKGINFO"), []byte(info), 0o666); err != nil {
		return "", err
	}
	artifact := filepath.Join(outputDir, linuxPackage+"-"+generationOf(request)+"-linux-"+bundle.arch+".pkg.tar.zst")
	res, err := b.run(ctx, "tar", []string{"--zstd", "-cf", artifact, "."}, root, nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", codeError("local_builder_arch_failed:" + httpx.JSLast(res.Stderr, 2000))
	}
	return artifact, nil
}

func (b *localBuilder) packageTarget(ctx context.Context, request any, target *goapi.Object, sourceDir, outputDir string) (string, error) {
	platform, archName, format := goapi.String(target.Get("platform")), goapi.String(target.Get("arch")), goapi.String(target.Get("format"))
	arch := providerArch(archName)
	targetName := platform + "-" + arch + "-" + format
	stage := filepath.Join(outputDir, "stage", targetName)
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o777); err != nil {
		return "", nodeFSError(err, "mkdir", stage)
	}
	if platform == "windows" {
		source := filepath.Join(sourceDir, "flutter", "build", "windows", archName, "runner", "Release")
		if !files.Exists(source) {
			return "", codeError("local_builder_output_missing:" + source)
		}
		if err := copyTree(source, stage); err != nil {
			return "", err
		}
		if err := assertNoExternalConfig(stage); err != nil {
			return "", err
		}
		zipPath := filepath.Join(outputDir, linuxPackage+"-"+generationOf(request)+"-"+targetName+".zip")
		if err := writeFolderZip(stage, targetName, zipPath); err != nil {
			return "", err
		}
		return zipPath, nil
	}
	var source string
	if platform == "linux" {
		candidates := []string{
			filepath.Join(sourceDir, "flutter", "build", "linux", archName, "release", "bundle"),
			// the client's build script names the Linux folder x64 also on
			// an ARM64 host
			filepath.Join(sourceDir, "flutter", "build", "linux", "x64", "release", "bundle"),
		}
		source = candidates[0]
		for _, c := range candidates {
			if files.Exists(c) {
				source = c
				break
			}
		}
	} else {
		// The app bundle has the client's product name: NeoDesk Companion
		// or NeoDesk Desktop since the rename, NeoDesk Client before
		release := filepath.Join(sourceDir, "flutter", "build", "macos", "Build", "Products", "Release")
		source = filepath.Join(release, "NeoDesk Client.app")
		for _, name := range []string{"NeoDesk Companion.app", "NeoDesk Desktop.app"} {
			if files.Exists(filepath.Join(release, name)) {
				source = filepath.Join(release, name)
				break
			}
		}
	}
	if !files.Exists(source) {
		return "", codeError("local_builder_output_missing:" + source)
	}
	// A Linux package is built from stage/bundle, an archive holds the
	// folder under its own name
	packaged := platform == "linux" && format != "portable"
	folder := filepath.Base(source)
	if packaged {
		folder = "bundle"
	}
	if err := copyTree(source, filepath.Join(stage, folder)); err != nil {
		return "", err
	}
	if err := assertNoExternalConfig(stage); err != nil {
		return "", err
	}
	if packaged {
		bundle := linuxBundle{arch: arch, targetName: targetName, stage: stage}
		switch format {
		case "deb":
			return b.packageLinuxDeb(ctx, request, target, bundle, outputDir)
		case "rpm":
			return b.packageLinuxRpm(ctx, request, bundle, outputDir)
		case "arch":
			return b.packageLinuxArch(ctx, request, bundle, outputDir)
		}
		return "", codeError("local_builder_format_unsupported:" + format)
	}
	archivePath := filepath.Join(outputDir, linuxPackage+"-"+generationOf(request)+"-"+targetName+".tar.gz")
	res, err := b.run(ctx, "tar", []string{"-czf", archivePath, targetName}, filepath.Dir(stage), nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", codeError("local_builder_tar_failed:" + httpx.JSLast(res.Stderr, 2000))
	}
	return archivePath, nil
}
