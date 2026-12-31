package api

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// configPasskeySignIn is the server_config key of the switch that lets a
// passkey sign in without a password (console/authn PasskeySignInKey).
const configPasskeySignIn = "passkey_signin"

// configValues are the values PUT /api/config/{key} takes for a key.
type configValues struct {
	// takes says them in words, for the refusal.
	takes string
	ok    func(value string) bool
}

// configWritten are the keys PUT /api/config/{key} writes: the settings the
// web console saves over it, each with a check. Any other key is refused:
// it has a route of its own that checks it, or only the server writes it.
//
// Where an empty text means that the default applies, it is taken where the
// console puts it back when a save of several settings fails half way. It is
// not taken where nothing means off: require_two_factor,
// passkey_required_roles and inactive_disable_days.
var configWritten = map[string]configValues{
	configRequireTwoFactor:                    {"true or false", oneOf("true", "false")},
	configPasskeySignIn:                       {"true or false", oneOf("true", "false", "")},
	configPasskeyRoles:                        {"a JSON list of roles", passkeyRoleList},
	configClientSessionExpiryDays:             {"a whole number from 1 to 365", orUnset(wholeNumber(1, 365))},
	configClientSessionSliding:                {"true or false", oneOf("true", "false", "")},
	configClientSessionMaxDays:                {"a whole number from 1 to 365", orUnset(wholeNumber(1, 365))},
	lifecycle.InactiveDaysKey:                 {"0 or a whole number from 14 to 3650", inactiveDays},
	db.ConfigAvailabilityHistoryEnabled:       {"true or false", oneOf("true", "false", "")},
	db.ConfigAvailabilityHistoryRetentionDays: {"a whole number from 1 to 3650", wholeNumber(1, 3650)},
	"cdap_enabled":                            {"Y or N", oneOf("Y", "N", "true", "false", "")},
}

// configValuesOf returns the values the route takes for a key; ok is false
// for a key it does not write.
func configValuesOf(key string) (values configValues, ok bool) {
	if strings.HasPrefix(key, "security_notice_") {
		// A missing one is on
		return configValues{"true or false", oneOf("true", "false", "")}, true
	}
	values, ok = configWritten[key]
	return values, ok
}

func oneOf(values ...string) func(string) bool {
	return func(value string) bool {
		for _, v := range values {
			if value == v {
				return true
			}
		}
		return false
	}
}

func orUnset(ok func(string) bool) func(string) bool {
	return func(value string) bool { return value == "" || ok(value) }
}

func wholeNumber(low, high int) func(string) bool {
	return func(value string) bool {
		n, err := strconv.Atoi(value)
		return err == nil && n >= low && n <= high
	}
}

func inactiveDays(value string) bool {
	return value == "0" || lifecycle.ParseInactiveDays(value) != 0
}

// passkeyRoleList reports whether value is a JSON list of roles that can be
// required to sign in with a passkey. An empty list requires none.
func passkeyRoleList(value string) bool {
	var roles []string
	if !strings.HasPrefix(value, "[") || json.Unmarshal([]byte(value), &roles) != nil {
		return false
	}
	for _, role := range roles {
		if !auth.PasskeyRoleChoice(role) {
			return false
		}
	}
	return true
}
