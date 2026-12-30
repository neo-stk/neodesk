package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/managedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/settingsbackup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/hub"
)

const (
	recoverySQLite = "server/db_v2.sqlite3"
	recoveryPG     = "database.sql"
	recoveryEnv    = "environment.json"
)

var recoveryEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type recoveryFile struct {
	name, source, variable string
	required               bool
}

func stageRecoveryFiles(ctx context.Context, data, keys string, options offsiteConfig, cfg *config.Config, panel *consoleconfig.Config, recordingBase, dsn string, postgres bool) error {
	paths := settingsbackup.FileOptions(panel, dsn)
	serverDir := filepath.Dir(cfg.KeyFile)
	// The console keeps the key of its integrations' secrets in its keys
	// folder, else its data folder; a restore puts it back into server/,
	// the restored keys folder.
	consoleKeys := panel.KeysPath
	if consoleKeys == "" {
		consoleKeys = panel.DataDir
	}
	keyFiles := []recoveryFile{
		{"server/id_ed25519", cfg.KeyFile, "KEY_FILE", true},
		{"server/id_ed25519.pub", cfg.KeyFile + ".pub", "", false},
		{"server/" + devicevault.KeyFileName, filepath.Join(serverDir, devicevault.KeyFileName), "", false},
		{"server/" + integrations.KeyFileName, filepath.Join(consoleKeys, integrations.KeyFileName), "", false},
		{"server/.api_key", filepath.Join(serverDir, ".api_key"), "", false},
		{"server/.remote_target_vault_key", filepath.Join(serverDir, ".remote_target_vault_key"), "", false},
		{"server/" + hub.KeyFileName, filepath.Join(serverDir, hub.KeyFileName), "", false},
		{"server/" + hub.CertFileName, filepath.Join(serverDir, hub.CertFileName), "", false},
		{"server/mesh_agent_server.pem", cfg.MeshAgentCertFile, "MESH_AGENT_CERT_FILE", os.Getenv("MESH_AGENT_CERT_FILE") != ""},
		{"data/.session_secret", filepath.Join(panel.DataDir, ".session_secret"), "", false},
		{recoveryRecordingKey(postgres), filepath.Join(recordingBase, recordings.KeyFileName), "", false},
		{"config/panel-public-key", panel.PubKeyPath, "PUB_KEY_PATH", os.Getenv("PUB_KEY_PATH") != ""},
		{"config/panel-api-key", panel.APIKeyPath, "API_KEY_PATH", false},
		{"config/panel-cert.pem", panel.CertFile, "SSL_CERT_PATH", true},
		{"config/panel-key.pem", panel.KeyFile, "SSL_KEY_PATH", true},
		{"config/panel-ca.pem", panel.CAFile, "SSL_CA_PATH", true},
		{"config/server-cert.pem", cfg.TLSCertFile, "TLS_CERT", true},
		{"config/server-key.pem", cfg.TLSKeyFile, "TLS_KEY", true},
		{"config/mesh-web-cert.pem", cfg.MeshWebCertFile, "MESH_WEB_CERT_FILE", true},
	}
	env, err := recoveryEnvironment(panel.EnvPath, options.EnvironmentKeys)
	if err != nil {
		return err
	}
	// Paths in the recovered dotenv are derived from the files that were copied.
	for _, entry := range keyFiles {
		if err := stageRecoveryFile(keys, entry, env); err != nil {
			return err
		}
	}
	if env["REMOTE_TARGET_VAULT_KEY"] == "" {
		key, err := os.ReadFile(filepath.Join(keys, "server", ".remote_target_vault_key"))
		if err == nil {
			env["REMOTE_TARGET_VAULT_KEY"] = strings.TrimSpace(string(key))
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, path := range options.ConfigFiles {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("configuration file %q must be an absolute path", path)
		}
		if err := copyRecoveryFile(path, filepath.Join(keys, "deployment", filepath.Base(path))); err != nil {
			return fmt.Errorf("stage deployment file: %w", err)
		}
	}
	for _, entry := range []recoveryFile{
		{"data/" + serverinfo.DurableBasename, paths.EndpointsFile, "", false},
		{"server/blocklist", cfg.BlocklistFile, "BLOCKLIST_FILE", false},
	} {
		if err := stageRecoveryFile(data, entry, env); err != nil {
			return err
		}
	}
	meshDestination := "server/mesh-recordings"
	if postgres {
		meshDestination = "data/mesh-recordings"
	}
	for _, dir := range []struct{ name, source string }{
		{"data/uploads", filepath.Join(panel.DataDir, "uploads")},
		{"data/fonts", panel.FontsDir},
		{meshDestination, filepath.Join(cfg.ServerDataDir(), "mesh-recordings")},
	} {
		err := copyRecoveryTree(ctx, dir.source, filepath.Join(data, dir.name))
		if err != nil && !errors.Is(err, errRecoveryTreeAbsent) {
			return err
		}
	}
	delete(env, "AUTH_DB_PATH")
	if !postgres && cfg.AuthDBPath != "" {
		if _, err := os.Stat(cfg.AuthDBPath); err == nil {
			if err := snapshotRecoverySQLite(ctx, cfg.AuthDBPath, filepath.Join(data, "console", "data", "auth.db")); err != nil {
				return fmt.Errorf("legacy auth database: %w", err)
			}
			env["AUTH_DB_PATH"] = "console/data/auth.db"
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return writeRecoveryJSON(filepath.Join(keys, recoveryEnv), env)
}

func stageRecoveryFile(root string, entry recoveryFile, env map[string]string) error {
	delete(env, entry.variable)
	if entry.source == "" {
		return nil
	}
	err := copyRecoveryFile(entry.source, filepath.Join(root, entry.name))
	if !entry.required && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if entry.variable != "" {
		env[entry.variable] = entry.name
	}
	return nil
}

func recoveryEnvironment(fallback string, extra []string) (map[string]string, error) {
	env := make(map[string]string)
	path := os.Getenv("NEODESK_ENV_FILE")
	if path == "" {
		path = fallback
	}
	text, err := os.ReadFile(path)
	if err != nil && !(os.Getenv("NEODESK_ENV_FILE") == "" && errors.Is(err, os.ErrNotExist)) {
		return nil, err
	}
	for _, e := range serverinfo.ParseEnvLines(string(text)).Entries {
		if e.Type == serverinfo.EnvPair && recoveryEnvKey.MatchString(e.Key) && env[e.Key] == "" {
			env[e.Key] = e.Value
		}
	}
	known := append(serverinfo.ParseEnvLines(managedconfig.Template()).Keys(), extra...)
	known = append(known, "JWT_SECRET", "ORG_PEER_VAULT_KEY", "REMOTE_TARGET_VAULT_KEY", "SESSION_SECRET", "API_KEY", "SIGNAL_PORT", "RELAY_PORT", "GO_API_PORT", "API_PORT", "CONSOLE_PORT", "MESH_ENABLED", "MODE", "NEODESK_SUPERVISOR")
	known = append(known, slices.Collect(maps.Keys(env))...)
	for _, key := range known {
		if !recoveryEnvKey.MatchString(key) {
			return nil, fmt.Errorf("invalid environment key %q", key)
		}
		if value := os.Getenv(key); value != "" {
			env[key] = value
		}
	}
	delete(env, "NEODESK_ENV_FILE")
	return env, nil
}

func recoveryRecordingKey(postgres bool) string {
	if postgres {
		return "data/" + recordings.KeyFileName
	}
	return "server/" + recordings.KeyFileName
}

func writeRecoveredEnv(payload, target, dsn string, env map[string]string, postgres bool) error {
	for _, name := range []string{"KEY_FILE", "MESH_AGENT_CERT_FILE", "PUB_KEY_PATH", "API_KEY_PATH", "SSL_CERT_PATH", "SSL_KEY_PATH", "SSL_CA_PATH", "TLS_CERT", "TLS_KEY", "MESH_WEB_CERT_FILE", "BLOCKLIST_FILE", "AUTH_DB_PATH"} {
		if rel := env[name]; rel != "" {
			if !filepath.IsLocal(rel) {
				return fmt.Errorf("bad recovered path for %s", name)
			}
			env[name] = filepath.Join(target, rel)
		}
	}
	for key, rel := range map[string]string{
		"DATA_DIR": "data", "CONSOLE_DIR": "console", "KEYS_PATH": "server",
		"RUSTDESK_DIR": "server", "RUSTDESK_PATH": "server", "DB_PATH": recoverySQLite,
		"AGENT_ARTIFACT_DIR": "data/agent-builds", "CONSOLE_DATA_DIR": "data",
	} {
		env[key] = filepath.Join(target, rel)
	}
	delete(env, "DB_URL")
	delete(env, "NEODESK_AUTH_DB_PATH")
	env["DB_TYPE"], env["DATABASE_URL"] = "sqlite", env["DB_PATH"]
	if postgres {
		env["DB_TYPE"], env["DATABASE_URL"] = "postgres", dsn
	}
	var text strings.Builder
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if !recoveryEnvKey.MatchString(key) {
			return errors.New("invalid environment key in recovered configuration")
		}
		fmt.Fprintf(&text, "%s=%s\n", key, serverinfo.EnvQuote(env[key]))
	}
	path := filepath.Join(payload, "console", ".env")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text.String()), 0o600)
}

// onlyRecoveryFiles returns an error for a restored snapshot that holds
// anything but files and folders: a backup writes nothing else
// (copyRecoveryTree).
func onlyRecoveryFiles(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !entry.Type().IsRegular() {
			name, _ := filepath.Rel(dir, path)
			err = fmt.Errorf("the snapshot holds %s, which is neither a file nor a folder", name)
		}
		return err
	})
}

var errRecoveryTreeAbsent = errors.New("source folder does not exist")

func copyRecoveryTree(ctx context.Context, source, dest string) error {
	if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
		return errRecoveryTreeAbsent
	} else if err != nil {
		return err
	}
	absSource, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(absSource, absDest); err == nil && filepath.IsLocal(rel) {
		return errors.New("the staging directory must be outside the backed-up folder " + source)
	}
	return fs.WalkDir(os.DirFS(source), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dest, name)
		if entry.IsDir() {
			return os.MkdirAll(path, 0o700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("cannot back up non-regular file %s", filepath.Join(source, name))
		}
		err = copyRecoveryFile(filepath.Join(source, name), path)
		if _, gone := os.Stat(filepath.Join(source, name)); errors.Is(err, os.ErrNotExist) && errors.Is(gone, os.ErrNotExist) {
			return nil // deleted since the folder was read
		}
		return err
	})
}

func copyRecoveryFile(source, dest string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(out, f, info.Size())
	return errors.Join(err, out.Close())
}

func validateRecoveryDeviceKey(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err == nil {
		_, err = devicevault.FromKey(key)
	}
	if err != nil {
		return errors.New("invalid device vault key")
	}
	return nil
}
