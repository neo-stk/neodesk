package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/contract"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestOffsiteRecovery is a recovery drill with disposable repositories and
// an S3 endpoint whose recordings and old-recordings buckets already exist.
func TestOffsiteRecovery(t *testing.T) {
	endpoint := os.Getenv("NEODESK_DRILL_S3")
	if endpoint == "" {
		t.Skip("set NEODESK_DRILL_S3 to run the off-site recovery drill")
	}
	t.Run("sqlite", func(t *testing.T) { drillOffsiteRecovery(t, endpoint, "") })
	if pg := os.Getenv("NEODESK_DRILL_POSTGRES"); pg != "" {
		t.Run("postgres", func(t *testing.T) { drillOffsiteRecovery(t, endpoint, pg) })
	}
}

func drillOffsiteRecovery(t *testing.T, endpoint, pg string) {
	ctx := t.Context()
	root, source := t.TempDir(), t.TempDir()
	path := filepath.Join(source, "db_v2.sqlite3")
	destination := ""
	if pg != "" {
		conn, err := pgx.Connect(ctx, pg)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		for i, suffix := range []string{"source", "target"} {
			name := fmt.Sprintf("drill_%d_%s", time.Now().UnixNano(), suffix)
			if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				conn, err := pgx.Connect(cleanupCtx, pg)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close(cleanupCtx)
				if _, err := conn.Exec(cleanupCtx, "DROP DATABASE "+name); err != nil {
					t.Error(err)
				}
			})
			dsn, err := url.Parse(pg)
			if err != nil {
				t.Fatal(err)
			}
			dsn.Path = "/" + name
			if i == 0 {
				path = dsn.String()
			} else {
				destination = dsn.String()
			}
		}
	}
	appData := source
	keyPath := filepath.Join(source, "identity")
	if _, err := crypto.LoadOrGenerateKeyPair(keyPath); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"DATA_DIR": appData, "KEY_FILE": keyPath, "KEYS_PATH": source,
		"CONSOLE_DIR": source, "DB_PATH": path, "DATABASE_URL": path,
		"GO_API_PORT": "25014", "SIGNAL_PORT": "25016", "RELAY_PORT": "25017", "CONSOLE_PORT": "25375",
		"MESH_ENABLED": "false", "JWT_SECRET": "disposable-restore-drill-signing-secret", "NEODESK_ENV_FILE": "",
	} {
		t.Setenv(key, value)
	}
	files := seedRecoveryDrill(t, path, source, endpoint)
	options := offsiteConfig{Installation: "recovery-drill", StagingDir: root}
	for _, kind := range []string{"data", "keys"} {
		repoURL := filepath.Join(root, "repo-"+kind)
		if base := os.Getenv("NEODESK_DRILL_REST_" + strings.ToUpper(kind)); base != "" {
			repoURL = strings.TrimRight(base, "/") + "/" + filepath.Base(filepath.Dir(root))
		}
		passwordFile := filepath.Join(root, kind+".password")
		drillWrite(t, passwordFile, kind+"-disposable-drill-password\n")
		env := filepath.Join(root, kind+".env")
		drillWrite(t, env, "RESTIC_REPOSITORY="+repoURL+"\nRESTIC_PASSWORD_FILE="+passwordFile+"\n")
		init := exec.CommandContext(ctx, "restic", "init")
		init.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repoURL, "RESTIC_PASSWORD_FILE="+passwordFile)
		if out, err := init.CombinedOutput(); err != nil {
			t.Fatalf("init %s repository: %v\n%s", kind, err, out)
		}
		if kind == "data" {
			options.DataRepository = env
		} else {
			options.KeyRepository = env
		}
	}
	configFile := filepath.Join(root, "offsite.json")
	if err := writeRecoveryJSON(configFile, options); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	if code := runBackup([]string{"--offsite", configFile}, nil, &output, &diagnostic); code != 0 {
		t.Fatalf("backup exited %d: %s", code, diagnostic.String())
	}
	id := strings.TrimSpace(output.String())
	if !recoveryID.MatchString(id) {
		t.Fatalf("invalid snapshot ID %q", id)
	}
	dataRepo, err := readRecoveryRepo(options.DataRepository, options.Installation, "neodesk-data")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := dataRepo.command(ctx, "", "ls", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{devicevault.KeyFileName, recordings.KeyFileName, "id_ed25519", recoveryEnv} {
		if bytes.Contains(entries, []byte(key)) {
			t.Fatalf("data repository contains %s", key)
		}
	}
	// Remove both original S3 recordings and the source directory. The
	// restore must read solely from the repositories.
	for _, f := range files {
		if f.s3 != nil {
			if err := f.s3.DeleteAll(ctx, f.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	output.Reset()
	diagnostic.Reset()
	if code := runBackup([]string{"--offsite", configFile}, nil, &output, &diagnostic); code == 0 || !strings.Contains(diagnostic.String(), "recordings: copy") {
		t.Fatalf("backup should fail when referenced S3 data is missing: %d, %s", code, diagnostic.String())
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "fresh")
	args := []string{"--offsite", configFile, "--target", target}
	if destination != "" {
		args = append(args, "--db", destination, "--snapshot", id)
	}
	output.Reset()
	diagnostic.Reset()
	if code := runRestore(args, nil, &output, &diagnostic); code != 0 {
		t.Fatalf("restore exited %d: %s", code, diagnostic.String())
	}
	envPath := strings.TrimSpace(output.String())
	for _, key := range []string{"JWT_SECRET", "GO_API_PORT", "MESH_ENABLED"} {
		if !bytes.Contains(readDrillFile(t, envPath), []byte(key+"="+os.Getenv(key))) {
			t.Fatalf("restored environment misses %s", key)
		}
	}
	verifyRecoveryDrill(t, envPath, files)
}

type drillRecording struct {
	id   string
	data string
	s3   *recordings.S3
}

const drillUserPassword = "Recovery-drill-admin-123!"
const drillDevicePassword = "disposable-device-password"
const drillDeviceID = "900100002"

func seedRecoveryDrill(t *testing.T, path, root, endpoint string) []drillRecording {
	t.Helper()
	ctx := t.Context()
	database, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword(drillUserPassword)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		database.CreateUser(&db.User{Username: "e2e_admin", PasswordHash: hash, Role: auth.RoleAdmin}),
		database.UpsertPeer(&db.Peer{ID: drillDeviceID, UUID: drillDeviceID, PK: make([]byte, 32)}),
		database.CreateOrganization(&db.Organization{ID: "drill", Slug: "drill", Name: "Recovery drill", Settings: "{}"}),
		database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "drill", DeviceID: drillDeviceID, Tags: "[]"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	vault, err := devicevault.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	nonce, ciphertext, err := vault.SealOrgPassword("drill", drillDeviceID, drillDevicePassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SaveOrgPeerCredential(&db.OrgPeerCredential{OrgID: "drill", PeerID: drillDeviceID, Nonce: nonce, Ciphertext: ciphertext, KeyID: devicevault.KeyID}); err != nil {
		t.Fatal(err)
	}
	store, closeDB, err := openBackupStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if err := recordings.Ensure(ctx, store); err != nil {
		t.Fatal(err)
	}
	svc := recordings.New(store, recordings.Options{DefaultFolder: filepath.Join(root, "recordings"), KeyPath: filepath.Join(root, recordings.KeyFileName), Warn: func(args ...any) { t.Log(args...) }})
	var files []drillRecording
	for _, bucket := range []string{"", "old-recordings", "recordings"} {
		var src *recordings.S3
		if bucket != "" {
			backend, secret := "s3", "drill-s3-secret"
			cfg := recordings.S3Config{Endpoint: endpoint, Bucket: bucket, Prefix: "test-prefix", PathStyle: true, AccessKey: "drill-access", SecretKey: secret}
			if err := svc.SaveSettings(ctx, recordings.SettingsChange{Storage: &backend, S3: &cfg, S3Secret: &secret}); err != nil {
				t.Fatal(err)
			}
			src = recordings.NewS3(cfg)
		}
		id, err := svc.Begin(ctx, recordings.Start{DeviceID: drillDeviceID, OrgID: "drill", Kind: recordings.KindTerminal, Format: "cast", Source: "browser", Mime: "application/x-asciicast"})
		if err != nil {
			t.Fatal(err)
		}
		header := "{\"version\":2,\"width\":80,\"height\":24}\n"
		event := fmt.Sprintf("[0.1,\"o\",\"Hello from %s\"]\n", bucket)
		if _, err := svc.AddPiece(ctx, id, 0, []byte(header), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AddPiece(ctx, id, int64(len(header)), []byte(event), 100); err != nil {
			t.Fatal(err)
		}
		if err := svc.SetHead(ctx, id, []byte(header), int64(len(header))); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Finish(ctx, id, recordings.StateFinished, "", 100); err != nil {
			t.Fatal(err)
		}
		files = append(files, drillRecording{id.ID, header + event, src})
	}
	return files
}

func verifyRecoveryDrill(t *testing.T, envPath string, files []drillRecording) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOffsiteRecoveryServer$")
	cmd.Dir = filepath.Join(filepath.Dir(filepath.Dir(envPath)), "server")
	cmd.Env = []string{"NEODESK_DRILL_SERVE=1", "NEODESK_ENV_FILE=" + envPath, "PATH=" + os.Getenv("PATH")}
	if root := os.Getenv("SYSTEMROOT"); root != "" {
		cmd.Env = append(cmd.Env, "SYSTEMROOT="+root)
	}
	log, err := os.CreateTemp(t.TempDir(), "server-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(string(readDrillFile(t, log.Name())))
		}
	}()
	base, _ := url.Parse("http://127.0.0.1:25375")
	httpClient := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for {
		r, err := httpClient.Get(base.String() + "/api/auth/login-page")
		if err == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("restored server did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	password := filepath.Join(t.TempDir(), "login.password")
	drillWrite(t, password, drillUserPassword)
	client, err := contract.NewClient(&contract.Settings{BaseURL: base, PasswordFile: password, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	user := client.NewSession("admin")
	if a, err := user.SignIn(); err != nil || !user.SignedIn() {
		t.Fatalf("sign in on restored server: %v, %+v", err, a)
	}
	for _, f := range files {
		a := user.Do(contract.Request{Method: http.MethodGet, Path: "/api/recordings/" + f.id + "/media"})
		want := sha256.Sum256([]byte(f.data))
		if a.Status != http.StatusOK || a.Body.SHA256 != hex.EncodeToString(want[:]) {
			t.Fatalf("open restored recording %s: %+v", f.id, a)
		}
	}
	challenge := user.Do(contract.Request{Method: http.MethodPost, Path: "/api/devices/" + drillDeviceID + "/connect-password/answer",
		Body: []byte(`{"salt":"drill-salt","challenge":"fresh-challenge"}`), ContentType: "application/json"})
	first := sha256.Sum256([]byte(drillDevicePassword + "drill-salt"))
	want := sha256.Sum256(append(first[:], "fresh-challenge"...))
	var answer struct {
		PasswordSet bool   `json:"password_set"`
		Answer      string `json:"answer"`
	}
	if challenge.Status != http.StatusOK || json.Unmarshal(challenge.Body.JSON, &answer) != nil || !answer.PasswordSet || answer.Answer != base64.StdEncoding.EncodeToString(want[:]) {
		t.Fatalf("use restored device credential: %+v", challenge)
	}
}

func TestOffsiteRecoveryServer(t *testing.T) {
	if os.Getenv("NEODESK_DRILL_SERVE") == "1" {
		os.Args = os.Args[:1]
		main()
	}
}

func drillWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readDrillFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
