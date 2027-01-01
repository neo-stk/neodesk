package console

import (
	"path/filepath"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

// RecordingsDir is the folder the recordings key and the default
// recordings folder go in: beside the server's SQLite database (the -db
// flag or DB_URL, else DB_PATH), or DATA_DIR when the database is
// PostgreSQL.
func RecordingsDir(dataDir, dbPath, serverDB string, postgres bool) string {
	file := serverDB
	if file == "" {
		file = dbPath
	}
	if postgres || file == "" || envvar.IsPostgresURL(file) {
		if dataDir == "" {
			return "."
		}
		return dataDir
	}
	file = strings.TrimPrefix(file, "file:")
	if i := strings.IndexByte(file, '?'); i >= 0 {
		file = file[:i]
	}
	return filepath.Dir(file)
}
