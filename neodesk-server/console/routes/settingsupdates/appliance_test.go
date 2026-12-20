package settingsupdates_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

const (
	applianceTestPassword     = "Auth-Test-1!pass"
	applianceTestPasswordHash = "$2b$04$dc.l7nhzKvP8b8PwtYT8l.FDZS7Yuc7QUJEihx.CgXH6mUu3MnMBy"
)

func newApplianceWorld(t *testing.T, appliance, docker bool, keys updater.Keys) *world {
	t.Helper()
	consoleDir := t.TempDir()
	w := &world{gh: &github{}, env: map[string]string{}, console: consoleDir, exits: new(int)}
	w.World = routetest.New(t, routetest.Options{Config: func(cfg *config.Config) {
		cfg.ConsoleDir = consoleDir
		cfg.Appliance = appliance
	}})
	if _, err := w.DB.Exec(context.Background(), `UPDATE users SET password_hash = ? WHERE username = 'e2e_admin'`, applianceTestPasswordHash); err != nil {
		t.Fatalf("set admin password: %v", err)
	}
	bin := t.TempDir()
	w.binary = filepath.Join(bin, "neodesk-server")
	if err := os.WriteFile(w.binary, binaryFor("3.5.0", oldCommit), 0o755); err != nil {
		t.Fatal(err)
	}
	aside := false
	d := w.Server.Deps()
	d.Updater = updater.New(updater.Options{
		DataDir: w.DataDir, ConsoleDir: consoleDir, Version: "3.5.0", Commit: oldCommit,
		Docker: docker, Appliance: appliance,
		Getenv: func(k string) string { return w.env[k] }, Keys: keys, Transport: w.gh,
		Executable: func() (string, error) { return w.binary, nil }, GOOS: "linux", GOARCH: "amd64", RenameAside: &aside,
		RunVersion: fakeVersion, FreeSpace: func(string) (int64, error) { return 1 << 40, nil },
	})
	return w
}

func TestApplianceGuardsAndFlows(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := newApplianceWorld(t, true, false, updater.Keys{pub})
	viewer := w.As("viewer")
	admin := w.As("admin")

	applianceRoutes := [][2]string{
		{"GET", "/api/settings/updates/appliance"},
		{"POST", "/api/settings/updates/appliance/install"},
		{"POST", "/api/settings/updates/appliance/go-back"},
		{"PUT", "/api/settings/updates/appliance/ssh"},
		{"PUT", "/api/settings/updates/appliance/os"},
		{"POST", "/api/settings/updates/appliance/os/restart"},
	}
	for _, r := range applianceRoutes {
		if res := w.SignedOut().Do(r[0], r[1], `{}`); res.Status != http.StatusUnauthorized {
			t.Errorf("%s %s signed out: %d", r[0], r[1], res.Status)
		}
		if res := viewer.Do(r[0], r[1], `{}`); res.Status != http.StatusForbidden {
			t.Errorf("%s %s viewer: %d", r[0], r[1], res.Status)
		}
	}

	// GET appliance view reports appliance: true and default OS settings.
	getRes := admin.Do("GET", "/api/settings/updates/appliance", "")
	if getRes.Status != http.StatusOK {
		t.Fatalf("GET appliance: %d %s", getRes.Status, getRes.Body)
	}
	view := data(t, getRes.Body)["data"].(map[string]any)
	if view["appliance"] != true || view["can_upload"] != true {
		t.Fatalf("unexpected appliance view: %+v", view)
	}

	// SSH toggle requires password confirmation; missing password fails with 403/400.
	sshPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubKey, err := ssh.NewPublicKey(sshPub)
	if err != nil {
		t.Fatal(err)
	}
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pubKey)))

	noPass := admin.Do("PUT", "/api/settings/updates/appliance/ssh", `{"enabled":true,"keys":"`+keyLine+`"}`)
	if noPass.Status == http.StatusOK || noPass.Status == http.StatusAccepted {
		t.Fatalf("SSH without password should fail, got %d %s", noPass.Status, noPass.Body)
	}

	okSSH := admin.Do("PUT", "/api/settings/updates/appliance/ssh", `{"enabled":true,"keys":"`+keyLine+`","password":"`+applianceTestPassword+`"}`)
	if okSSH.Status != http.StatusAccepted {
		t.Fatalf("SSH with valid password: got %d %s, want 202", okSSH.Status, okSSH.Body)
	}
	if !updater.SSHRequestWaits(w.DataDir) {
		t.Fatal("expected ssh-request.json to be written")
	}

	// OS window update validates range and writes os-request.json.
	badOS := admin.Do("PUT", "/api/settings/updates/appliance/os", `{"window_start_hours":25,"window_hours":2,"restart":true}`)
	if badOS.Status != http.StatusBadRequest {
		t.Fatalf("bad OS window: got %d, want 400", badOS.Status)
	}
	okOS := admin.Do("PUT", "/api/settings/updates/appliance/os", `{"window_start_hours":4,"window_hours":3,"restart":false}`)
	if okOS.Status != http.StatusAccepted {
		t.Fatalf("valid OS window: got %d %s, want 202", okOS.Status, okOS.Body)
	}
	if !updater.OSRequestWaits(w.DataDir) {
		t.Fatal("expected os-request.json to be written")
	}

	// OS restart requires step-up password and writes os-restart-request.json.
	okRestart := admin.Do("POST", "/api/settings/updates/appliance/os/restart", `{"password":"`+applianceTestPassword+`"}`)
	if okRestart.Status != http.StatusAccepted {
		t.Fatalf("OS restart: got %d %s, want 202", okRestart.Status, okRestart.Body)
	}
	if !updater.OSRestartRequestWaits(w.DataDir) {
		t.Fatal("expected os-restart-request.json to be written")
	}

	// Upload rejects garbage tar and accepts a properly signed appliance bundle tar.
	badTar := admin.Do("POST", "/api/settings/updates/appliance/upload", "not a tar archive",
		"Content-Type", "application/x-tar", "X-Confirm-Password", applianceTestPassword)
	if badTar.Status != http.StatusBadRequest {
		t.Fatalf("garbage upload: got %d %s, want 400", badTar.Status, badTar.Body)
	}

	stage := t.TempDir()
	for rel, content := range map[string]string{
		"install/neodesk.sh":                     "#!/bin/sh\n",
		"dist/neodesk-server-4.2.0-linux-amd64":  "binary",
		"appliance/apply.sh":                     "#!/bin/sh\n",
	} {
		full := filepath.Join(stage, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(content), 0o644)
	}
	tarPath := filepath.Join(t.TempDir(), "bundle.tar")
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := updater.WriteBundle(f, stage, updater.BundleManifestData{
		Version: "4.2.0", Arch: "amd64", Commit: newCommit,
	}, priv); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	tarBytes, _ := os.ReadFile(tarPath)

	goodTar := admin.Do("POST", "/api/settings/updates/appliance/upload", string(tarBytes),
		"Content-Type", "application/x-tar", "X-Confirm-Password", applianceTestPassword)
	if goodTar.Status != http.StatusAccepted {
		t.Fatalf("valid bundle upload: got %d %s, want 202", goodTar.Status, goodTar.Body)
	}
	if !updater.ApplianceRequestWaits(w.DataDir) {
		t.Fatal("expected request.json after bundle upload")
	}
}

func TestDockerHelperApplianceViewAndGoBack(t *testing.T) {
	w := newApplianceWorld(t, false, true, updater.Keys{})
	w.env["NEODESK_UPDATE_MODE"] = "image"
	helperDir := updater.DockerHelperDir(w.DataDir)
	if err := os.MkdirAll(helperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperDir, "helper.json"), []byte(`{"enabled":true,"previous_version":"3.4.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	admin := w.As("admin")
	res := admin.Do("GET", "/api/settings/updates/appliance", "")
	if res.Status != http.StatusOK {
		t.Fatalf("GET appliance in docker helper mode: %d %s", res.Status, res.Body)
	}
	var parsed struct {
		Data struct {
			Appliance       bool   `json:"appliance"`
			DockerHelper    bool   `json:"docker_helper"`
			PreviousVersion string `json:"previous_version"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Data.Appliance || !parsed.Data.DockerHelper || parsed.Data.PreviousVersion != "3.4.0" {
		t.Fatalf("unexpected docker helper view: %+v", parsed.Data)
	}

	gb := admin.Do("POST", "/api/settings/updates/appliance/go-back", `{"password":"`+applianceTestPassword+`"}`)
	if gb.Status != http.StatusAccepted {
		t.Fatalf("docker helper go-back: %d %s", gb.Status, gb.Body)
	}
	reqBytes, err := os.ReadFile(filepath.Join(helperDir, "request.json"))
	if err != nil || !strings.Contains(string(reqBytes), `"go_back"`) {
		t.Fatalf("expected docker go_back request, got: %v %s", err, reqBytes)
	}
}
