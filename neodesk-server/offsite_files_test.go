package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// The off-site backup takes the key of the integrations' secrets into the
// keys repository and nowhere else: without it a restored server holds
// the sealed webhook secrets and tokens and can't open them.
func TestOffsiteStagesIntegrationsKey(t *testing.T) {
	root := t.TempDir()
	server := filepath.Join(root, "server")
	consoleData := filepath.Join(root, "console-data")
	for _, dir := range []string{server, consoleData} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("NEODESK_ENV_FILE", "")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(server, "id_ed25519"), "server-key")
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

	for _, tc := range []struct {
		name, keysPath, keyDir string
	}{
		{"keys folder", server, server},
		{"data folder without a keys folder", "", consoleData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(tc.keyDir, integrations.KeyFileName)
			write(source, key)
			t.Cleanup(func() { os.Remove(source) })
			data, keys := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "keys")
			cfg := &config.Config{KeyFile: filepath.Join(server, "id_ed25519")}
			panel := &consoleconfig.Config{KeysPath: tc.keysPath, DataDir: consoleData, EnvPath: filepath.Join(root, "absent.env")}
			if err := stageRecoveryFiles(context.Background(), data, keys, offsiteConfig{}, cfg, panel, server, "", false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(keys, "server", integrations.KeyFileName))
			if err != nil {
				t.Fatalf("the keys repository lacks the integrations key: %v", err)
			}
			if string(got) != key {
				t.Fatalf("staged key = %q, want %q", got, key)
			}
			if _, err := os.Stat(filepath.Join(data, "server", integrations.KeyFileName)); !os.IsNotExist(err) {
				t.Fatalf("the data repository holds the integrations key: %v", err)
			}
		})
	}
}

// PostgreSQL and its tools refuse the settings of the server's pool that a
// database address may carry: the off-site backup leaves them out and
// keeps the rest.
func TestOffsiteAddressWithoutPoolSettings(t *testing.T) {
	for dsn, want := range map[string]string{
		"postgres://neodesk:p%40ss@db:5432/neodesk?pool_max_conns=20&sslmode=require": "postgres://neodesk:p%40ss@db:5432/neodesk?sslmode=require",
		"postgres://neodesk@db/neodesk?pool_max_conns=20&pool_min_conns=2":            "postgres://neodesk@db/neodesk",
		"postgres://neodesk@db/neodesk?sslmode=disable":                               "postgres://neodesk@db/neodesk?sslmode=disable",
	} {
		if got := withoutPoolSettings(dsn); got != want {
			t.Errorf("%s: %s, want %s", dsn, got, want)
		}
	}
}
