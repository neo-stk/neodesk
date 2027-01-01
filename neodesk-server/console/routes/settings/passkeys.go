package settings

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// passkeyData is the answer of GET /api/settings/passkeys.
type passkeyData struct {
	// SignIn: a passkey may sign in without a user name or password.
	SignIn bool `json:"signin"`
	// RequiredRoles are the roles whose accounts must sign in with a
	// passkey or security key.
	RequiredRoles []string `json:"required_roles"`
}

// getPasskeys answers GET /api/settings/passkeys: whether passkeys sign
// in without a password, and which roles must use one (the server keeps
// both).
func (g *general) getPasskeys(w http.ResponseWriter, r *http.Request) {
	saved, ok := g.savedConfig(w, r, authn.PasskeySignInKey, authn.PasskeyRequiredRolesKey)
	if !ok {
		return
	}
	text, _ := saved[1].(string)
	kit.OK(w, r, passkeyData{SignIn: saved[0] != "false", RequiredRoles: authn.ParsePasskeyRoles(text)})
}

// setPasskeys answers PUT /api/settings/passkeys with {signin?,
// required_roles?}: signin false turns the sign-in with a passkey and no
// password off (passkeys stay a second factor); required_roles lists the
// roles that must sign in with a passkey. A body with neither, a role
// that does not exist or a value of the wrong type is refused.
func (g *general) setPasskeys(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if kit.RefuseNothingToSave(w, r, body, "signin", "required_roles") {
		return
	}
	var pairs []configPair
	var changes []string
	if v := jsreq.Prop(body, "signin"); v != nil {
		on, ok := v.(bool)
		if !ok {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.passkey_signin_invalid", nil), "invalid_value")
			return
		}
		pairs = append(pairs, configPair{authn.PasskeySignInKey, strconv.FormatBool(on)})
		changes = append(changes, "sign-in with a passkey: "+strconv.FormatBool(on))
	}
	if v := jsreq.Prop(body, "required_roles"); v != nil {
		raw, err := json.Marshal(v)
		var given []string
		if err != nil || json.Unmarshal(raw, &given) != nil {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.passkey_roles_invalid", nil), "invalid_value")
			return
		}
		for _, role := range given {
			if !authn.PasskeyRoleChoice(role) {
				kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.passkey_roles_invalid", nil), "invalid_value")
				return
			}
		}
		roles := authn.ParsePasskeyRoles(string(raw))
		stored, _ := json.Marshal(roles)
		pairs = append(pairs, configPair{authn.PasskeyRequiredRolesKey, string(stored)})
		list := strings.Join(roles, ", ")
		if list == "" {
			list = "none"
		}
		changes = append(changes, "roles that must use a passkey: "+list)
	}
	if result, ok := g.setConfigs(r, pairs); !ok {
		kit.JSON(w, r, http.StatusInternalServerError, failure{Error: goapi.Or(result.Get("error"), "Failed to save passkey settings")})
		return
	}
	if err := g.d.LogAction(r, "passkey_policy_changed", "Passkeys: "+strings.Join(changes, "; ")); err != nil {
		g.serverError(w, r, "Save passkey settings error", err)
		return
	}
	kit.OK(w, r, nil)
}
