package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/tenant"
)

type ownershipBackfillPlan struct {
	Report         ownershipReport
	DefaultOrgID   string
	Organizations  map[string]bool
	Mappings       map[string]tenantMapping
	Principals     map[string]string
	Sources        []principalSource
	Members        []stagedMembership
	Roles          map[string][]string
	Devices        []stagedDevice
	PlatformGrants []stagedPlatformGrant
	HistoryRules   []stagedHistoryRule
}

type principalSource struct {
	Table, LegacyID, PrincipalID string
}

// stagedMembership is one role a principal holds in an organization and the
// legacy record it comes from.
type stagedMembership struct {
	OrgID, PrincipalID, RoleID, Source, SourceID string
}

type stagedDevice struct {
	ID, OrgID, Source string
}

type stagedPlatformGrant struct {
	PrincipalID, Operation, EvidenceID string
}

// stagedHistoryRule says who owns the records of a history table that carry
// no organization: the default organization, or nobody until reviewed.
type stagedHistoryRule struct {
	Source, OwnerOrgID, Disposition, Reason string
}

type backfillAccount struct {
	role     string
	disabled bool
}

// Tenant roles are named after the legacy role they were made from.
const (
	installationRolePrefix = "legacy-installation:"
	organizationRolePrefix = "legacy-organization:"
)

func makeBackfillPlan(p *ownershipPreview, state tenantOwnershipState, review ownershipMappingFile) (ownershipBackfillPlan, error) {
	plan := ownershipBackfillPlan{
		Report: p.report, Organizations: p.orgs, Principals: make(map[string]string), Roles: make(map[string][]string),
	}
	namespace, err := uuid.Parse(state.InstallationID)
	if err != nil {
		return plan, errors.New("invalid installation identifier in the ownership checkpoint")
	}

	if plan.Report.DefaultOrganization {
		plan.DefaultOrgID = uuid.NewSHA1(namespace, []byte("default-organization")).String()
		if state.DefaultOrgID != "" && plan.DefaultOrgID != state.DefaultOrgID {
			return plan, errors.New("default organization identifier changed")
		}
		plan.Organizations[plan.DefaultOrgID] = true
	} else if state.DefaultOrgID != "" {
		// A default organization made by an earlier run stays the default
		// even though its own row is now an explicit organization.
		plan.DefaultOrgID = state.DefaultOrgID
	}

	accounts := make(map[string]backfillAccount)
	if err := p.scan("users", []string{"id", "role", "?disabled"}, func(row []string) error {
		accounts[row[0]] = backfillAccount{role: row[1], disabled: truthy(row[2])}
		return nil
	}); err != nil {
		return plan, err
	}
	overrides, err := readRoleOverrides(p)
	if err != nil {
		return plan, err
	}
	plan.Mappings, err = verifiedTenantMappings(p, accounts, review)
	if err != nil {
		return plan, err
	}

	orgLinks, orgRoles := make(map[string]string), make(map[string]string)
	if err := p.scan("org_users", []string{"id", "?server_user_id", "role"}, func(row []string) error {
		if row[1] != "" && row[1] != "0" {
			orgLinks[row[0]] = row[1]
		}
		orgRoles[row[0]] = row[2]
		return nil
	}); err != nil {
		return plan, err
	}
	serverDevices := make(map[string]bool)
	if err := p.scan("peers", []string{"id"}, func(row []string) error {
		serverDevices[row[0]] = true
		return nil
	}); err != nil {
		return plan, err
	}
	principalID := func(source, id string) string {
		return uuid.NewSHA1(namespace, []byte(source+":"+id)).String()
	}
	addPrincipal := func(table, legacyID, principal string, disabled bool) {
		status := "active"
		if disabled {
			status = "disabled"
		}
		plan.Principals[principal] = status
		plan.Sources = append(plan.Sources, principalSource{table, legacyID, principal})
	}
	// member gives a principal a role in an organization. Every membership
	// gets at least org.view, so a role without tenant permissions still
	// leaves a membership to review.
	member := func(f *ownershipFinding, orgID, principal, roleID string, permissions []string) {
		if _, known := plan.Roles[orgID+"\x00"+roleID]; !known {
			plan.Roles[orgID+"\x00"+roleID] = append([]string{tenant.PermOrgView}, permissions...)
		}
		plan.Members = append(plan.Members, stagedMembership{orgID, principal, roleID, f.Source, f.ID})
	}
	installationRole := func(f *ownershipFinding, orgID, principal, userID string) {
		role := accounts[userID].role
		member(f, orgID, principal, installationRolePrefix+role, installationPermissions(role, overrides))
	}

	plan.Report.Counts = ownershipCounts{}
	for i := range plan.Report.Findings {
		f := &plan.Report.Findings[i]
		switch f.Source {
		case "users":
			principal := principalID("users", f.ID)
			addPrincipal(f.Source, f.ID, principal, accounts[f.ID].disabled)
			if plan.DefaultOrgID != "" && plan.Report.DefaultOrganization {
				installationRole(f, plan.DefaultOrgID, principal, f.ID)
			}
		case "org_users":
			linked := orgLinks[f.ID]
			principal := principalID("org_users", f.ID)
			if linked == "" {
				addPrincipal(f.Source, f.ID, principal, false)
			} else if account, ok := accounts[linked]; ok {
				principal = principalID("users", linked)
				addPrincipal(f.Source, f.ID, principal, account.disabled)
			}
			if f.Disposition == ownershipDirect {
				role := orgRoles[f.ID]
				member(f, f.OrganizationID, principal, organizationRolePrefix+role, nil)
				if linked != "" {
					installationRole(f, f.OrganizationID, principal, linked)
				}
			}
		case "tenants":
			if mapped, ok := plan.Mappings[f.ID]; ok {
				f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "verified_legacy_tenant_mapping", mapped.OrganizationID
			}
		case "tenant_users":
			if f.Disposition == ownershipDecision {
				org := plan.mappedTenant(referencedID(f, "tenants"))
				user := referencedID(f, "users")
				if org != "" {
					f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "verified_legacy_membership", org
					installationRole(f, org, principalID("users", user), user)
				}
			}
		case "device":
			plan.resolveDevice(f, serverDevices[f.ID])
		}
		switch f.Disposition {
		case ownershipDirect:
			plan.Report.Counts.Direct++
		case ownershipDecision:
			plan.Report.Counts.OperatorDecisions++
		case ownershipHold:
			plan.Report.Counts.Hold++
		}
	}
	for _, g := range plan.Report.History {
		switch g.Disposition {
		case ownershipDirect:
			plan.Report.Counts.Direct += int(g.Records)
		case ownershipDecision:
			plan.Report.Counts.OperatorDecisions += int(g.Records)
		case ownershipHold:
			plan.Report.Counts.Hold += int(g.Records)
		}
	}

	for _, grant := range review.PlatformGrants {
		account, ok := accounts[grant.UserID]
		if !ok || account.disabled {
			return plan, fmt.Errorf("platform grant for user %q: no enabled account has that ID", grant.UserID)
		}
		if !tenant.IsPlatformOperation(grant.Operation) {
			return plan, fmt.Errorf("platform grant for user %q: %q is not a platform operation", grant.UserID, grant.Operation)
		}
		if strings.TrimSpace(grant.EvidenceID) == "" {
			return plan, fmt.Errorf("platform grant for user %q needs an evidence ID", grant.UserID)
		}
		if err := checkReviewer(accounts, grant.ReviewedBy); err != nil {
			return plan, fmt.Errorf("platform grant for user %q: %w", grant.UserID, err)
		}
		plan.PlatformGrants = append(plan.PlatformGrants, stagedPlatformGrant{principalID("users", grant.UserID), grant.Operation, grant.EvidenceID})
	}

	for _, source := range append(slices.Clone(historySources), "billing_session_ledger", "billing_work_reports", "recording_recordings") {
		rule := stagedHistoryRule{Source: source, Disposition: string(ownershipHold), Reason: "historical_ownership_unproven"}
		if plan.Report.DefaultOrganization {
			rule = stagedHistoryRule{source, plan.DefaultOrgID, string(ownershipDirect), "default_organization_history"}
		}
		plan.HistoryRules = append(plan.HistoryRules, rule)
	}
	return plan, nil
}

// readRoleOverrides reads the stored permission overrides of every role:
// role, then permission, then whether it is granted.
func readRoleOverrides(p *ownershipPreview) (map[string]map[string]bool, error) {
	overrides := make(map[string]map[string]bool)
	err := p.scan("role_permissions", []string{"role", "permission", "granted"}, func(row []string) error {
		if overrides[row[0]] == nil {
			overrides[row[0]] = make(map[string]bool)
		}
		granted := truthy(row[2])
		for _, permission := range auth.ExpandLegacy(row[1]) {
			overrides[row[0]][permission] = granted
		}
		return nil
	})
	return overrides, err
}

// installationPermissions are the tenant permissions a legacy installation
// role holds today, decided the way the API's permission check decides
// them, without the platform operations.
func installationPermissions(role string, overrides map[string]map[string]bool) []string {
	var out []string
	for _, permission := range auth.AllPermissions {
		if tenant.IsPlatformOperation(permission) || !legacyRoleHolds(role, permission, overrides) {
			continue
		}
		out = append(out, permission)
	}
	return out
}

func legacyRoleHolds(role, permission string, overrides map[string]map[string]bool) bool {
	if auth.IsDeviceRole(role) || auth.IsProRole(role) && auth.ProRoleBlocksPermission(permission) {
		return false
	}
	if auth.IsSuperAdminRole(role) {
		return true
	}
	if granted, ok := overrides[role][permission]; ok {
		return granted
	}
	return auth.RoleHasPermission(role, permission)
}

func checkReviewer(accounts map[string]backfillAccount, id string) error {
	reviewer, ok := accounts[id]
	if !ok || reviewer.disabled || !auth.IsSuperAdminRole(reviewer.role) {
		return fmt.Errorf("reviewer %q must be an enabled legacy platform administrator", id)
	}
	return nil
}

func verifiedTenantMappings(p *ownershipPreview, accounts map[string]backfillAccount, review ownershipMappingFile) (map[string]tenantMapping, error) {
	out := make(map[string]tenantMapping)
	if err := p.scan("tenant_legacy_tenants", []string{"legacy_tenant_id", "org_id", "evidence_id", "reviewed_by"}, func(row []string) error {
		if p.tenants[row[0]] && p.orgs[row[1]] {
			out[row[0]] = tenantMapping{row[0], row[1], row[2], row[3]}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	for _, checked := range review.Tenants {
		id := checked.LegacyTenantID
		if seen[id] || !p.tenants[id] || !p.orgs[checked.OrganizationID] || strings.TrimSpace(checked.EvidenceID) == "" {
			return nil, fmt.Errorf("invalid or duplicate reviewed mapping for legacy tenant %q", id)
		}
		if err := checkReviewer(accounts, checked.ReviewedBy); err != nil {
			return nil, fmt.Errorf("legacy tenant %q: %w", id, err)
		}
		seen[id] = true
		out[id] = checked
	}
	return out, nil
}

func (p ownershipBackfillPlan) mappedTenant(legacyID string) string {
	return p.Mappings[legacyID].OrganizationID
}

func referencedID(f *ownershipFinding, source string) string {
	for _, ref := range f.Related {
		if ref.Source == source {
			return ref.ID
		}
	}
	return ""
}

func (p *ownershipBackfillPlan) resolveDevice(f *ownershipFinding, existsOnServer bool) {
	switch f.Reason {
	case "default_organization_device":
		f.OrganizationID = p.DefaultOrgID
	case "legacy_tenant_mapping_required":
		if org := p.mappedTenant(referencedID(f, "tenants")); org != "" {
			f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "verified_legacy_device_owner", org
		}
	case "cross_model_device_assignment_unverified":
		if org := p.mappedTenant(referencedID(f, "tenants")); org != "" {
			if org == referencedID(f, "organizations") {
				f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "verified_legacy_device_owner", org
			} else {
				f.Reason = "cross_model_device_assignment_conflict"
			}
		}
	}
	if f.Disposition != ownershipDirect {
		return
	}
	if !existsOnServer {
		f.Disposition, f.Reason, f.OrganizationID = ownershipHold, "missing_server_device_registry", ""
		return
	}
	p.Devices = append(p.Devices, stagedDevice{f.ID, f.OrganizationID, f.Reason})
}

func (p ownershipBackfillPlan) digest() (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}
