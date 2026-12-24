package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

// No backup holds the keys of sealed heartbeats, and a server restored from
// one starts with a new key.
func TestBackupHoldsNoHeartbeatKeys(t *testing.T) {
	ctx := context.Background()
	in := newInstall(t, "sqlite")
	in.seed(t)
	keyFolder := t.TempDir()
	keys := func(path string) (telemetrykeys.Key, string) {
		t.Helper()
		server, err := gosrvdb.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		if err := server.Migrate(); err != nil {
			t.Fatal(err)
		}
		vault, err := devicevault.Load(keyFolder)
		if err != nil {
			t.Fatal(err)
		}
		ring, err := telemetrykeys.Open(server, vault)
		if err != nil {
			t.Fatal(err)
		}
		key, ok := ring.Current()
		row, err := server.GetPrivate(telemetrykeys.StoreKey)
		if !ok || row == "" || err != nil {
			t.Fatalf("no key in use: %v", err)
		}
		return key, row
	}
	before, _ := keys(in.dbPath)

	archive, _, err := in.service(t, "x").CreateFullBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := ExtractTarGz(archive, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files.Names() {
		if data, _ := files.Get(name); bytes.Contains(data, []byte(before.ID)) {
			t.Errorf("%s holds the key %s", name, before.ID)
		}
	}
	data, ok := files.Get("goserver/db_v2.sqlite3")
	if !ok {
		t.Fatal("the archive has no database")
	}
	restored := filepath.Join(t.TempDir(), "db_v2.sqlite3")
	if err := os.WriteFile(restored, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if after, _ := keys(restored); after.ID == before.ID {
		t.Error("the restored server has the old key")
	}
	if again, _ := keys(in.dbPath); again.ID != before.ID {
		t.Error("the backup took the key away from the running server")
	}
}
