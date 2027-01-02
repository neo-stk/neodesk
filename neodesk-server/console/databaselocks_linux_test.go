package console

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// No page of the console opens the server's SQLite file beside SQLite itself:
// closing it would drop the server's locks on it (files.Readable). Every GET
// route without a parameter is asked, and the locks are looked at after each,
// so a new one that opens the file is named here.
func TestNoPageDropsTheDatabaseLocks(t *testing.T) {
	sdb := storetest.Migrated(t)
	path := storetest.DSN(t, sdb)
	w := newWorld(t, setup{db: sdb, configure: func(c *config.Config) { c.DBPath = path }, options: func(o *Options) { o.ServerDB = path },
		env: map[string]string{"NEODESK_FILE_ALLOWED_ROOTS": filepath.Dir(path)}})
	admin := w.agent().signIn("super_admin")
	if !storetest.FileLocked(t, path) {
		t.Fatal("the open database has no lock to lose")
	}
	asked := 0
	look := func(target string) answer {
		res := admin.get(target)
		asked++
		if !storetest.FileLocked(t, path) {
			t.Fatalf("GET %s dropped the server's locks on its database", target)
		}
		return res
	}
	for _, side := range []string{"", "-wal", "-shm"} {
		if res := look("/api/server-management/files/read?path=" + path + side); res.status != 200 || !strings.Contains(res.body, `"is_binary":true`) {
			t.Errorf("the file browser on %q: %d %.200s", side, res.status, res.body)
		}
	}
	for _, route := range liveRoutes(w) {
		if target, ok := strings.CutPrefix(route, "GET "); ok && !strings.ContainsAny(target, "{*") {
			look(target)
		}
	}
	t.Logf("%d pages asked", asked)
}
