package migrate

import (
	"slices"
	"sort"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
)

type legacyAccount struct {
	id, org, userID, role, provider, name string
	serverAdmin, disabled                 bool
}

// sharedAdminNames are account names that usually stand for a login several
// people use rather than one person's account.
var sharedAdminNames = []string{
	"admin", "administrator", "root", "superadmin", "sysadmin", "support", "helpdesk", "it", "service", "neodesk",
}

// truthy reads a boolean column the way both engines return it as text.
func truthy(value string) bool {
	return value == "1" || value == "true" || value == "t"
}

type membershipKey struct{ org, user string }

func (p *ownershipPreview) accounts(tenants map[string]bool) error {
	users := make(map[string]legacyAccount)
	accounts := make([]legacyAccount, 0)
	names, emails := make(map[string]int), make(map[string]int)
	nameByAccount, emailByAccount := make(map[ownershipRef]string), make(map[ownershipRef]string)
	links := make(map[membershipKey]int)
	scopes := make(map[string]map[ownershipRef]bool)
	recordScope := func(userID string, scope ownershipRef) {
		if scopes[userID] == nil {
			scopes[userID] = make(map[ownershipRef]bool)
		}
		scopes[userID][scope] = true
	}
	recordCollision := func(source, id, name, email string) {
		ref := ownershipRef{Source: source, ID: id}
		name = strings.ToLower(strings.TrimSpace(name))
		email = strings.ToLower(strings.TrimSpace(email))
		if name != "" {
			names[name]++
			nameByAccount[ref] = name
		}
		if email != "" {
			emails[email]++
			emailByAccount[ref] = email
		}
	}
	if err := p.scan("users", []string{"id", "username", "role", "?auth_provider", "?email", "?is_server_admin", "?disabled"}, func(row []string) error {
		users[row[0]] = legacyAccount{
			id: row[0], role: row[2], provider: row[3], name: strings.ToLower(strings.TrimSpace(row[1])),
			serverAdmin: truthy(row[5]), disabled: truthy(row[6]),
		}
		recordCollision("users", row[0], row[1], row[4])
		return nil
	}); err != nil {
		return err
	}
	if err := p.scan("org_users", []string{"id", "org_id", "?server_user_id", "username", "?email", "role"}, func(row []string) error {
		a := legacyAccount{id: row[0], org: row[1], userID: row[2], role: row[5]}
		accounts = append(accounts, a)
		if a.userID == "" || a.userID == "0" {
			recordCollision("org_users", a.id, row[3], row[4])
		} else {
			links[membershipKey{a.org, a.userID}]++
			recordScope(a.userID, ownershipRef{Source: "organizations", ID: a.org})
		}
		return nil
	}); err != nil {
		return err
	}
	if err := p.scan("tenant_users", []string{"id", "tenant_id", "user_id"}, func(row []string) error {
		tenant := ownershipRef{Source: "tenants", ID: row[1]}
		user := ownershipRef{Source: "users", ID: row[2]}
		f := finding("tenant_users", row[0], ownershipDecision, "legacy_membership_mapping_required")
		if _, exists := users[user.ID]; !exists || !tenants[tenant.ID] {
			f.Disposition, f.Reason = ownershipHold, "missing_legacy_membership_reference"
		} else {
			recordScope(user.ID, tenant)
		}
		f.Related = []ownershipRef{tenant, user}
		p.add(f)
		return nil
	}); err != nil {
		return err
	}
	addCollisions := func(f *ownershipFinding) {
		if names[nameByAccount[f.ownershipRef]] > 1 {
			f.Additional = append(f.Additional, "duplicate_username_unverified")
		}
		if emails[emailByAccount[f.ownershipRef]] > 1 {
			f.Additional = append(f.Additional, "duplicate_email_unverified")
		}
	}
	for id, user := range users {
		f := finding("users", id, ownershipDirect, "preserve_installation_principal")
		switch {
		case auth.IsServerLevel(user.role) || user.serverAdmin:
			f.Disposition, f.Reason = ownershipDecision, "review_platform_authority"
			if slices.Contains(sharedAdminNames, user.name) {
				f.Additional = append(f.Additional, "shared_admin_account_suspected")
			}
			if len(scopes[id]) > 1 {
				f.Additional = append(f.Additional, "administrator_spans_multiple_scopes")
			}
			for scope := range scopes[id] {
				f.Related = append(f.Related, scope)
			}
			sort.Slice(f.Related, func(i, j int) bool {
				a, b := f.Related[i], f.Related[j]
				return a.Source < b.Source || a.Source == b.Source && a.ID < b.ID
			})
		case !auth.IsBuiltInRole(user.role):
			f.Disposition, f.Reason = ownershipDecision, "review_legacy_role"
		}
		if user.provider != "" && user.provider != "local" {
			if f.Disposition == ownershipDirect {
				f.Disposition, f.Reason = ownershipDecision, "verify_external_identity"
			} else {
				f.Additional = append(f.Additional, "verify_external_identity")
			}
		}
		if user.disabled {
			f.Additional = append(f.Additional, "account_disabled")
		}
		addCollisions(&f)
		p.add(f)
	}

	for _, account := range accounts {
		f := finding("org_users", account.id, ownershipDirect, "standalone_principal")
		f.OrganizationID = account.org
		if account.userID != "" && account.userID != "0" {
			f.Reason = "preserve_explicit_account_link"
			f.Related = []ownershipRef{{Source: "users", ID: account.userID}}
			if _, exists := users[account.userID]; !exists {
				f.Disposition, f.Reason = ownershipHold, "missing_linked_account"
			} else if links[membershipKey{account.org, account.userID}] > 1 {
				f.Disposition, f.Reason = ownershipHold, "duplicate_linked_membership"
			}
		}
		if !p.orgs[account.org] {
			f.Disposition, f.Reason = ownershipHold, "missing_membership_organization"
		}
		if f.Disposition == ownershipDirect && !slices.Contains([]string{"owner", "admin", "operator", "user"}, account.role) {
			f.Disposition, f.Reason = ownershipDecision, "review_legacy_role"
		}
		addCollisions(&f)
		p.add(f)
	}
	for _, entry := range []struct {
		table, id, reason string
	}{
		{"custom_roles", "name", "review_custom_role_permissions"},
		{"role_permissions", "id", "review_legacy_permission_override"},
		{"api_keys", "id", "review_service_identity_scope"},
		{"admin_tokens", "id", "review_service_identity_scope"},
		{"scim_users", "user_id", "verify_external_identity"},
		{"scim_groups", "group_id", "review_directory_group_scope"},
	} {
		if err := p.scan(entry.table, []string{entry.id}, func(row []string) error {
			p.add(finding(entry.table, row[0], ownershipDecision, entry.reason))
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
