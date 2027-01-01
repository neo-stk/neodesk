package backup

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// TestAuditRefsRestoreWithTheirLog: the references of the audit entries
// come back with the log or not at all. An archive made before audit_refs
// existed empties them, so no entry of the restored log is about a device
// of the log it replaced; an archive with both restores both; references
// without their log are left out; and when the references can't be
// written, the log stays as it was.
func TestAuditRefsRestoreWithTheirLog(t *testing.T) {
	const entry = `{"id":1,"user_id":50,"action":"login","details":"%s","ip_address":"127.0.0.1","created_at":"2026-11-18 14:58:36","chain_seq":1}`
	logOf := func(details string) string { return strings.Replace(entry, "%s", details, 1) }
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" {
				needPostgres(t)
			}
			ctx := context.Background()
			in := newInstall(t, dialect)
			if err := auditlog.Ensure(ctx, in.db); err != nil {
				t.Fatal(err)
			}
			reset := func() {
				t.Helper()
				for _, q := range []string{`DELETE FROM audit_refs`, `DELETE FROM audit_log`,
					`INSERT INTO audit_log (id, action, details, ip_address, created_at, chain_seq) VALUES (1, 'login', 'live', '127.0.0.1', '2026-11-18 14:58:36', 1)`,
					`INSERT INTO audit_refs (seq, device_id, org_id) VALUES (1, '700000001', 'org-live')`} {
					if _, err := in.db.Exec(ctx, q); err != nil {
						t.Fatalf("%s: %v", q, err)
					}
				}
			}
			state := func() string {
				t.Helper()
				var details string
				if err := in.db.QueryRow(ctx, `SELECT details FROM audit_log WHERE id = 1`).Scan(&details); err != nil {
					t.Fatal(err)
				}
				return details + " " + refsOf(t, in.db)
			}
			restore := func(tables string) ImportResult {
				t.Helper()
				res, err := importAllTables(ctx, in.db, parsedJSON(t, `{"tables":{`+tables+`}}`), time.Now, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}

			reset()
			res := restore(`"audit_log":[` + logOf("old-archive") + `]`)
			if got := state(); got != "old-archive -" {
				t.Errorf("an archive without references: %s, want the log and no references", got)
			}
			if strings.Join(res.Restored, ",") != "audit_log" || len(res.Warnings) != 0 {
				t.Errorf("result %+v", res)
			}

			reset()
			restore(`"audit_log":[` + logOf("new-archive") + `],"audit_refs":[{"seq":1,"device_id":"700000002","org_id":"org-2"}]`)
			if got := state(); got != "new-archive 1:700000002:org-2" {
				t.Errorf("an archive with both: %s", got)
			}

			reset()
			res = restore(`"audit_refs":[{"seq":1,"device_id":"700000003","org_id":"org-3"}]`)
			if got := state(); got != "live 1:700000001:org-live" || !strings.Contains(strings.Join(res.Skipped, ","), "audit_refs") {
				t.Errorf("references without their log: %s, skipped %v", got, res.Skipped)
			}

			reset()
			res = restore(`"audit_log":[` + logOf("half") + `],"audit_refs":[{"seq":1,"device_id":"700000004"},{"seq":"not-a-number","device_id":"700000005"}]`)
			if got := state(); got != "live 1:700000001:org-live" {
				t.Errorf("references that couldn't be written: %s, want the log and references as they were", got)
			}
			if len(res.Warnings) != 2 {
				t.Errorf("warnings %v, want one per table", res.Warnings)
			}
		})
	}
}

// refsOf lists audit_refs as seq:device:org, "-" for none.
func refsOf(t *testing.T, db *store.DB) string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT seq, device_id, org_id FROM audit_refs ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var seq int64
		var dev, org string
		if err := rows.Scan(&seq, &dev, &org); err != nil {
			t.Fatal(err)
		}
		out = append(out, strconv.FormatInt(seq, 10)+":"+dev+":"+org)
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ",")
}
