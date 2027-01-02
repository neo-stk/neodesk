package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/recordings"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

func TestOwnershipPreview(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		name := "single"
		if mixed {
			name = "mixed"
		}
		t.Run(name, func(t *testing.T) {
			var sqliteReport []byte
			storetest.Each(t, func(t *testing.T, sdb *store.DB) {
				storetest.Prepare(t, sdb, storetest.GoServerFirst)
				ctx := context.Background()
				if err := recordings.Ensure(ctx, sdb); err != nil {
					t.Fatal(err)
				}
				statements := []string{
					`INSERT INTO users (id, username, password_hash, role, auth_provider) VALUES
						(200, 'person@example.test', 'privatePasswordHash', 'admin', 'local'),
						(201, 'another@example.test', 'privatePasswordHash', 'viewer', 'oidc')`,
					`INSERT INTO users (id, username, password_hash, role, disabled, is_server_admin) VALUES
						(202, 'Admin', 'privatePasswordHash', 'super_admin', TRUE, FALSE),
						(203, 'flagged', 'privatePasswordHash', 'viewer', FALSE, TRUE)`,
					`INSERT INTO peers (id) VALUES ('only-server'), ('both'), ('other'), ('multiple'), ('token-only'), ('token-clash')`,
					`INSERT INTO peer (id) VALUES ('only-console'), ('both')`,
					`INSERT INTO audit_log (id, action, details) VALUES (9, 'write', 'privateAuditDetail'), (10, 'write', 'privateAuditDetail')`,
					`INSERT INTO recording_recordings
						(id, org_id, device_id, kind, source, format, started_ms, last_ms, state, storage, location, head_len)
						VALUES ('rec', '', 'both', 'screen', 'web', 'webm', 10, 10, 'complete', 'folder', 'privateStorageLocation', 20)`,
					`INSERT INTO recording_pieces (recording_id, pos, length, stored)
						VALUES ('rec', 0, 100, 120), ('orphan', 0, 100, 120)`,
				}
				if mixed {
					statements = append(statements,
						`INSERT INTO organizations (id, name, slug) VALUES ('org-a', 'Organization A', 'a'), ('org-b', 'Organization B', 'b')`,
						`INSERT INTO tenants (id, name, slug) VALUES (31, 'Legacy A', 'a'), (32, 'Legacy B', 'b')`,
						`INSERT INTO org_devices (device_id, org_id) VALUES
							('both', 'org-a'), ('other', 'org-b'), ('multiple', 'org-a'),
							('multiple', 'org-b'), ('only-server', 'org-a'), ('token-clash', 'org-b')`,
						`INSERT INTO device_tokens (token_hash, peer_id, org_id) VALUES
							('privateTokenHash1', 'token-only', 'org-a'), ('privateTokenHash2', 'token-clash', 'org-a'),
							('privateTokenHash3', 'only-server', 'org-a')`,
						`INSERT INTO tenant_devices (id, device_id, tenant_id) VALUES (51, 'both', 31), (52, 'other', 31), (53, 'missing', 32)`,
						`INSERT INTO tenant_users (id, user_id, tenant_id) VALUES (61, 200, 31), (62, 200, 32)`,
						`INSERT INTO org_users (id, org_id, server_user_id, username, email, password_hash)
							VALUES ('linked', 'org-a', 200, 'linked', '', ''),
							('standalone', 'org-b', 0, 'person@example.test', 'privateEmail@example.test', 'privateOrgHash')`,
						`UPDATE recording_recordings SET org_id = 'org-b' WHERE id = 'rec'`,
						`INSERT INTO billing_sessions (id, org_id, device_id, started_at) VALUES ('bill', 'org-b', 'both', '2025-01-01T00:00:00Z')`,
						`INSERT INTO billing_session_ledger (id, session_id, event_type) VALUES (71, 'bill', 'start'), (72, 'gone', 'start')`)
				}
				for _, sql := range statements {
					if _, err := sdb.Exec(ctx, sql); err != nil {
						t.Fatalf("seed ownership fixture: %v", err)
					}
				}
				var out, summary bytes.Buffer
				if status := Main([]string{"-mode", "ownership-preview", "-src", storetest.DSN(t, sdb)}, &out, &summary); status != 0 {
					t.Fatalf("exit %d: %s", status, &summary)
				}
				if !strings.Contains(summary.String(), "operator decisions") || !strings.Contains(summary.String(), "240 stored bytes") {
					t.Fatalf("summary: %s", &summary)
				}
				for _, secret := range []string{"private", "person@example.test", "another@example.test"} {
					if strings.Contains(out.String(), secret) || strings.Contains(summary.String(), secret) {
						t.Errorf("preview includes data other than record IDs: %q", secret)
					}
				}
				if !sdb.IsPostgres() {
					sqliteReport = bytes.Clone(out.Bytes())
				} else if !bytes.Equal(sqliteReport, out.Bytes()) {
					t.Errorf("SQLite and PostgreSQL reports differ:\nSQLite: %s\nPostgreSQL: %s", sqliteReport, &out)
				}
				var report ownershipReport
				if err := json.Unmarshal(out.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				checkOwnershipReport(t, report, mixed)
			})
		})
	}
}

func checkOwnershipReport(t *testing.T, report ownershipReport, mixed bool) {
	t.Helper()
	wantAssets := recordingAssetCounts{Recordings: 1, Pieces: 2, Headers: 1, Orphaned: 1, StoredBytes: 240, HeaderBytes: 20}
	if report.DefaultOrganization == mixed || report.Version != 1 || report.Recordings != wantAssets {
		t.Fatalf("invalid report header: %+v", report)
	}
	found := make(map[ownershipRef]ownershipFinding)
	for _, f := range report.Findings {
		if _, duplicate := found[f.ownershipRef]; duplicate {
			t.Errorf("duplicate finding for %+v", f.ownershipRef)
		}
		found[f.ownershipRef] = f
	}
	check := func(source, id, reason, org string, disposition ownershipDisposition) ownershipFinding {
		t.Helper()
		f := found[ownershipRef{Source: source, ID: id}]
		if f.Reason != reason || f.OrganizationID != org || f.Disposition != disposition {
			t.Errorf("%s %s: %+v, want %s %s %q", source, id, f, disposition, reason, org)
		}
		return f
	}
	check("users", "201", "verify_external_identity", "", ownershipDecision)
	shared := check("users", "202", "review_platform_authority", "", ownershipDecision)
	if !slices.Contains(shared.Additional, "shared_admin_account_suspected") || !slices.Contains(shared.Additional, "account_disabled") {
		t.Errorf("shared, disabled administrator: %+v", shared)
	}
	check("users", "203", "review_platform_authority", "", ownershipDecision)
	check("recording_pieces", "orphan/0", "missing_recording_metadata", "", ownershipHold)

	groups := make(map[string]historyGroup)
	for _, g := range report.History {
		key := g.Source + " " + g.OrganizationID
		if _, duplicate := groups[key]; duplicate {
			t.Errorf("duplicate history group %s", key)
		}
		groups[key] = g
	}
	group := func(source, org, reason string, disposition ownershipDisposition, records int64, first, last string) {
		t.Helper()
		g := groups[source+" "+org]
		if g.Reason != reason || g.Disposition != disposition || g.Records != records || g.FirstID != first || g.LastID != last {
			t.Errorf("%s %q: %+v, want %s %s %d records %s..%s", source, org, g, disposition, reason, records, first, last)
		}
	}
	// Every record is counted once, as a finding or in a history group
	records := int64(len(report.Findings))
	for _, g := range report.History {
		records += g.Records
	}
	if total := int64(report.Counts.Direct + report.Counts.OperatorDecisions + report.Counts.Hold); total != records {
		t.Errorf("counts %+v add up to %d, findings and history hold %d records", report.Counts, total, records)
	}
	if !mixed {
		check("installation", "default", "create_default_organization", "", ownershipDecision)
		check("device", "both", "default_organization_device", "", ownershipDirect)
		check("device", "only-console", "default_organization_device", "", ownershipDirect)
		check("recording_recordings", "rec", "default_organization_history", "", ownershipDirect)
		group("audit_log", "", "default_organization_history", ownershipDirect, 2, "9", "10")
		return
	}
	group("audit_log", "", "historical_ownership_unproven", ownershipHold, 2, "9", "10")
	group("billing_sessions", "org-b", "preserve_recorded_organization", ownershipDirect, 1, "bill", "bill")
	group("billing_session_ledger", "org-b", "preserve_recorded_organization", ownershipDirect, 1, "71", "71")
	group("billing_session_ledger", "", "missing_billing_session", ownershipHold, 1, "72", "72")
	check("device", "both", "cross_model_device_assignment_unverified", "", ownershipHold)
	check("device", "only-server", "explicit_device_owner", "org-a", ownershipDirect)
	check("device", "token-only", "enrollment_token_owner", "org-a", ownershipDirect)
	check("device", "token-clash", "enrollment_token_owner_disagrees", "", ownershipHold)
	check("device", "multiple", "multiple_device_assignments", "", ownershipHold)
	check("device", "missing", "missing_device", "", ownershipHold)
	check("tenants", "31", "legacy_tenant_spans_organizations", "", ownershipDecision)
	check("org_users", "linked", "preserve_explicit_account_link", "org-a", ownershipDirect)
	check("recording_recordings", "rec", "preserve_recorded_organization", "org-b", ownershipDirect)
	admin := check("users", "200", "review_platform_authority", "", ownershipDecision)
	if !slices.Contains(admin.Additional, "administrator_spans_multiple_scopes") || slices.Contains(admin.Additional, "shared_admin_account_suspected") {
		t.Errorf("administrator across scopes: %+v", admin)
	}
	standalone := check("org_users", "standalone", "standalone_principal", "org-b", ownershipDirect)
	if !slices.Contains(standalone.Additional, "duplicate_username_unverified") {
		t.Errorf("standalone identity collision: %+v", standalone)
	}
}

func TestOwnershipPreviewReadOnlySQLite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source # preview.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT, role TEXT)`,
		`CREATE TABLE peers (id TEXT PRIMARY KEY)`,
		`INSERT INTO peers VALUES ('device')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(dir, "recording.asset")
	if err := os.WriteFile(asset, []byte("asset data"), 0o400); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read(path)
	var out, stderr bytes.Buffer
	if status := Main([]string{"-mode", "ownership-preview", "-src", path}, &out, &stderr); status != 0 {
		t.Fatalf("exit %d: %s", status, &stderr)
	}
	if !bytes.Equal(before, read(path)) || string(read(asset)) != "asset data" {
		t.Fatal("preview changed the source database or recording")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatalf("unexpected files after preview: %v (%v)", files, err)
	}
	if status := Main([]string{"-mode", "ownership-preview", "-src", path, "-dst", asset}, &out, &stderr); status != 2 {
		t.Fatalf("preview with a destination: exit %d", status)
	}
}
