package settingsbackup_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// damage overwrites the first page of a table of a SQLite file, and lets db
// find it as a start or a backup would.
func damage(t *testing.T, db *store.DB, path, table string) {
	t.Helper()
	ctx := t.Context()
	var page, size int64
	if err := db.QueryRow(ctx, `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = ?`, table).Scan(&page, &size); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	other, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var n int
	if err := db.SkipDamaged(table, other.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` NOT INDEXED`).Scan(&n)); err != nil {
		t.Fatal(err)
	}
}

// The repair of the Backups page: it names the damaged tables, wants the
// password and the tables as the page showed them, and refuses one that the
// server needs. The start after it writes the entry, and the restore of only
// the emptied tables leaves everything else alone.
func TestRepair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db_v2.sqlite3")
	hash, err := auth.HashPassword("a good password")
	if err != nil {
		t.Fatal(err)
	}
	open := func() *store.DB {
		t.Helper()
		db, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	world := func(db *store.DB) *world {
		t.Helper()
		// the accounts of the test console, and a password for the admin's
		if _, err := db.Exec(t.Context(), `DELETE FROM users`); err != nil {
			t.Fatal(err)
		}
		w := newWorldWith(t, db, nil, func(cfg *config.Config) {
			cfg.DBPath = path
			cfg.LangDir = filepath.Join("..", "..", "static", "files", "lang")
		})
		if _, err := db.Exec(t.Context(), `UPDATE users SET password_hash = ? WHERE id = 1`, hash); err != nil {
			t.Fatal(err)
		}
		return w
	}
	db := open()
	storetest.MigrateFrom(t, db, storetest.GoServerFirst)
	w := world(db)
	ctx := t.Context()
	for _, q := range []string{
		`INSERT INTO tickets (id, title, created_by) VALUES (5, 'lost', 'a')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	const repair, file = "/api/settings/database/repair", "/api/settings/database/repair/file"
	type view struct {
		Damaged, Index, Emptied []struct{ Name, Label, Loss string }
		Refused, Error          string
		Kept                    *struct{ Path string }   `json:"kept_file"`
		StepUp                  *struct{ Password bool } `json:"step_up"`
	}
	read := func(body string) (v view) {
		t.Helper()
		var answer struct{ Data *view }
		answer.Data = &v
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatal(err, body)
		}
		return v
	}
	admin := w.As("admin")
	if res := admin.Do("GET", repair, ""); res.Status != 200 || len(read(res.Body).Damaged) != 0 {
		t.Errorf("nothing damaged: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("POST", repair, `{"tables":[],"password":"a good password"}`); res.Status != 409 || !strings.Contains(res.Body, "nothing_damaged") {
		t.Errorf("repair of nothing: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("DELETE", file, ""); res.Status != 404 {
		t.Errorf("delete no file: %d %s", res.Status, res.Body)
	}
	archive := admin.Do("GET", "/api/settings/backup", "")
	if archive.Status != 200 {
		t.Fatalf("backup: %d", archive.Status)
	}

	damage(t, db, path, "tickets")
	res := admin.Do("GET", repair, "")
	v := read(res.Body)
	if len(v.Damaged) != 1 || v.Damaged[0].Name != "tickets" || v.Damaged[0].Label != "Tickets" || v.Refused != "" || v.StepUp == nil || !v.StepUp.Password {
		t.Fatalf("damaged: %s", res.Body)
	}
	for _, c := range []struct {
		body, code string
		status     int
	}{
		{`{"tables":["tickets"]}`, "password", 400},
		{`{"tables":["tickets"],"password":"wrong"}`, "wrong_password", 400},
		{`{"tables":["chat_messages"],"password":"a good password"}`, "tables_changed", 409},
	} {
		if res := admin.Do("POST", repair, c.body); res.Status != c.status || !strings.Contains(res.Body, c.code) {
			t.Errorf("%s: %d %s", c.body, res.Status, res.Body)
		}
	}
	if state, err := backup.RepairDatabase(ctx, path, time.Now(), nil); state != nil || err != nil {
		t.Fatalf("a refused request reached the start: %+v, %v", state, err)
	}
	if res := admin.Do("POST", repair, `{"tables":["tickets"],"password":"a good password"}`); res.Status != 202 {
		t.Fatalf("repair: %d %s", res.Status, res.Body)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.RepairDatabase(ctx, path, time.Now(), func(string) (int64, error) { return 1 << 50, nil }); err != nil {
		t.Fatal(err)
	}
	db = open()
	if _, err := db.Inspect(ctx); err != nil {
		t.Fatal(err)
	}
	w = world(db)
	rows := strings.Join(w.AuditRows(), "\n")
	if strings.Count(rows, "database_repaired|Emptied: tickets | ") != 1 {
		t.Errorf("the audit log: %s", rows)
	}
	admin = w.As("admin")
	v = read(admin.Do("GET", repair, "").Body)
	if len(v.Damaged) != 0 || len(v.Emptied) != 1 || v.Emptied[0].Name != "tickets" || v.Kept == nil || v.Error != "" {
		t.Fatalf("after the repair: %+v", v)
	}
	if _, err := db.Exec(ctx, `INSERT INTO folders (name) VALUES ('newer')`); err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{"restore_emptied": "true", "restore_database": "true", "restore_go_db": "true"}
	body, ct := multipartBody(t, "backup", "b.tar.gz", []byte(archive.Body), fields)
	res = admin.Do("POST", "/api/settings/restore", body, "Content-Type", ct)
	if res.Status != 200 || !strings.Contains(res.Body, `"filled":[{"table":"tickets","added_count":1,"kept_count":0,"label":"Tickets"}]`) || !strings.Contains(res.Body, `"signed_out":false`) {
		t.Errorf("fill: %d %s", res.Status, res.Body)
	}
	var folders, tickets int
	if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM folders WHERE name = 'newer'), (SELECT COUNT(*) FROM tickets WHERE title = 'lost')`).Scan(&folders, &tickets); err != nil || folders != 1 || tickets != 1 {
		t.Errorf("%d new folders, %d old tickets, %v", folders, tickets, err)
	}
	body, ct = multipartBody(t, "backup", "b.tar.gz", []byte(archive.Body), fields)
	if res := admin.Do("POST", "/api/settings/restore", body, "Content-Type", ct); res.Status != 409 || !strings.Contains(res.Body, "nothing_emptied") {
		t.Errorf("a second fill: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("DELETE", file, ""); res.Status != 200 || read(res.Body).Kept != nil {
		t.Errorf("delete the damaged file: %d %s", res.Status, res.Body)
	}
	if left, _ := filepath.Glob(path + ".*"); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}

	damage(t, db, path, "peers")
	if v := read(admin.Do("GET", repair, "").Body); !strings.Contains(v.Refused, "Devices") {
		t.Errorf("a table the server needs: %+v", v)
	}
	if res := admin.Do("POST", repair, `{"tables":["peers"],"password":"a good password"}`); res.Status != 409 || !strings.Contains(res.Body, "repair_refused") {
		t.Errorf("repair of a table the server needs: %d %s", res.Status, res.Body)
	}
}
