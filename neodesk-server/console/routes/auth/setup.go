package auth

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	serverauth "github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

var reSetupUsername = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,128}$`)

type setupStatusAnswer struct {
	Success           bool `json:"success"`
	SetupNeeded       bool `json:"setup_needed"`
	SetupCodeRequired bool `json:"setup_code_required"`
}

type setupCreateAnswer struct {
	Success bool `json:"success"`
	User    struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Role     string `json:"role"`
	} `json:"user"`
}

// setupStatus answers GET /api/setup/status: public status indicating whether
// first-run browser setup is active on this appliance.
func (h *handlers) setupStatus(w http.ResponseWriter, r *http.Request) {
	needed, err := h.authn.SetupNeeded(r.Context())
	if err != nil {
		kit.ServerError(w, r, h.log, "Setup status error:", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	kit.JSON(w, r, http.StatusOK, setupStatusAnswer{
		Success:           true,
		SetupNeeded:       needed,
		SetupCodeRequired: needed,
	})
}

// completeSetup answers POST /api/setup: validates the one-time setup code
// from the VM console screen and atomically creates the first admin account.
// Once any account exists (or when NEODESK_SETUP_CODE_FILE is unset), it
// refuses with 409 Conflict.
func (h *handlers) completeSetup(w http.ResponseWriter, r *http.Request) {
	if h.authn.SetupCodeFile() == "" {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "setup.already_done", nil), "setup_not_available")
		return
	}
	exist, err := h.authn.HasUsers(r.Context())
	if err != nil {
		kit.ServerError(w, r, h.log, "Setup user check error:", err)
		return
	}
	if exist {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "setup.already_done", nil), "setup_already_done")
		return
	}

	var in struct {
		Username  string `json:"username"`
		Password  string `json:"password"`
		SetupCode string `json:"setup_code"`
	}
	if err := kit.Bind(r, &in); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_body", nil), "invalid_request")
		return
	}

	username := strings.TrimSpace(in.Username)
	if !reSetupUsername.MatchString(username) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "setup.invalid_username", nil), "invalid_username")
		return
	}
	if err := serverauth.CheckNewPassword(in.Password); err != nil {
		// The sign-in service's refusals have the same English texts
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, refusalKeys[authn.Refusal(err.Error())], nil), "weak_password")
		return
	}

	acct, err := h.authn.CreateFirstAdmin(r.Context(), username, in.Password, in.SetupCode)
	if err != nil {
		switch {
		case errors.Is(err, authn.ErrSetupNotEnabled), errors.Is(err, authn.ErrAlreadySetup):
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "setup.already_done", nil), "setup_already_done")
		case errors.Is(err, authn.ErrInvalidSetupCode):
			kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "setup.invalid_code", nil), "invalid_setup_code")
		default:
			kit.ServerError(w, r, h.log, "Create first admin error:", err)
		}
		return
	}

	_ = h.audit(r, acct.ID.V, "setup_completed", "Created initial admin account "+acct.Username)

	var out setupCreateAnswer
	out.Success = true
	out.User.ID = acct.ID.V
	out.User.Username = acct.Username
	out.User.Role = acct.Role.String
	w.Header().Set("Cache-Control", "no-store")
	kit.JSON(w, r, http.StatusCreated, out)
}
