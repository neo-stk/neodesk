//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// SCIM 2.0 provisioning (console/routes/scim, console/scim). These routes
// came with the Go console; their goldens were recorded from Go
// (CONTRACT_RECORD_NEW).
//
// A super admin makes a SCIM token, and the cases use it as Entra ID and
// Okta do (the Bearer header, no cookie): discovery, a user made, found by
// its name, changed, deactivated, reactivated and deleted; a group made,
// a member added and removed, renamed and deleted. Refused: no token, a
// browser session, a user name a password account has, a filter SCIM
// doesn't take, a password account by id. The turn revokes its token.
func init() {
	admin := contract.Roles("super_admin")
	scim := func(c contract.Case) contract.Case {
		c.NoCookies, c.NoCSRF, c.Roles = true, true, admin
		c.Headers = map[string]string{"Authorization": "Bearer {secret:scim_token}", "Content-Type": "application/scim+json"}
		return c
	}
	// The ids of the user and the group come from the instance's tables,
	// which the groups before this one fill: they and the links with them
	// are volatile
	ids := func(c contract.Case, paths ...string) contract.Case {
		c.Volatile = append(c.Volatile, paths...)
		c.VolatileHeaders = append(c.VolatileHeaders, "Location")
		return c
	}
	user1 := []string{"~id", "~meta.location", "groups"}
	group1 := []string{"~id", "~meta.location", "members"}
	listed := []string{"Resources"}
	user := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:User"}, "userName": "Grace.Hopper@example.com",
		"externalId": "e-1", "active": true, "name": map[string]any{"formatted": "Grace Hopper"},
		"emails": []any{map[string]any{"value": "grace@example.com", "type": "work", "primary": true}},
	}
	op := func(ops ...map[string]any) map[string]any {
		list := make([]any, len(ops))
		for i, o := range ops {
			list[i] = o
		}
		return map[string]any{"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": list}
	}
	contract.Group("scim",
		contract.Case{Name: "no-token", Path: "/scim/v2/Users", NoCookies: true},
		contract.Case{Name: "browser-session", Path: "/scim/v2/Users", Roles: admin},
		contract.Case{Name: "make-token", Method: "POST", Path: "/api/panel/api-tokens", Roles: admin,
			Body:          map[string]any{"name": "Entra ID", "scope": "scim", "expires_in_days": 30},
			Capture:       map[string]string{"scim_token_id": "data.api_token.id"},
			CaptureSecret: map[string]string{"scim_token": "data.token"}},
		scim(contract.Case{Name: "service-provider-config", Path: "/scim/v2/ServiceProviderConfig"}),
		scim(contract.Case{Name: "resource-types", Path: "/scim/v2/ResourceTypes"}),
		scim(contract.Case{Name: "schemas", Path: "/scim/v2/Schemas"}),
		scim(contract.Case{Name: "token-elsewhere", Path: "/api/users"}),
		scim(contract.Case{Name: "users-empty", Path: "/scim/v2/Users"}),
		ids(scim(contract.Case{Name: "user-create", Method: "POST", Path: "/scim/v2/Users", Body: user,
			Capture: map[string]string{"scim_user": "id"}}), user1...),
		scim(contract.Case{Name: "user-create-again", Method: "POST", Path: "/scim/v2/Users", Body: user}),
		scim(contract.Case{Name: "user-name-of-a-password-account", Method: "POST", Path: "/scim/v2/Users",
			Body: map[string]any{"userName": "e2e_operator"}}),
		ids(scim(contract.Case{Name: "user-by-name", Path: "/scim/v2/Users",
			Query: map[string][]string{"filter": {`userName eq "grace.hopper@EXAMPLE.com"`}}}), listed...),
		scim(contract.Case{Name: "user-filter-refused", Path: "/scim/v2/Users",
			Query: map[string][]string{"filter": {`userName sw "g"`}}}),
		ids(scim(contract.Case{Name: "user", Path: "/scim/v2/Users/{scim_user}"}), user1...),
		ids(scim(contract.Case{Name: "user-patch", Method: "PATCH", Path: "/scim/v2/Users/{scim_user}",
			Body: op(map[string]any{"op": "Replace", "path": "emails[type eq \"work\"].value", "value": "g.hopper@example.com"})}), user1...),
		scim(contract.Case{Name: "user-rename-refused", Method: "PATCH", Path: "/scim/v2/Users/{scim_user}",
			Body: op(map[string]any{"op": "Replace", "path": "userName", "value": "other"})}),
		ids(scim(contract.Case{Name: "user-deactivate", Method: "PATCH", Path: "/scim/v2/Users/{scim_user}",
			Body: op(map[string]any{"op": "Replace", "path": "active", "value": "False"})}), user1...),
		ids(scim(contract.Case{Name: "user-reactivate", Method: "PATCH", Path: "/scim/v2/Users/{scim_user}",
			Body: op(map[string]any{"op": "replace", "value": map[string]any{"active": true}})}), user1...),
		scim(contract.Case{Name: "password-account", Path: "/scim/v2/Users/5"}),
		ids(scim(contract.Case{Name: "group-create", Method: "POST", Path: "/scim/v2/Groups",
			Body:    map[string]any{"displayName": "Helpdesk EU", "externalId": "g-1"},
			Capture: map[string]string{"scim_group": "id"}}), group1...),
		ids(scim(contract.Case{Name: "group-add-member", Method: "PATCH", Path: "/scim/v2/Groups/{scim_group}",
			Body: op(map[string]any{"op": "Add", "path": "members", "value": []any{map[string]any{"value": "{scim_user}"}}})}), group1...),
		ids(scim(contract.Case{Name: "groups-by-name", Path: "/scim/v2/Groups",
			Query: map[string][]string{"filter": {`displayName eq "helpdesk eu"`}, "excludedAttributes": {"members"}}}), listed...),
		ids(scim(contract.Case{Name: "group-remove-member", Method: "PATCH", Path: "/scim/v2/Groups/{scim_group}",
			Body: op(map[string]any{"op": "remove", "path": "members[value eq \"{scim_user}\"]"})}), group1...),
		ids(scim(contract.Case{Name: "group-rename", Method: "PUT", Path: "/scim/v2/Groups/{scim_group}",
			Body: map[string]any{"displayName": "Helpdesk", "members": []any{}}}), group1...),
		scim(contract.Case{Name: "group-delete", Method: "DELETE", Path: "/scim/v2/Groups/{scim_group}"}),
		scim(contract.Case{Name: "group-gone", Path: "/scim/v2/Groups/{scim_group}"}),
		scim(contract.Case{Name: "user-delete", Method: "DELETE", Path: "/scim/v2/Users/{scim_user}"}),
		scim(contract.Case{Name: "user-gone", Path: "/scim/v2/Users/{scim_user}"}),
		contract.Case{Name: "revoke-token", Method: "DELETE", Path: "/api/panel/api-tokens/{scim_token_id}", Roles: admin},
	)
}
