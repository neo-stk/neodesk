package migrate

import (
	"fmt"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

func (p ownershipBackfillPlan) writeOrganizations(tx *ownershipTx) error {
	if p.DefaultOrgID != "" {
		if err := tx.exec(`INSERT INTO organizations (id, name, slug) VALUES (?, ?, ?)
			ON CONFLICT (id) DO NOTHING`, p.DefaultOrgID, "Default organization", "default-"+p.DefaultOrgID); err != nil {
			return err
		}
	}
	for org, valid := range p.Organizations {
		if valid {
			if err := tx.exec(`INSERT INTO tenant_organizations (org_id) VALUES (?) ON CONFLICT (org_id) DO NOTHING`, org); err != nil {
				return err
			}
		}
	}
	for _, m := range p.Mappings {
		if err := tx.exec(`INSERT INTO tenant_legacy_tenants (legacy_tenant_id, org_id, reviewed_by, evidence_id)
			VALUES (?, ?, ?, ?) ON CONFLICT (legacy_tenant_id) DO UPDATE SET org_id = excluded.org_id,
				reviewed_by = excluded.reviewed_by, evidence_id = excluded.evidence_id`,
			m.LegacyTenantID, m.OrganizationID, m.ReviewedBy, m.EvidenceID); err != nil {
			return err
		}
	}
	return nil
}

func (p ownershipBackfillPlan) writePrincipals(tx *ownershipTx) error {
	for id, status := range p.Principals {
		if err := tx.exec("INSERT INTO tenant_principals (id, status) VALUES (?, ?)", id, status); err != nil {
			return err
		}
	}
	for _, ref := range p.Sources {
		if err := tx.exec(`INSERT INTO tenant_principal_sources (source, legacy_id, principal_id) VALUES (?, ?, ?)`,
			ref.Table, ref.LegacyID, ref.PrincipalID); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(p.Roles))
	for key := range p.Roles {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		org, role, _ := strings.Cut(key, "\x00")
		if err := tx.exec("INSERT INTO tenant_roles (org_id, role_id) VALUES (?, ?)", org, role); err != nil {
			return err
		}
		for _, permission := range p.Roles[key] {
			if err := tx.exec(`INSERT INTO tenant_role_permissions (org_id, role_id, permission, effect) VALUES (?, ?, ?, 'allow')`,
				org, role, permission); err != nil {
				return err
			}
		}
	}
	for _, m := range p.Members {
		if err := tx.exec(`INSERT INTO tenant_memberships (org_id, principal_id) VALUES (?, ?)
			ON CONFLICT (org_id, principal_id) DO NOTHING`, m.OrgID, m.PrincipalID); err != nil {
			return err
		}
		if err := tx.exec(`INSERT INTO tenant_role_assignments (org_id, principal_id, role_id, grant_source, grant_id)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, m.OrgID, m.PrincipalID, m.RoleID, m.Source, m.SourceID); err != nil {
			return err
		}
	}
	for _, g := range p.PlatformGrants {
		if err := tx.exec(`INSERT INTO tenant_platform_grants (principal_id, operation, grant_source, grant_id)
			VALUES (?, ?, 'review', ?) ON CONFLICT DO NOTHING`, g.PrincipalID, g.Operation, g.EvidenceID); err != nil {
			return err
		}
	}
	return nil
}

func (p ownershipBackfillPlan) writeDeviceOwners(tx *ownershipTx) error {
	for _, d := range p.Devices {
		if err := tx.exec(`INSERT INTO tenant_device_owners (device_id, org_id, source) VALUES (?, ?, ?)`, d.ID, d.OrgID, d.Source); err != nil {
			return err
		}
	}
	return nil
}

func (p ownershipBackfillPlan) writeRecords(tx *ownershipTx) error {
	for _, f := range p.Report.Findings {
		org := ""
		if f.Disposition == ownershipDirect {
			org = f.OrganizationID
		}
		if err := tx.exec(`INSERT INTO tenant_migration_records (source, legacy_id, disposition, reason_code, org_id)
			VALUES (?, ?, ?, ?, ?)`, f.Source, f.ID, f.Disposition, f.Reason, store.NullIfEmpty(org)); err != nil {
			return err
		}
	}
	for _, rule := range p.HistoryRules {
		if err := tx.exec(`INSERT INTO tenant_history_owners (source, owner_org_id, disposition, reason_code) VALUES (?, ?, ?, ?)`,
			rule.Source, store.NullIfEmpty(rule.OwnerOrgID), rule.Disposition, rule.Reason); err != nil {
			return err
		}
	}
	return nil
}

// verify checks, in the transaction that writes the last stage, that what
// the tables hold matches the plan: one row per planned principal, device
// owner, record and history rule, every owned device in the server's
// registry, and every membership in an organization the plan knows.
func (p ownershipBackfillPlan) verify(tx *ownershipTx) error {
	count := func(query string, args ...any) (int, error) {
		var n int
		err := tx.QueryRowContext(tx.ctx, tx.bind(query), args...).Scan(&n)
		return n, err
	}
	for _, check := range []struct {
		what  string
		query string
		want  int
	}{
		{"principals", "SELECT COUNT(*) FROM tenant_principals", len(p.Principals)},
		{"principal sources", "SELECT COUNT(*) FROM tenant_principal_sources", len(p.Sources)},
		{"device owners", "SELECT COUNT(*) FROM tenant_device_owners", len(p.Devices)},
		{"migration records", "SELECT COUNT(*) FROM tenant_migration_records", len(p.Report.Findings)},
		{"history rules", "SELECT COUNT(*) FROM tenant_history_owners", len(p.HistoryRules)},
		{"device owners outside the server registry",
			"SELECT COUNT(*) FROM tenant_device_owners o LEFT JOIN peers d ON d.id = o.device_id WHERE d.id IS NULL", 0},
		{"memberships without an organization",
			"SELECT COUNT(*) FROM tenant_memberships m LEFT JOIN tenant_organizations o ON o.org_id = m.org_id WHERE o.org_id IS NULL", 0},
		{"direct device records without an owner",
			`SELECT COUNT(*) FROM tenant_migration_records r LEFT JOIN tenant_device_owners o
				ON o.device_id = r.legacy_id AND o.org_id = r.org_id
				WHERE r.source = 'device' AND r.disposition = 'direct' AND o.device_id IS NULL`, 0},
	} {
		got, err := count(check.query)
		if err != nil {
			return err
		}
		if got != check.want {
			return fmt.Errorf("reconcile %s: the tables hold %d, the plan %d", check.what, got, check.want)
		}
	}
	return nil
}
