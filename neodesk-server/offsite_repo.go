package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/console/serverinfo"
)

const recoveryPayload = "neodesk-recovery"

var (
	recoveryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
	recoveryID   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type offsiteConfig struct {
	Installation    string   `json:"installation"`
	DataRepository  string   `json:"data_repository_env"`
	KeyRepository   string   `json:"key_repository_env"`
	StagingDir      string   `json:"staging_directory"`
	ConfigFiles     []string `json:"configuration_files"`
	EnvironmentKeys []string `json:"environment_keys"`
}

func readOffsiteConfig(path string) (offsiteConfig, error) {
	var cfg offsiteConfig
	if err := readRecoveryJSON(path, &cfg); err != nil {
		return cfg, fmt.Errorf("off-site configuration: %w", err)
	}
	if !recoveryName.MatchString(cfg.Installation) {
		return cfg, errors.New("installation must be a name of up to 63 letters, digits, dots, underscores or dashes")
	}
	if !filepath.IsAbs(cfg.DataRepository) || !filepath.IsAbs(cfg.KeyRepository) || cfg.DataRepository == cfg.KeyRepository {
		return cfg, errors.New("supply two different absolute repository environment file paths")
	}
	return cfg, nil
}

func readRecoveryJSON(path string, value any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected data after the JSON document")
	}
	return nil
}

type recoveryRepo struct {
	env       []string
	host, tag string
	url       string
	password  []byte
}

func openRecoveryRepos(ctx context.Context, cfg offsiteConfig) (data, keys recoveryRepo, err error) {
	data, err = readRecoveryRepo(cfg.DataRepository, cfg.Installation, "neodesk-data")
	if err != nil {
		return data, keys, fmt.Errorf("data repository: %w", err)
	}
	keys, err = readRecoveryRepo(cfg.KeyRepository, cfg.Installation, "neodesk-keys")
	if err != nil {
		return data, keys, fmt.Errorf("key repository: %w", err)
	}
	if err := checkResticVersion(ctx, data); err != nil {
		return data, keys, err
	}
	if data.url == keys.url || bytes.Equal(data.password, keys.password) {
		return data, keys, errors.New("the data and key repositories need different locations and passwords")
	}
	dataID, err := data.id(ctx)
	if err != nil {
		return data, keys, fmt.Errorf("data repository: %w", err)
	}
	keyID, err := keys.id(ctx)
	if err != nil {
		return data, keys, fmt.Errorf("key repository: %w", err)
	}
	if dataID == keyID {
		return data, keys, errors.New("the data and key repository paths lead to the same restic repository")
	}
	return data, keys, nil
}

// resticVersion is the first line of "restic version": "restic 0.18.0
// compiled with go1.24.1 on linux/amd64".
var resticVersion = regexp.MustCompile(`^restic (\d+)\.(\d+)\.(\d+)`)

// minResticMinor is the oldest restic 0.x the off-site backup works with:
// it reads the JSON answer of "restic tag --json", which restic prints
// from 0.18 on. An older restic tags the snapshot and prints text, and
// the backup would fail after it wrote the snapshots.
const minResticMinor = 18

// checkResticVersion refuses a restic older than 0.18 before anything is
// written, with the version it found.
func checkResticVersion(ctx context.Context, r recoveryRepo) error {
	out, err := r.command(ctx, "", "version")
	if err != nil {
		return fmt.Errorf("find the restic version: %w", err)
	}
	m := resticVersion.FindSubmatch(bytes.TrimSpace(out))
	if m == nil {
		return errors.New("find the restic version: restic version printed no version number")
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	if major == 0 && minor < minResticMinor {
		return fmt.Errorf("restic %s.%s.%s is too old: the off-site backup needs restic 0.%d or newer", m[1], m[2], m[3], minResticMinor)
	}
	return nil
}

func readRecoveryRepo(path, host, tag string) (recoveryRepo, error) {
	repo := recoveryRepo{host: host, tag: tag}
	text, err := os.ReadFile(path)
	if err != nil {
		return repo, err
	}
	vars := make(map[string]string)
	for _, line := range serverinfo.ParseEnvLines(string(text)).Entries {
		if line.Type != serverinfo.EnvPair {
			continue
		}
		switch line.Key {
		case "RESTIC_REPOSITORY", "RESTIC_PASSWORD_FILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_DEFAULT_REGION", "AWS_REGION", "AWS_PROFILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE", "RESTIC_CACERT", "RCLONE_CONFIG", "SSH_AUTH_SOCK":
			vars[line.Key] = line.Value
		default:
			return repo, fmt.Errorf("unsupported variable %q in %s", line.Key, path)
		}
	}
	repo.url = vars["RESTIC_REPOSITORY"]
	pass := vars["RESTIC_PASSWORD_FILE"]
	if repo.url == "" || !filepath.IsAbs(pass) {
		return repo, errors.New("RESTIC_REPOSITORY and an absolute RESTIC_PASSWORD_FILE are required")
	}
	repo.password, err = os.ReadFile(pass)
	if err != nil {
		return repo, err
	}
	repo.password = bytes.TrimSpace(repo.password)
	if len(repo.password) == 0 {
		return repo, errors.New("empty repository password file")
	}
	// Give each restic process only its backend credentials and the OS
	// settings it needs to find executables, certificates and user files.
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "APPDATA", "LOCALAPPDATA", "XDG_CACHE_HOME", "TMPDIR", "TMP", "TEMP", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if value, ok := os.LookupEnv(key); ok {
			repo.env = append(repo.env, key+"="+value)
		}
	}
	for key, value := range vars {
		repo.env = append(repo.env, key+"="+value)
	}
	return repo, nil
}

func (r recoveryRepo) command(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "restic", args...)
	cmd.Env, cmd.Dir = r.env, dir
	out, err := cmd.Output()
	if err != nil {
		// A restic backend URL or a backend error can contain credentials.
		// Keep raw diagnostics out of the scheduled service logs.
		return nil, fmt.Errorf("restic %s: %w", args[0], err)
	}
	return out, nil
}

func (r recoveryRepo) id(ctx context.Context) (string, error) {
	out, err := r.command(ctx, "", "cat", "config")
	if err != nil {
		return "", err
	}
	var cfg struct{ ID string }
	if err := json.Unmarshal(out, &cfg); err != nil || !recoveryID.MatchString(cfg.ID) {
		return "", errors.New("invalid restic repository identity")
	}
	return cfg.ID, nil
}

func (r recoveryRepo) backup(ctx context.Context, dir string) (string, error) {
	// restic can write an incomplete snapshot on a source I/O error. Only
	// tag the snapshot as recoverable after a successful backup command.
	out, err := r.command(ctx, dir, "backup", "--json", "--host", r.host, "--tag", r.tag+"-pending", recoveryPayload)
	if err != nil {
		return "", err
	}
	for line := range bytes.SplitSeq(out, []byte{'\n'}) {
		var status struct {
			Type string `json:"message_type"`
			ID   string `json:"snapshot_id"`
		}
		if json.Unmarshal(line, &status) == nil && status.Type == "summary" && recoveryID.MatchString(status.ID) {
			return r.publish(ctx, status.ID)
		}
	}
	return "", errors.New("restic did not report a snapshot ID")
}

func (r recoveryRepo) publish(ctx context.Context, id string) (string, error) {
	out, err := r.command(ctx, "", "tag", "--json", "--set", r.tag, id)
	if err != nil {
		return "", err
	}
	for line := range bytes.SplitSeq(out, []byte{'\n'}) {
		var change struct {
			Old string `json:"old_snapshot_id"`
			New string `json:"new_snapshot_id"`
		}
		if json.Unmarshal(line, &change) == nil && change.Old == id && recoveryID.MatchString(change.New) {
			return change.New, nil
		}
	}
	return "", errors.New("restic did not confirm snapshot publication")
}

func (r recoveryRepo) restore(ctx context.Context, snapshot, dir string) error {
	_, err := r.command(ctx, "", "restore", snapshot, "--host", r.host, "--tag", r.tag, "--target", dir, "--verify")
	return err
}

func validRecoverySnapshot(s string) bool {
	return s == "latest" || recoveryID.MatchString(s)
}
