package backup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// damageTable overwrites the first page of a table in the SQLite file.
func (in *install) damageTable(t *testing.T, table string) {
	t.Helper()
	var page, size int64
	if err := in.db.QueryRow(t.Context(), `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = ?`, table).Scan(&page, &size); err != nil {
		t.Fatal(err)
	}
	if err := in.db.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(in.dbPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if in.db, err = store.OpenSQLite(in.dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.db.Close() })
}

// hideTable reopens the PostgreSQL database as a role that may read every
// table but this one.
func (in *install) hideTable(t *testing.T, table string) {
	t.Helper()
	admin, role := in.db, randomName("bk_role_")
	for _, q := range []string{
		`CREATE ROLE ` + role, `GRANT SELECT ON ALL TABLES IN SCHEMA public TO ` + role, `REVOKE SELECT ON ` + table + ` FROM ` + role,
	} {
		mustExec(t, admin, q)
	}
	t.Cleanup(func() {
		mustExec(t, admin, `DROP OWNED BY `+role)
		mustExec(t, admin, `DROP ROLE `+role)
	})
	in.db = in.openWith(t, "-c role="+role)
}

// A table that can't be read makes an incomplete backup with everything
// else, which its name, its manifest and every check of it say. A restore
// says it too, and wants a yes when the accounts are missing.
func TestATableThatCannotBeReadMakesTheBackupIncomplete(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		ctx := t.Context()
		in := newInstall(t, dialect)
		in.seed(t)
		if dialect == "sqlite" {
			in.damageTable(t, "users")
		} else {
			in.hideTable(t, "users")
		}
		s := in.service(t, "x")
		archive, name, err := s.CreateFullBackup(ctx)
		var incomplete *IncompleteError
		if !errors.As(err, &incomplete) || !strings.HasSuffix(name, "-incomplete.tar.gz") {
			t.Fatalf("%s: %v", name, err)
		}
		// on SQLite the copy of the whole file fails too
		want := []string{"users"}
		if dialect == "sqlite" {
			want = append(want, serverDBEntry)
		}
		var names []string
		for _, m := range incomplete.Missing {
			names = append(names, m.Name())
			if m.Reason == "" {
				t.Errorf("no reason for %s", m.Name())
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("missing %q, want %q", names, want)
		}
		v := s.ValidateFullBackup(archive)
		if v.Valid || len(v.Errors) != 0 || !slices.Equal(v.Missing, incomplete.Missing) {
			t.Errorf("check: valid %v, errors %q, missing %v", v.Valid, v.Errors, v.Missing)
		}
		if !slices.Contains(v.Tables, "peers") || !slices.Contains(v.Tables, "folders") || slices.Contains(v.Tables, "users") {
			t.Errorf("tables %q", v.Tables)
		}

		to := newInstall(t, dialect)
		restore := to.service(t, "x")
		if gaps, err := restore.ArchiveGaps(ctx, archive); err != nil || !gaps.Incomplete || !slices.Equal(gaps.Missing, []string{"users"}) {
			t.Errorf("before the restore: %+v %v", gaps, err)
		}
		before := snapshot(t, to.db)
		if _, err := restore.RestoreFullBackup(ctx, archive, RestoreOptions{Database: true}); !errors.Is(err, ErrNoAccounts) {
			t.Errorf("a restore without accounts: %v", err)
		}
		if after := snapshot(t, to.db); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Error("the refused restore changed the database")
		}
		res, err := restore.RestoreFullBackup(ctx, archive, RestoreOptions{Database: true, WithoutAccounts: true})
		if err != nil || !res.Incomplete || !slices.Equal(res.Missing, []string{"users"}) || len(snapshot(t, to.db)["folders"]) == 0 {
			t.Errorf("the restore after a yes: %+v %v", res, err)
		}
	})
}

// A complete backup lists its tables, so a check finds one that is gone.
func TestACompleteBackupListsItsTables(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		in := newInstall(t, dialect)
		s := in.service(t, "x")
		archive, name, err := s.CreateFullBackup(t.Context())
		if err != nil || strings.Contains(name, "incomplete") {
			t.Fatalf("%s: %v", name, err)
		}
		v := s.ValidateFullBackup(archive)
		live, err := tableNames(t.Context(), in.db)
		if err != nil || !v.Valid || !v.Listed || !slices.Equal(v.Tables, live) {
			t.Fatalf("valid %v, listed %v, %d tables of %d, %v", v.Valid, v.Listed, len(v.Tables), len(live), err)
		}
		manifest, _ := v.Files.Get("manifest.json")
		short, err := CreateTarGz([]Entry{{Name: "manifest.json", Data: manifest}, {Name: "console/data.json", Data: []byte(`{"tables":{"users":[]}}`)}}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if v := s.ValidateFullBackup(short); v.Valid || len(v.Missing) != len(live)-1 {
			t.Errorf("a dump without most tables: valid %v, %d missing", v.Valid, len(v.Missing))
		}
	})
}

// A file that is there and can't be read makes the backup incomplete, one
// that isn't there doesn't.
func TestAFileThatCannotBeReadMakesTheBackupIncomplete(t *testing.T) {
	in := newInstall(t, "sqlite")
	in.seed(t)
	if err := os.Symlink("nothing", filepath.Join(in.dataDir, "uploads", "0-link")); err != nil {
		t.Skip(err)
	}
	if _, _, err := in.service(t, "x").CreateFullBackup(t.Context()); err != nil {
		t.Fatalf("a link to nothing: %v", err)
	}
	// links to themselves can't be opened
	key := filepath.Join(in.keysPath, "id_ed25519")
	if err := errors.Join(os.Remove(key), os.Symlink("id_ed25519", key), os.Symlink("1-loop", filepath.Join(in.dataDir, "uploads", "1-loop")),
		os.WriteFile(filepath.Join(in.dataDir, "uploads", "zz-last"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	// nor does a certificate nothing needs, with HTTPS off
	s := in.service(t, "x")
	s.o.KeyFile = key
	archive, _, err := s.CreateFullBackup(t.Context())
	var incomplete *IncompleteError
	if !errors.As(err, &incomplete) || len(incomplete.Missing) != 2 || incomplete.Missing[0].Part != "console/uploads/1-loop" || incomplete.Missing[1].Part != "goserver/id_ed25519" {
		t.Fatalf("files that can't be opened: %v", err)
	}
	if v := in.service(t, "x").ValidateFullBackup(archive); v.Files == nil || !v.Files.Has("console/uploads/zz-last") {
		t.Error("the files after the one that can't be read are not in the archive")
	}
}

// What a working server can't read by design doesn't make its backup
// incomplete: the system's own folder at the top of a disk that holds the
// uploads, and a CA file in a folder the server doesn't get into, which the
// console's HTTPS runs without.
func TestWhatAServerRunsWithoutIsNotMissing(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("needs a user whom file modes stop")
	}
	in := newInstall(t, "sqlite")
	in.seed(t)
	closed := t.TempDir()
	for _, dir := range []string{filepath.Join(in.dataDir, "uploads", "lost+found"), closed} {
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "ca.pem"), nil, 0o600), os.Chmod(dir, 0)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	s := in.service(t, "x")
	s.o.HTTPS, s.o.CAFile = true, filepath.Join(closed, "ca.pem")
	if _, _, err := s.CreateFullBackup(t.Context()); err != nil {
		t.Error(err)
	}
	// the console finds this one and can't open it: its HTTPS lacks it
	s.o.KeyFile = filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(s.o.KeyFile, nil, 0); err != nil {
		t.Fatal(err)
	}
	var incomplete *IncompleteError
	if _, _, err := s.CreateFullBackup(t.Context()); !errors.As(err, &incomplete) || len(incomplete.Missing) != 1 {
		t.Errorf("a key that can't be opened: %v", err)
	}
}

// An archive of an older version doesn't say what it lacks: a restore
// compares it with the tables of this server and names the accounts, the
// devices and the audit log first.
func TestGapsOfAnOlderArchive(t *testing.T) {
	in := newInstall(t, "sqlite")
	s := in.service(t, "x")
	live, err := tableNames(t.Context(), in.db)
	if err != nil {
		t.Fatal(err)
	}
	old := func(without ...string) []byte {
		return unlistedArchive(t, "2026-11-01", "4.3.4", slices.DeleteFunc(slices.Clone(live), func(name string) bool { return slices.Contains(without, name) }))
	}
	for _, c := range []struct {
		without, want []string
	}{
		{nil, nil},
		{[]string{"audit_log", "chat_messages", "peers", "users"}, []string{"users", "peers", "audit_log", "chat_messages"}},
	} {
		gaps, err := s.ArchiveGaps(t.Context(), old(c.without...))
		if err != nil || gaps.Incomplete || !slices.Equal(gaps.Missing, c.want) {
			t.Errorf("without %q: %+v %v", c.without, gaps, err)
		}
	}
}

// unlistedArchive is an older archive, whose manifest lists no tables.
func unlistedArchive(t *testing.T, created, version string, tables []string) []byte {
	t.Helper()
	archive, err := CreateTarGz([]Entry{
		{Name: "manifest.json", Data: []byte(`{"_format":"neodesk-full-backup","_version":2,"_created":"` + created + `","_console_version":"` + version + `","components":["console/data.json"]}`)},
		{Name: "console/data.json", Data: []byte(`{"_engine":"sqlite","tables":{"` + strings.Join(tables, `":[{"a":"{\"b\":[1"}],"`) + `":[]}}`)},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	return archive
}
