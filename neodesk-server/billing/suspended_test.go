package billing

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// eachDatabase runs test on a new SQLite database and, when
// NEODESK_TEST_POSTGRES_DSN names a server, on a new PostgreSQL
// database, both migrated.
func eachDatabase(t *testing.T, test func(t *testing.T, database db.Database)) {
	t.Run("sqlite", func(t *testing.T) {
		database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "billing.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close() })
		if err := database.Migrate(); err != nil {
			t.Fatal(err)
		}
		test(t, database)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("NEODESK_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("NEODESK_TEST_POSTGRES_DSN is not set")
		}
		ctx := context.Background()
		name := fmt.Sprintf("ndgo_billing_%d", time.Now().UnixNano())
		admin, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			admin.Close(ctx)
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			admin.Close(ctx)
		})
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		database, err := db.OpenPostgres(u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close() })
		if err := database.Migrate(); err != nil {
			t.Fatal(err)
		}
		test(t, database)
	})
}

// TestSuspendedContractRefusesConnections: a device whose contract is
// suspended is refused with billing_suspended, and is let through again
// when the contract is active (RV226).
func TestSuspendedContractRefusesConnections(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", IncludedMinutes: 60, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		contract := &db.BillingContract{
			ID: "suspended", TargetType: db.BillingTargetDevice, TargetKey: "SUSPDEV1",
			PackageID: "pkg", Status: ContractSuspended, RemainingMinutes: 60, Currency: "EUR",
		}
		if err := database.CreateBillingContract(contract); err != nil {
			t.Fatal(err)
		}
		svc := NewService(database, nil, 1, false)

		check := svc.CheckConnection("SUSPDEV1")
		if check.Allowed || check.Reason != "billing_suspended" || check.ContractID != "suspended" {
			t.Errorf("suspended contract: %+v, want refused with billing_suspended", check)
		}

		contract.Status = ContractActive
		if err := database.UpdateBillingContract(contract, false); err != nil {
			t.Fatal(err)
		}
		if check := svc.CheckConnection("SUSPDEV1"); !check.Allowed || !check.HasBilling {
			t.Errorf("active contract: %+v, want allowed with billing", check)
		}
	})
}

// TestABillingSessionNamesItsDevice: the session carries the name the
// console shows for the device, its alias or else its hostname, so the
// billing list doesn't show a bare ID.
func TestABillingSessionNamesItsDevice(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", IncludedMinutes: 60, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		for _, d := range []struct{ id, hostname, alias string }{
			{"NAMEDEV1", "pc-0042", "Front desk"},
			{"NAMEDEV2", "pc-0043", ""},
		} {
			if err := database.UpsertPeer(&db.Peer{ID: d.id, Hostname: d.hostname, DisplayName: d.alias}); err != nil {
				t.Fatal(err)
			}
			if err := database.CreateBillingContract(&db.BillingContract{
				ID: "c-" + d.id, TargetType: db.BillingTargetDevice, TargetKey: d.id,
				PackageID: "pkg", Status: ContractActive, RemainingMinutes: 60, Currency: "EUR",
			}); err != nil {
				t.Fatal(err)
			}
		}
		svc := NewService(database, nil, 1, false)
		for id, want := range map[string]string{"NAMEDEV1": "Front desk", "NAMEDEV2": "pc-0043"} {
			uuid := "relay-" + id
			if err := svc.PrepareRelay(uuid, id, "", ""); err != nil {
				t.Fatal(err)
			}
			svc.ActivateRelay(uuid)
			sess, err := database.GetBillingSessionByRelayUUID(uuid)
			if err != nil || sess == nil {
				t.Fatalf("%s: no session (%v)", id, err)
			}
			if sess.DeviceName != want {
				t.Errorf("%s: device name %q, want %q", id, sess.DeviceName, want)
			}
		}
	})
}
