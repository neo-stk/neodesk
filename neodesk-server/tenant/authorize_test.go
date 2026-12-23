package tenant_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/migrate"
	"github.com/neodeskapp/neodesk/neodesk-server/tenant"
)

// The authorizer reads what the ownership backfill wrote: a held device or
// history record is out of every organization's reach, an owned one only in
// its owner's, and a platform operation needs a reviewed grant.
func TestAuthorizerOnBackfilledOwnership(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		for _, statement := range []string{
			`INSERT INTO users (id, username, password_hash, role) VALUES
				(200, 'boss', 'x', 'super_admin'), (201, 'op', 'x', 'operator'), (202, 'viewer', 'x', 'viewer')`,
			`INSERT INTO organizations (id, name, slug) VALUES ('org-a', 'Org A', 'org-a'), ('org-b', 'Org B', 'org-b')`,
			`INSERT INTO peers (id) VALUES ('a-device'), ('b-device'), ('held-device')`,
			`INSERT INTO org_devices (org_id, device_id) VALUES
				('org-a', 'a-device'), ('org-b', 'b-device'), ('org-a', 'held-device'), ('org-b', 'held-device')`,
			`INSERT INTO org_users (id, org_id, server_user_id, username, role, password_hash) VALUES
				('op-a', 'org-a', 201, 'op', 'user', ''), ('op-b', 'org-b', 201, 'op', 'admin', ''),
				('viewer-a', 'org-a', 202, 'viewer', 'user', '')`,
		} {
			if _, err := sdb.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		mappings := filepath.Join(t.TempDir(), "review.json")
		if err := os.WriteFile(mappings, []byte(`{"legacy_tenants": [], "platform_grants": [
			{"user_id": "200", "operation": "server.config", "evidence_id": "change-1", "reviewed_by": "200"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, diagnostics bytes.Buffer
		if rc := migrate.Main([]string{"-mode", "ownership-backfill", "-src", storetest.DSN(t, sdb), "-ownership-mappings", mappings}, &out, &diagnostics); rc != 0 {
			t.Fatalf("backfill: exit %d: %s", rc, &diagnostics)
		}
		principal := func(userID string) string {
			t.Helper()
			var id string
			if err := sdb.QueryRow(ctx, "SELECT principal_id FROM tenant_principal_sources WHERE source = 'users' AND legacy_id = ?", userID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		op, viewer, boss := principal("201"), principal("202"), principal("200")

		a := tenant.Authorizer{DB: sdb}
		in := func(p, org string) tenant.Actor {
			return tenant.Actor{PrincipalID: p, OrganizationID: org, SignInMethod: tenant.SignInLocal}
		}
		check := func(name string, actor tenant.Actor, req tenant.Request, want error) {
			t.Helper()
			err := a.Within(ctx, actor, req, func(*store.Tx, tenant.Authorization) error { return nil })
			if !errors.Is(err, want) && !(want == nil && err == nil) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		}

		// Prepared ownership is not in force outside a pilot
		check("before cutover", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: tenant.PermOrgView}, tenant.ErrUnavailable)
		a.Pilot = true

		check("own device", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.connect", DeviceID: "a-device"}, nil)
		check("other organization's device", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.connect", DeviceID: "b-device"}, tenant.ErrDenied)
		check("same device from its owner", in(op, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: "device.connect", DeviceID: "b-device"}, nil)
		for _, org := range []string{"org-a", "org-b"} {
			check("held device in "+org, in(op, org), tenant.Request{OrganizationID: org, Permission: "device.view", DeviceID: "held-device"}, tenant.ErrDenied)
		}
		check("proof for another organization", in(op, "org-a"), tenant.Request{OrganizationID: "org-b", Permission: tenant.PermOrgView}, tenant.ErrDenied)
		// op is an admin of org-b: that role gives no permission of its own, in
		// org-b or elsewhere, and op keeps what its installation role gives there
		for _, org := range []string{"org-a", "org-b"} {
			for _, permission := range []string{"org.manage_users", "user.view"} {
				check("organization admin asks "+permission+" in "+org, in(op, org), tenant.Request{OrganizationID: org, Permission: permission}, tenant.ErrDenied)
			}
		}
		check("installation role of an organization admin", in(op, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: "device.connect", DeviceID: "b-device"}, nil)
		check("permission the role lacks", in(viewer, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.connect", DeviceID: "a-device"}, tenant.ErrDenied)
		check("no membership", in(viewer, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: tenant.PermOrgView}, tenant.ErrDenied)
		check("platform permission through a tenant role", in(boss, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "server.config"}, tenant.ErrDenied)

		// History: a stamped record belongs to its organization, an unstamped
		// one is held on an installation with explicit ownership
		billing := &tenant.HistoricalRecord{Source: "billing_sessions", RecordedOrganizationID: "org-b"}
		check("stamped history from its owner", in(op, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: "device.view", Historical: billing}, nil)
		// A backfilled technician gets no billing.view: the role has the
		// support pages only
		check("billing the technician's role lacks", in(op, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: "billing.view", Historical: billing}, tenant.ErrDenied)
		check("stamped history elsewhere", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.view", Historical: billing}, tenant.ErrDenied)
		unstamped := &tenant.HistoricalRecord{Source: "audit_log"}
		check("held history", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.view", Historical: unstamped}, tenant.ErrDenied)
		gone := &tenant.HistoricalRecord{Source: "billing_sessions", RecordedOrganizationID: "deleted-org"}
		check("history of an unknown organization", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: "device.view", Historical: gone}, tenant.ErrDenied)

		if err := a.AuthorizePlatform(ctx, boss, "server.config"); err != nil {
			t.Errorf("reviewed platform grant: %v", err)
		}
		if err := a.AuthorizePlatform(ctx, boss, "server.keys"); !errors.Is(err, tenant.ErrDenied) {
			t.Errorf("platform operation without a grant: %v", err)
		}

		// Suspension and a disabled principal end access at once
		if _, err := sdb.Exec(ctx, "UPDATE tenant_organizations SET status = 'suspended' WHERE org_id = 'org-b'"); err != nil {
			t.Fatal(err)
		}
		check("suspended organization", in(op, "org-b"), tenant.Request{OrganizationID: "org-b", Permission: tenant.PermOrgView}, tenant.ErrDenied)
		check("other organization still usable", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: tenant.PermOrgView}, nil)
		if _, err := sdb.Exec(ctx, "UPDATE tenant_principals SET status = 'disabled' WHERE id = ?", op); err != nil {
			t.Fatal(err)
		}
		check("disabled principal", in(op, "org-a"), tenant.Request{OrganizationID: "org-a", Permission: tenant.PermOrgView}, tenant.ErrDenied)
	})
}

// On an installation without explicit ownership, the default organization
// owns the devices and the unstamped history.
func TestAuthorizerDefaultOrganizationHistory(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		for _, statement := range []string{
			`INSERT INTO users (id, username, password_hash, role) VALUES (201, 'op', 'x', 'operator')`,
			`INSERT INTO peers (id) VALUES ('d1')`,
			`INSERT INTO audit_log (id, action, details) VALUES (1, 'a', '')`,
		} {
			if _, err := sdb.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		var out, diagnostics bytes.Buffer
		if rc := migrate.Main([]string{"-mode", "ownership-backfill", "-src", storetest.DSN(t, sdb)}, &out, &diagnostics); rc != 0 {
			t.Fatalf("backfill: exit %d: %s", rc, &diagnostics)
		}
		var org, op string
		if err := sdb.QueryRow(ctx, "SELECT default_org_id FROM tenant_ownership_migration").Scan(&org); err != nil {
			t.Fatal(err)
		}
		if err := sdb.QueryRow(ctx, "SELECT principal_id FROM tenant_principal_sources WHERE legacy_id = '201'").Scan(&op); err != nil {
			t.Fatal(err)
		}
		a := tenant.Authorizer{DB: sdb, Pilot: true}
		actor := tenant.Actor{PrincipalID: op, OrganizationID: org, SignInMethod: tenant.SignInLocal}
		for name, req := range map[string]tenant.Request{
			"device":  {OrganizationID: org, Permission: "device.view", DeviceID: "d1"},
			"history": {OrganizationID: org, Permission: "device.view", Historical: &tenant.HistoricalRecord{Source: "audit_log"}},
		} {
			if err := a.Within(ctx, actor, req, func(*store.Tx, tenant.Authorization) error { return nil }); err != nil {
				t.Errorf("%s in the default organization: %v", name, err)
			}
		}
	})
}
