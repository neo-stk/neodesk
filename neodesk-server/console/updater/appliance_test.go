package updater

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func makeTestBundle(t *testing.T, priv ed25519.PrivateKey, version, arch string, files map[string]string) string {
	t.Helper()
	stage := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(stage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outPath := filepath.Join(t.TempDir(), BundleName(version, arch))
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	err = WriteBundle(f, stage, BundleManifestData{
		Version:   version,
		Commit:    strings.Repeat("a", 40),
		Arch:      arch,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}, priv)
	f.Close()
	if err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	return outPath
}

func TestBundleCheckExtractAndSecurity(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := Keys{pub}
	bundle := makeTestBundle(t, priv, "4.2.0", "amd64", map[string]string{
		"appliance/apply.sh":                    "#!/bin/sh\necho ok\n",
		"dist/neodesk-server-4.2.0-linux-amd64": "bin",
	})

	m, err := CheckBundle(bundle, keys, "amd64")
	if err != nil {
		t.Fatalf("CheckBundle: %v", err)
	}
	if m.Version != "4.2.0" || len(m.Files) != 2 {
		t.Fatalf("unexpected manifest: %+v", m)
	}

	// Wrong arch refused.
	if _, err := CheckBundle(bundle, keys, "arm64"); !errors.Is(err, ErrBadBundle) {
		t.Fatalf("wrong arch: got %v, want ErrBadBundle", err)
	}

	// Valid extraction sets executable bit on .sh and no-extension files.
	extractDir := filepath.Join(t.TempDir(), "out")
	if _, err := ExtractBundle(bundle, extractDir, keys, "amd64"); err != nil {
		t.Fatalf("ExtractBundle: %v", err)
	}
	if info, err := os.Stat(filepath.Join(extractDir, "appliance", "apply.sh")); err != nil || info.Mode()&0o100 == 0 {
		t.Fatalf("apply.sh not executable: %v %v", info, err)
	}

	// Tampered bundle fails signature or hash check.
	raw, _ := os.ReadFile(bundle)
	raw[len(raw)-520] ^= 0xff
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	_ = os.WriteFile(tampered, raw, 0o644)
	if _, err := CheckBundle(tampered, keys, "amd64"); err == nil {
		t.Fatal("expected tampered bundle to fail")
	}

	// Tar containing a symlink or path traversal is refused.
	badTar := filepath.Join(t.TempDir(), "symlink.tar")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	manifestBytes, _ := json.Marshal(BundleManifestData{
		SchemaVersion: 1, Product: BundleProduct, Version: "4.2.0", Arch: "amd64",
		Files: []BundleFile{{Name: "a", SizeBytes: 1, SHA256: strings.Repeat("a", 64)}},
	})
	sig := ed25519.Sign(priv, manifestBytes)
	_ = tw.WriteHeader(&tar.Header{Name: BundleManifest, Mode: 0o644, Size: int64(len(manifestBytes)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(manifestBytes)
	_ = tw.WriteHeader(&tar.Header{Name: BundleSignature, Mode: 0o644, Size: int64(len(sig)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(sig)
	_ = tw.WriteHeader(&tar.Header{Name: "a", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	_ = tw.Close()
	_ = os.WriteFile(badTar, buf.Bytes(), 0o644)
	if _, err := CheckBundle(badTar, keys, "amd64"); !errors.Is(err, ErrBadBundle) {
		t.Fatalf("symlink tar: got %v, want ErrBadBundle", err)
	}
}

func TestApplianceRunInstallRollbackAndSpace(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := Keys{pub}
	dataDir := t.TempDir()
	workDir := filepath.Join(t.TempDir(), "work")
	bundle := makeTestBundle(t, priv, "4.2.0", "amd64", map[string]string{
		"appliance/apply.sh": "#!/bin/sh\n",
	})

	// Low disk space stops before changing anything and reports ReasonNoSpace.
	lowRun := ApplianceRun{
		DataDir: dataDir, WorkDir: workDir, Version: "4.1.0", Arch: "amd64", Keys: keys,
		BundleSize: func(context.Context, string, string) int64 { return 10 << 20 },
		Free:       func(string) (int64, uint64, error) { return 100 << 20, 1, nil },
	}
	res, err := lowRun.Run(context.Background(), ApplianceRequest{Action: ActionInstall, Version: "4.2.0"})
	if !errors.Is(err, ErrNoSpace) || res.Reason != ReasonNoSpace {
		t.Fatalf("low space: res=%+v err=%v", res, err)
	}

	// Upload + successful install -> OutcomeInstalled, progress cleared.
	f, _ := os.Open(bundle)
	m, fileName, err := WriteUpload(dataDir, f, keys, "amd64")
	f.Close()
	if err != nil || m.Version != "4.2.0" {
		t.Fatalf("WriteUpload: %v %+v", err, m)
	}
	installedVer := "4.1.0"
	goodRun := ApplianceRun{
		DataDir: dataDir, WorkDir: workDir, Version: "4.1.0", Arch: "amd64", Keys: keys,
		Free:      func(string) (int64, uint64, error) { return 10 << 30, 1, nil },
		Backup:    func(context.Context, string, []string) error { return nil },
		Install:   func(context.Context, string) error { installedVer = "4.2.0"; return nil },
		Installed: func(context.Context) string { return installedVer },
	}
	res, err = goodRun.Run(context.Background(), ApplianceRequest{Action: ActionInstall, Version: "4.2.0", File: fileName})
	if err != nil || res.Outcome != OutcomeInstalled {
		t.Fatalf("good install: res=%+v err=%v", res, err)
	}
	if ReadApplianceProgress(dataDir) != nil {
		t.Fatal("progress should be cleared after install")
	}

	// A backup that lacks something stops the update and is named in the
	// result; what the request accepts reaches the backup.
	f, _ = os.Open(bundle)
	_, fileName, err = WriteUpload(dataDir, f, keys, "amd64")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	var accepted []string
	lacksRun := goodRun
	lacksRun.Installed = func(context.Context) string { return "4.1.0" }
	lacksRun.Install = func(context.Context, string) error { t.Error("installed without a complete backup"); return nil }
	lacksRun.Backup = func(_ context.Context, _ string, accept []string) error {
		accepted = accept
		return &BackupLacksError{Missing: []MissingPart{{Name: "chat_messages", Reason: "damaged"}}}
	}
	res, err = lacksRun.Run(context.Background(), ApplianceRequest{Action: ActionInstall, Version: "4.2.0", File: fileName, AcceptMissing: []string{"users"}})
	if err == nil || res.Outcome != OutcomeFailed || res.Reason != ReasonBackupLacks || len(accepted) != 1 || accepted[0] != "users" {
		t.Fatalf("incomplete backup: res=%+v err=%v accepted=%v", res, err, accepted)
	}
	if last := ReadApplianceResult(dataDir); last == nil || len(last.Missing) != 1 || last.Missing[0].Name != "chat_messages" {
		t.Fatalf("the stored result %+v names nothing missing", last)
	}

	// Failed install where old binary remains -> OutcomeRolledBack.
	f, _ = os.Open(bundle)
	_, fileName, err = WriteUpload(dataDir, f, keys, "amd64")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	rollbackRun := ApplianceRun{
		DataDir: dataDir, WorkDir: workDir, Version: "4.1.0", Arch: "amd64", Keys: keys,
		Free:      func(string) (int64, uint64, error) { return 10 << 30, 1, nil },
		Install:   func(context.Context, string) error { return errors.New("health failed") },
		Installed: func(context.Context) string { return "4.1.0" },
	}
	res, err = rollbackRun.Run(context.Background(), ApplianceRequest{Action: ActionInstall, Version: "4.2.0", File: fileName})
	if err == nil || res.Outcome != OutcomeRolledBack {
		t.Fatalf("rollback install: res=%+v err=%v", res, err)
	}

	// GoBack -> OutcomeWentBack.
	goBackRun := ApplianceRun{
		DataDir: dataDir, WorkDir: workDir, Version: "4.2.0", Arch: "amd64", Keys: keys,
		GoBack:    func(context.Context) error { return nil },
		Installed: func(context.Context) string { return "4.1.0" },
	}
	res, err = goBackRun.Run(context.Background(), ApplianceRequest{Action: ActionGoBack})
	if err != nil || res.Outcome != OutcomeWentBack || res.To != "4.1.0" {
		t.Fatalf("go back: res=%+v err=%v", res, err)
	}
}

// A key that may not sign in yet waits until the request the screen showed is
// confirmed there; until then SSH stays as it is. Keys that may sign in already
// and switching off need no confirmation.
func TestSSHNewKeysWaitForTheScreen(t *testing.T) {
	line := func() string {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		key, _ := ssh.NewPublicKey(pub)
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	}
	first, second := line(), line()
	var cmds []string
	root := t.TempDir()
	access := SSHAccess{Root: root, Run: func(_ context.Context, name string, args ...string) (string, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		// Windows, where this test runs too, renames nothing onto a read-only file
		_ = os.Chmod(root+SSHSudoers, 0o600)
		return "", nil
	}}
	ctx := context.Background()
	submit := func(keys ...string) SSHStatus {
		return access.Submit(ctx, SSHRequest{Enabled: len(keys) > 0, Keys: keys, By: "admin"})
	}
	confirm := func() SSHStatus {
		t.Helper()
		id, _, _, err := access.Pending()
		if err != nil {
			t.Fatal(err)
		}
		st, err := access.Confirm(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	if st := submit(first); st.Enabled || len(st.Confirm) != 1 || st.Error != "" || len(cmds) != 0 || len(access.allowed()) != 0 {
		t.Fatalf("a new key: %+v, ran %q", st, cmds)
	}
	shown, keys, _, err := access.Pending()
	if err != nil || len(keys) != 1 {
		t.Fatalf("waiting: %v %v", keys, err)
	}
	submit(second)
	if _, err := access.Confirm(ctx, shown); !errors.Is(err, ErrSSHNotWaiting) || len(access.allowed()) != 0 {
		t.Fatalf("a request that was replaced: %v, %v may sign in", err, access.allowed())
	}
	submit(first)
	if st := confirm(); !st.Enabled || len(st.Keys) != 1 || len(st.Confirm) != 0 || len(access.allowed()) != 1 {
		t.Fatalf("after the yes: %+v", st)
	}
	if st := submit(first); !st.Enabled || len(st.Confirm) != 0 {
		t.Fatalf("a key that may sign in already: %+v", st)
	}
	if st := submit(first, second); !st.Enabled || len(st.Keys) != 1 || len(st.Confirm) != 2 || len(access.allowed()) != 1 {
		t.Fatalf("a second key: %+v", st)
	}
	if st, err := access.Refuse("screen"); err != nil || !st.Enabled || len(st.Keys) != 1 {
		t.Fatalf("after a no: %+v %v", st, err)
	}
	if _, _, _, err := access.Pending(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still waiting after a no: %v", err)
	}
	submit(second)
	if st := submit(); st.Enabled || st.Error != "" || len(access.allowed()) != 0 {
		t.Fatalf("switched off: %+v", st)
	}
	if _, _, _, err := access.Pending(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still waiting after switching off: %v", err)
	}
}

func TestParseSSHKeysAndAccess(t *testing.T) {
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(edPub)
	edLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " alice@host"

	lines, keys, err := ParseSSHKeys("# comment\n\n" + edLine + "\n")
	if err != nil || len(lines) != 1 || len(keys) != 1 || keys[0].Comment != "alice@host" {
		t.Fatalf("ParseSSHKeys valid: %v %v %v", lines, keys, err)
	}

	// Options must be rejected.
	if _, _, err := ParseSSHKeys(`command="/bin/sh" ` + edLine); !errors.Is(err, ErrSSHBadKey) {
		t.Fatalf("expected options to be rejected, got %v", err)
	}

	// RSA < 2048 must be rejected.
	smallRSA, _ := rsa.GenerateKey(rand.Reader, 1024)
	rsaSSH, _ := ssh.NewPublicKey(&smallRSA.PublicKey)
	if _, _, err := ParseSSHKeys(string(ssh.MarshalAuthorizedKey(rsaSSH))); !errors.Is(err, ErrSSHBadKey) {
		t.Fatalf("expected 1024-bit RSA key to be rejected, got %v", err)
	}

	// SSHAccess enable & disable with stub runner.
	root := t.TempDir()
	var cmds []string
	access := SSHAccess{
		Root: root,
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			return "", nil
		},
	}
	st := access.Apply(context.Background(), SSHRequest{Enabled: true, Keys: lines, By: "admin"})
	if !st.Enabled || st.Error != "" || len(st.Keys) != 1 {
		t.Fatalf("SSHAccess on: %+v", st)
	}
	if _, err := os.Stat(root + filepath.Join(SSHKeysDir, SSHUser)); err != nil {
		t.Fatalf("authorized keys file not written: %v", err)
	}
	st = access.Apply(context.Background(), SSHRequest{Enabled: false, By: "admin"})
	if st.Enabled || st.Error != "" {
		t.Fatalf("SSHAccess off: %+v", st)
	}
	if _, err := os.Stat(root + filepath.Join(SSHKeysDir, SSHUser)); !os.IsNotExist(err) {
		t.Fatalf("authorized keys file should be removed: %v", err)
	}
}

func TestOSSettingsAndAccess(t *testing.T) {
	if err := (OSSettings{WindowStart: 24, WindowHours: 2}).Check(); !errors.Is(err, ErrOSSettings) {
		t.Fatalf("expected hour 24 refused, got %v", err)
	}
	if err := (OSSettings{WindowStart: 3, WindowHours: 9}).Check(); !errors.Is(err, ErrOSSettings) {
		t.Fatalf("expected 9h refused, got %v", err)
	}
	wrap := OSSettings{WindowStart: 23, WindowHours: 3, Restart: true}
	if !wrap.InWindow(time.Date(2026, 1, 2, 1, 30, 0, 0, time.UTC)) {
		t.Fatal("01:30 should be inside 23:00+3h window")
	}
	if wrap.InWindow(time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)) {
		t.Fatal("02:00 should be outside 23:00+3h window")
	}

	root := t.TempDir()
	access := OSAccess{
		Root: root,
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			switch name {
			case "apt-get":
				return "Inst openssl [3.0-1] (3.0-2 Debian-Security:13/stable-security [amd64])\nInst curl [8.0] (8.1 Debian:13/stable [amd64])\n", nil
			case "timedatectl":
				return "yes\n", nil
			}
			return "", nil
		},
	}
	if err := access.Apply(context.Background(), OSSettings{WindowStart: 5, WindowHours: 2, Restart: false}); err != nil {
		t.Fatalf("OSAccess.Apply: %v", err)
	}
	st := access.Status(context.Background(), nil)
	if st.Updates != 2 || st.SecurityUpdates != 1 || !st.ClockSynced || st.Settings.WindowStart != 5 || st.Settings.WindowHours != 2 || st.Settings.Restart {
		t.Fatalf("unexpected OSStatus: %+v", st)
	}
}

func TestDockerHelperModeVsRawDocker(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sha := strings.Repeat("c", 40)
	manifestObj := Manifest{
		SchemaVersion: 1, Product: Product, Version: "4.2.0", Channel: "stable",
		Owner: "neodeskapp", Repo: "neodesk", Branch: "main", SHA: sha,
		Files: []ManifestFile{{Path: "neodesk-server-linux-amd64", SHA256: strings.Repeat("d", 64), Size: 100}},
	}
	manifestBytes, _ := json.Marshal(manifestObj)
	sig := ed25519.Sign(priv, CanonicalPayload(manifestObj.Signed()))
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases/latest"):
			body := `{"tag_name":"v4.2.0","name":"v4.2.0","published_at":"2026-12-20T00:00:00Z","author":{"login":"ci"},"assets":[{"name":"manifest.json","browser_download_url":"https://github.com/neo-stk/neodesk/releases/download/v4.2.0/manifest.json","size":10},{"name":"manifest.sig","browser_download_url":"https://github.com/neo-stk/neodesk/releases/download/v4.2.0/manifest.sig","size":10},{"name":"neodesk-server-linux-amd64","browser_download_url":"https://github.com/neo-stk/neodesk/releases/download/v4.2.0/neodesk-server-linux-amd64","size":100}]}`
			return jsonResp(200, body), nil
		case strings.HasSuffix(req.URL.Path, "manifest.json"):
			return jsonResp(200, string(manifestBytes)), nil
		case strings.HasSuffix(req.URL.Path, "manifest.sig"):
			return jsonResp(200, encodeBase64(sig)), nil
		default:
			return jsonResp(404, `{}`), nil
		}
	})

	// 1. Raw Docker (no helper.json) still refuses preflight and install.
	rawData := t.TempDir()
	rawSvc := New(Options{
		DataDir: rawData, Version: "4.1.0", Commit: strings.Repeat("1", 40),
		Docker: true, Keys: Keys{pub}, Transport: rt, GOOS: "linux", GOARCH: "amd64",
		Getenv: func(k string) string {
			if k == "NEODESK_UPDATE_MODE" {
				return "image"
			}
			return ""
		},
	})
	if rawSvc.DockerHelperReady() {
		t.Fatal("raw Docker without helper.json should not be DockerHelperReady")
	}
	if pf := rawSvc.Preflight(context.Background(), sha); pf.Ready || pf.DockerHelper {
		t.Fatalf("raw Docker preflight should be blocked: %+v", pf)
	}
	if _, err := rawSvc.Install(context.Background(), InstallOptions{SHA: sha}); err == nil {
		t.Fatal("raw Docker install should fail")
	}

	// 2. Symlink helper.json must be rejected.
	symData := t.TempDir()
	symHelperDir := DockerHelperDir(symData)
	_ = os.MkdirAll(symHelperDir, 0o755)
	realTarget := filepath.Join(t.TempDir(), "real.json")
	_ = os.WriteFile(realTarget, []byte(`{"enabled":true}`), 0o644)
	_ = os.Symlink(realTarget, filepath.Join(symHelperDir, dockerHelperFile))
	symSvc := New(Options{DataDir: symData, Version: "4.1.0", Docker: true, Getenv: func(k string) string {
		if k == "NEODESK_UPDATE_MODE" {
			return "image"
		}
		return ""
	}})
	if symSvc.DockerHelperReady() {
		t.Fatal("symlink helper.json must be rejected")
	}

	// 3. Docker with regular helper.json enables preflight, install (writes request.json), and go-back.
	hData := t.TempDir()
	hDir := DockerHelperDir(hData)
	_ = os.MkdirAll(hDir, 0o755)
	_ = os.WriteFile(filepath.Join(hDir, dockerHelperFile), []byte(`{"enabled":true,"previous_version":"4.0.0"}`), 0o644)
	hSvc := New(Options{
		DataDir: hData, Version: "4.1.0", Commit: strings.Repeat("1", 40),
		Docker: true, Keys: Keys{pub}, Transport: rt, GOOS: "linux", GOARCH: "amd64",
		Getenv: func(k string) string {
			if k == "NEODESK_UPDATE_MODE" {
				return "image"
			}
			return ""
		},
	})
	if !hSvc.DockerHelperReady() {
		t.Fatal("expected DockerHelperReady with valid helper.json")
	}
	pf := hSvc.Preflight(context.Background(), sha)
	if !pf.Ready || !pf.DockerHelper {
		t.Fatalf("Docker helper preflight should be ready: %+v", pf)
	}
	res, err := hSvc.Install(context.Background(), InstallOptions{SHA: sha})
	if err != nil {
		t.Fatalf("Docker helper install: %v", err)
	}
	started, ok := res.(*DockerHelperStarted)
	if !ok || !started.HostUpdaterRequested || started.Version != "4.2.0" {
		t.Fatalf("unexpected install result: %#v", res)
	}
	reqRaw, err := os.ReadFile(filepath.Join(hDir, dockerHelperRequestFile))
	if err != nil || !strings.Contains(string(reqRaw), `"version": "4.2.0"`) {
		t.Fatalf("request.json not written properly: %v %s", err, reqRaw)
	}
	_ = os.Remove(filepath.Join(hDir, dockerHelperRequestFile))
	if err := hSvc.RequestDockerGoBack("admin"); err != nil {
		t.Fatalf("RequestDockerGoBack: %v", err)
	}
	reqRaw, _ = os.ReadFile(filepath.Join(hDir, dockerHelperRequestFile))
	if !strings.Contains(string(reqRaw), `"action": "go_back"`) {
		t.Fatalf("expected go_back request, got: %s", reqRaw)
	}

	// 4. Kubernetes with helper.json stays disabled.
	kSvc := New(Options{DataDir: hData, Version: "4.1.0", Docker: true, Kubernetes: true})
	if kSvc.DockerHelperReady() {
		t.Fatal("Kubernetes must never enable Docker helper")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func encodeBase64(b []byte) string { return base64.StdEncoding.EncodeToString(b) + "\n" }
