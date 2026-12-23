package migrate

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestOwnershipBackfillResumeAndReconcile(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		exec := func(statement string) {
			t.Helper()
			if _, err := sdb.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		exec(`INSERT INTO users (id, username, password_hash, role) VALUES
			(200, 'admin', 'no-password', 'super_admin'), (201, 'operator', 'no-password', 'operator')`)
		exec(`INSERT INTO organizations (id, name, slug) VALUES ('org-a', 'Org A', 'org-a'), ('org-b', 'Org B', 'org-b')`)
		exec(`INSERT INTO tenants (id, name, slug) VALUES (7, 'Old tenant', 'old-tenant')`)
		exec(`INSERT INTO peers (id) VALUES ('both'), ('conflict'), ('legacy'), ('unassigned')`)
		exec(`INSERT INTO org_devices (org_id, device_id) VALUES ('org-a', 'both'), ('org-b', 'conflict')`)
		exec(`INSERT INTO tenant_devices (tenant_id, device_id) VALUES (7, 'both'), (7, 'conflict'), (7, 'legacy')`)
		exec(`INSERT INTO tenant_users (tenant_id, user_id) VALUES (7, 201)`)
		exec(`INSERT INTO org_users (id, org_id, server_user_id, username, role, password_hash) VALUES
			('linked', 'org-b', 201, 'operator', 'admin', ''), ('independent', 'org-a', 0, 'operator', 'user', 'separate')`)
		exec(`INSERT INTO billing_sessions (id, org_id, device_id, started_at) VALUES ('historical', 'org-b', 'both', '2025-01-01T00:00:00Z')`)

		source := storetest.DSN(t, sdb)
		b := openBackfillTest(t, source)
		review := ownershipMappingFile{Tenants: []tenantMapping{{"7", "org-a", "review-ticket-7", "200"}}}
		invalid := ownershipMappingFile{Tenants: []tenantMapping{{"7", "org-a", "review-ticket-7", "201"}}}
		if _, _, err := b.prepare(ctx, invalid); err == nil || !strings.Contains(err.Error(), "reviewer") {
			t.Fatalf("unprivileged reviewer: %v", err)
		}
		plan, state, err := b.prepare(ctx, review)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.apply(ctx, plan, state, "principals"); err != nil {
			t.Fatal(err)
		}

		cell := func(query string, args ...any) string {
			t.Helper()
			var text string
			if err := sdb.QueryRow(ctx, query, args...).Scan(&text); err != nil {
				t.Fatal(err)
			}
			return text
		}
		if checkpoint := cell("SELECT checkpoint FROM tenant_ownership_migration WHERE id = 1"); checkpoint != "principals" {
			t.Fatalf("checkpoint %q", checkpoint)
		}
		principal := cell(`SELECT principal_id FROM tenant_principal_sources WHERE source = 'users' AND legacy_id = '201'`)
		if linked := cell(`SELECT principal_id FROM tenant_principal_sources WHERE source = 'org_users' AND legacy_id = 'linked'`); linked != principal {
			t.Errorf("linked principal %q differs from installation principal %q", linked, principal)
		}
		if standalone := cell(`SELECT principal_id FROM tenant_principal_sources WHERE source = 'org_users' AND legacy_id = 'independent'`); standalone == principal {
			t.Error("standalone account inherited a principal by username")
		}

		// Resume without supplying the mapping again. Its verified references
		// and provenance were committed by the organizations checkpoint.
		nextPlan, nextState, err := b.prepare(ctx, ownershipMappingFile{})
		if err != nil {
			t.Fatal(err)
		}
		if nextState.Digest != state.Digest || nextState.Checkpoint != "principals" {
			t.Fatalf("resume unexpectedly lost progress: %+v", nextState)
		}
		if err := b.apply(ctx, nextPlan, nextState, "prepared"); err != nil {
			t.Fatal(err)
		}
		assert := func(query, want string) {
			t.Helper()
			if got := cell(query); got != want {
				t.Errorf("%s = %q, want %q", query, got, want)
			}
		}
		assert(`SELECT checkpoint FROM tenant_ownership_migration WHERE id = 1`, "prepared")
		assert(`SELECT org_id FROM tenant_device_owners WHERE device_id = 'both'`, "org-a")
		assert(`SELECT org_id FROM tenant_device_owners WHERE device_id = 'legacy'`, "org-a")
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_device_owners WHERE device_id IN ('conflict', 'unassigned')`, "0")
		assert(`SELECT reason_code FROM tenant_migration_records WHERE source = 'device' AND legacy_id = 'conflict'`, "cross_model_device_assignment_conflict")
		assert(`SELECT disposition FROM tenant_history_owners WHERE source = 'audit_log'`, "hold")
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_history_owners WHERE owner_org_id IS NOT NULL`, "0")
		// The operator keeps its installation rights in both organizations it
		// belongs to; its organization admin role in org-b adds no
		// permission, and no tenant role holds a platform operation
		roles := func(org string) string {
			t.Helper()
			rows, err := sdb.Query(ctx, `SELECT a.role_id FROM tenant_role_assignments a
				WHERE a.org_id = ? AND a.principal_id = ? ORDER BY a.role_id`, org, principal)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var out []string
			for rows.Next() {
				var role string
				if err := rows.Scan(&role); err != nil {
					t.Fatal(err)
				}
				out = append(out, role)
			}
			return strings.Join(out, ",")
		}
		if got := roles("org-a"); got != "legacy-installation:operator" {
			t.Errorf("operator roles in org-a: %s", got)
		}
		if got := roles("org-b"); got != "legacy-installation:operator,legacy-organization:admin" {
			t.Errorf("operator roles in org-b: %s", got)
		}
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_role_permissions WHERE role_id = 'legacy-installation:operator' AND permission = 'device.connect'`, "2")
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_role_permissions WHERE role_id = 'legacy-organization:admin' AND permission <> 'org.view'`, "0")
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_role_permissions WHERE permission IN ('server.config', 'org.create', 'metrics.view')`, "0")

		exec(`INSERT INTO peers (id) VALUES ('since-preview')`)
		exec(`INSERT INTO tenant_devices (tenant_id, device_id) VALUES (7, 'since-preview')`)
		exec(`DELETE FROM tenant_devices WHERE device_id = 'legacy'`)
		var out, diagnostics bytes.Buffer
		if rc := Main([]string{"-mode", "ownership-backfill", "-src", source}, &out, &diagnostics); rc != 0 {
			t.Fatalf("exit %d: %s", rc, &diagnostics)
		}
		assert(`SELECT org_id FROM tenant_device_owners WHERE device_id = 'since-preview'`, "org-a")
		assert(`SELECT CAST(COUNT(*) AS TEXT) FROM tenant_device_owners WHERE device_id = 'legacy'`, "0")
		assert(`SELECT principal_id FROM tenant_principal_sources WHERE source = 'users' AND legacy_id = '201'`, principal)
		assert(`SELECT evidence_id FROM tenant_legacy_tenants WHERE legacy_tenant_id = '7'`, "review-ticket-7")

		if _, err := sdb.Exec(ctx, `INSERT INTO tenant_device_owners (device_id, org_id, source) VALUES ('both', 'org-b', 'test')`); err == nil {
			t.Error("the database accepted a second organization owner for one wire ID")
		}
	})
}

func TestOwnershipBackfillKeepsOneDefaultOrganization(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		source := storetest.DSN(t, sdb)
		for _, id := range []string{"first", "second"} {
			if _, err := sdb.Exec(ctx, "INSERT INTO peers (id) VALUES (?)", id); err != nil {
				t.Fatal(err)
			}
			var out, diagnostics bytes.Buffer
			if rc := Main([]string{"-mode", "ownership-backfill", "-src", source}, &out, &diagnostics); rc != 0 {
				t.Fatalf("exit %d: %s", rc, &diagnostics)
			}
		}
		for table, want := range map[string]int{"organizations": 1, "tenant_organizations": 1, "tenant_device_owners": 2} {
			var count int
			if err := sdb.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s", table)).Scan(&count); err != nil || count != want {
				t.Fatalf("%s count %d want %d: %v", table, count, want, err)
			}
		}
	})
}

func openBackfillTest(t *testing.T, source string) ownershipBackfill {
	t.Helper()
	var b ownershipBackfill
	var closeHandle func()
	var err error
	b.pg = isPG(source)
	if b.pg {
		b.db, closeHandle, err = openOwnershipSource(context.Background(), source)
	} else {
		b.db, closeHandle, err = openOwnershipSQLite(source, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeHandle)
	return b
}

// A backfill stopped after any checkpoint and resumed ends with the same
// rows as one that ran through at once.
func TestOwnershipBackfillInterruptedMatchesClean(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		for _, statement := range []string{
			`INSERT INTO users (id, username, password_hash, role) VALUES (200, 'boss', 'x', 'super_admin'), (201, 'op', 'x', 'operator')`,
			`INSERT INTO organizations (id, name, slug) VALUES ('org-a', 'Org A', 'org-a')`,
			`INSERT INTO peers (id) VALUES ('d1'), ('d2'), ('d3')`,
			`INSERT INTO org_devices (org_id, device_id) VALUES ('org-a', 'd1'), ('org-a', 'd2')`,
			`INSERT INTO org_users (id, org_id, server_user_id, username, role, password_hash) VALUES
				('m1', 'org-a', 201, 'op', 'owner', ''), ('m2', 'org-a', 0, 'solo', 'user', 'x')`,
			`INSERT INTO audit_log (id, action, details) VALUES (1, 'a', ''), (2, 'b', '')`,
		} {
			if _, err := sdb.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		source := storetest.DSN(t, sdb)
		review := ownershipMappingFile{PlatformGrants: []platformMapping{{"200", "server.config", "change-12", "200"}}}
		b := openBackfillTest(t, source)
		dump := func() string {
			t.Helper()
			var out strings.Builder
			for _, q := range []string{
				"SELECT org_id FROM tenant_organizations",
				"SELECT id || ' ' || status FROM tenant_principals",
				"SELECT source || ' ' || legacy_id || ' ' || principal_id FROM tenant_principal_sources",
				"SELECT org_id || ' ' || principal_id || ' ' || status FROM tenant_memberships",
				"SELECT org_id || ' ' || role_id FROM tenant_roles",
				"SELECT org_id || ' ' || role_id || ' ' || permission || ' ' || effect FROM tenant_role_permissions",
				"SELECT org_id || ' ' || principal_id || ' ' || role_id || ' ' || grant_source || ' ' || grant_id FROM tenant_role_assignments",
				"SELECT device_id || ' ' || org_id || ' ' || source FROM tenant_device_owners",
				"SELECT principal_id || ' ' || operation || ' ' || grant_id FROM tenant_platform_grants",
				"SELECT source || ' ' || legacy_id || ' ' || disposition || ' ' || reason_code || ' ' || COALESCE(org_id, '-') FROM tenant_migration_records",
				"SELECT source || ' ' || COALESCE(owner_org_id, '-') || ' ' || disposition FROM tenant_history_owners",
				"SELECT checkpoint FROM tenant_ownership_migration",
			} {
				rows, err := sdb.Query(ctx, q+" ORDER BY 1")
				if err != nil {
					t.Fatalf("%s: %v", q, err)
				}
				for rows.Next() {
					var line string
					if err := rows.Scan(&line); err != nil {
						t.Fatal(err)
					}
					out.WriteString(line + "\n")
				}
				rows.Close()
			}
			return out.String()
		}

		for _, stop := range []string{"organizations", "principals", "devices"} {
			// Start over from the plan, stop after one checkpoint, then resume
			if _, err := sdb.Exec(ctx, "UPDATE tenant_ownership_migration SET snapshot_digest = '', checkpoint = 'plan'"); err != nil && stop != "organizations" {
				t.Fatal(err)
			}
			plan, state, err := b.prepare(ctx, review)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.apply(ctx, plan, state, stop); err != nil {
				t.Fatal(err)
			}
			interrupted := dump()
			plan, state, err = b.prepare(ctx, review)
			if err != nil {
				t.Fatal(err)
			}
			if state.Checkpoint != stop {
				t.Fatalf("resume after %s starts at %s", stop, state.Checkpoint)
			}
			if err := b.apply(ctx, plan, state, "prepared"); err != nil {
				t.Fatal(err)
			}
			resumed := dump()
			if resumed == interrupted {
				t.Fatalf("resuming after %s wrote nothing", stop)
			}

			// A clean run of the same snapshot
			if _, err := sdb.Exec(ctx, "UPDATE tenant_ownership_migration SET snapshot_digest = '', checkpoint = 'plan'"); err != nil {
				t.Fatal(err)
			}
			plan, state, err = b.prepare(ctx, review)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.apply(ctx, plan, state, "prepared"); err != nil {
				t.Fatal(err)
			}
			if clean := dump(); clean != resumed {
				t.Errorf("stopped after %s and resumed:\n%s\nclean run:\n%s", stop, resumed, clean)
			}
		}
		if !strings.Contains(dump(), "server.config change-12") {
			t.Error("the reviewed platform grant is missing")
		}
	})
}
