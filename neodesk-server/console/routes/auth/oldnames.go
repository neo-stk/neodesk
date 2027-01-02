package auth

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/middleware"
	"github.com/neo-stk/neodesk/neodesk-server/renamed"
)

// refuseOldNames answers 400 when a sign-in body sends a member under its
// name from before 4.0.0 (renamed.SignIn), and reports whether it did.
func refuseOldNames(w http.ResponseWriter, r *http.Request, body middleware.JSONObject) bool {
	refused := renamed.Refusal(renamed.SignIn, body.Has)
	if refused == "" {
		return false
	}
	kit.Fail(w, r, http.StatusBadRequest, refused)
	return true
}
