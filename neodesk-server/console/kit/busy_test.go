package kit

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
	_ "modernc.org/sqlite"
)

func realBusyError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.sqlite3")
	db1, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	if _, err := db1.Exec(`CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db1.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO t (x) VALUES (1)`); err != nil {
		t.Fatal(err)
	}

	db2, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	_, busyErr := db2.Exec(`INSERT INTO t (x) VALUES (2)`)
	if busyErr == nil {
		t.Fatal("expected SQLite busy error from concurrent write")
	}
	return busyErr
}

func TestBusyOrServerError(t *testing.T) {
	busyErr := realBusyError(t)
	if !IsDBBusy(busyErr) {
		t.Fatalf("IsDBBusy did not recognize SQLITE_BUSY: %v", busyErr)
	}
	if IsDBBusy(errors.New("disk full")) {
		t.Fatal("IsDBBusy matched unrelated error")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	rec := httptest.NewRecorder()
	BusyOrServerError(rec, req, nil, "save:", busyErr)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"code":"database_busy"`) {
		t.Fatalf("busy body = %s, want code database_busy", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	BusyOrServerError(rec, req, nil, "save:", errors.New("boom"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("other error status = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"code":"server_error"`) {
		t.Fatalf("other error body = %s, want code server_error", rec.Body.String())
	}
}
