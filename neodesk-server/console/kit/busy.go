package kit

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// IsDBBusy reports whether err indicates the database stayed locked.
func IsDBBusy(err error) bool { return sqliteuri.IsBusy(err) }

// BusyOrServerError answers 503 database_busy when err reports a locked
// database, and 500 server_error otherwise. Only use it for a failed write
// that left nothing behind (one statement or one transaction), so that
// "try again" is true.
func BusyOrServerError(w http.ResponseWriter, r *http.Request, log *Logger, what string, err error) {
	if sqliteuri.IsBusy(err) {
		if log != nil {
			log.Warn(what, err)
		}
		text := T(r, "onboard.errors.database_busy", nil)
		if text == "" || text == "onboard.errors.database_busy" {
			text = "The server is busy saving other changes. Try again in a moment."
		}
		FailCode(w, r, http.StatusServiceUnavailable, text, "database_busy")
		return
	}
	if log != nil {
		log.Error(what, err)
	}
	text := T(r, "errors.server_error", nil)
	if text == "" || text == "errors.server_error" {
		text = "server_error"
	}
	FailCode(w, r, http.StatusInternalServerError, text, "server_error")
}
