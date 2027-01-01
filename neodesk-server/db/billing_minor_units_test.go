package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The billing tables as servers before minor units made them: amounts and
// rates as floats, a currency of free text on contracts too, and the
// table of exchange rates.
var (
	sqliteFloatBilling = []string{
		`CREATE TABLE billing_packages (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT DEFAULT '',
			included_minutes INTEGER NOT NULL DEFAULT 0,
			overage_rate REAL NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now'))
		, rounding_minutes INTEGER NOT NULL DEFAULT 10)`,
		`CREATE TABLE billing_contracts (
			id TEXT PRIMARY KEY,
			target_type TEXT NOT NULL DEFAULT 'org',
			target_key TEXT NOT NULL,
			package_id TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'active',
			remaining_minutes INTEGER NOT NULL DEFAULT 0,
			overage_rate REAL,
			hourly_rate REAL NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			valid_from TEXT,
			valid_until TEXT,
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now')),
			UNIQUE(target_type, target_key),
			FOREIGN KEY (package_id) REFERENCES billing_packages(id)
		)`,
		`CREATE INDEX idx_billing_contracts_target ON billing_contracts(target_type, target_key)`,
		`CREATE TABLE billing_sessions (
			id TEXT PRIMARY KEY,
			org_id TEXT NOT NULL,
			contract_id TEXT NOT NULL DEFAULT '',
			operator_id TEXT NOT NULL DEFAULT '',
			operator_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_name TEXT NOT NULL DEFAULT '',
			relay_uuid TEXT NOT NULL DEFAULT '',
			transport TEXT NOT NULL DEFAULT 'rustdesk',
			status TEXT NOT NULL DEFAULT 'active',
			billing_phase TEXT NOT NULL DEFAULT 'included',
			started_at TEXT NOT NULL,
			ended_at TEXT,
			raw_seconds INTEGER NOT NULL DEFAULT 0,
			billed_minutes INTEGER NOT NULL DEFAULT 0,
			included_minutes_used INTEGER NOT NULL DEFAULT 0,
			overage_minutes INTEGER NOT NULL DEFAULT 0,
			amount_included REAL NOT NULL DEFAULT 0,
			amount_overage REAL NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			clock_offset_ms_at_start INTEGER NOT NULL DEFAULT 0,
			clock_synced_at_start INTEGER NOT NULL DEFAULT 1,
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now'))
		)`,
		`CREATE TABLE billing_currencies (
			code TEXT PRIMARY KEY,
			symbol TEXT NOT NULL DEFAULT '',
			exchange_rate_to_base REAL NOT NULL DEFAULT 1
		)`,
		`CREATE TABLE billing_period_totals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			contract_id TEXT NOT NULL,
			package_id TEXT NOT NULL DEFAULT '',
			period_ym TEXT NOT NULL,
			timezone TEXT NOT NULL DEFAULT 'UTC',
			included_minutes_used INTEGER NOT NULL DEFAULT 0,
			overage_minutes INTEGER NOT NULL DEFAULT 0,
			amount_overage REAL NOT NULL DEFAULT 0,
			updated_at TEXT DEFAULT (datetime('now')),
			UNIQUE(contract_id, period_ym)
		)`,
	}
	pgFloatBilling = []string{
		`CREATE TABLE billing_packages (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			included_minutes INTEGER NOT NULL DEFAULT 0,
			overage_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE TABLE billing_contracts (
			id TEXT PRIMARY KEY,
			target_type TEXT NOT NULL DEFAULT 'org',
			target_key TEXT NOT NULL,
			package_id TEXT NOT NULL REFERENCES billing_packages(id),
			status TEXT NOT NULL DEFAULT 'active',
			remaining_minutes INTEGER NOT NULL DEFAULT 0,
			overage_rate DOUBLE PRECISION,
			hourly_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			valid_from TIMESTAMPTZ,
			valid_until TIMESTAMPTZ,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			UNIQUE(target_type, target_key)
		)`,
		`CREATE TABLE billing_sessions (
			id TEXT PRIMARY KEY,
			org_id TEXT NOT NULL,
			contract_id TEXT NOT NULL DEFAULT '',
			operator_id TEXT NOT NULL DEFAULT '',
			operator_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_name TEXT NOT NULL DEFAULT '',
			relay_uuid TEXT NOT NULL DEFAULT '',
			transport TEXT NOT NULL DEFAULT 'rustdesk',
			status TEXT NOT NULL DEFAULT 'active',
			billing_phase TEXT NOT NULL DEFAULT 'included',
			started_at TIMESTAMPTZ NOT NULL,
			ended_at TIMESTAMPTZ,
			raw_seconds INTEGER NOT NULL DEFAULT 0,
			billed_minutes INTEGER NOT NULL DEFAULT 0,
			included_minutes_used INTEGER NOT NULL DEFAULT 0,
			overage_minutes INTEGER NOT NULL DEFAULT 0,
			amount_included DOUBLE PRECISION NOT NULL DEFAULT 0,
			amount_overage DOUBLE PRECISION NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'PLN',
			clock_offset_ms_at_start BIGINT NOT NULL DEFAULT 0,
			clock_synced_at_start BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE TABLE billing_currencies (
			code TEXT PRIMARY KEY,
			symbol TEXT NOT NULL DEFAULT '',
			exchange_rate_to_base DOUBLE PRECISION NOT NULL DEFAULT 1
		)`,
		`CREATE TABLE billing_period_totals (
			id BIGSERIAL PRIMARY KEY,
			contract_id TEXT NOT NULL,
			package_id TEXT NOT NULL DEFAULT '',
			period_ym TEXT NOT NULL,
			timezone TEXT NOT NULL DEFAULT 'UTC',
			included_minutes_used INTEGER NOT NULL DEFAULT 0,
			overage_minutes INTEGER NOT NULL DEFAULT 0,
			amount_overage DOUBLE PRECISION NOT NULL DEFAULT 0,
			included_limit_snapshot INTEGER NOT NULL DEFAULT 0,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			UNIQUE(contract_id, period_ym)
		)`,
	}
	// floatBillingRows are rows in EUR, JPY, a three-digit currency, a
	// code the ISO 4217 table lacks, a code in lower case and a contract
	// overage rate that is NULL (the package's). $n placeholders work on
	// both databases.
	floatBillingRows = []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-eur", 12.345, "EUR"}},
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-jpy", 1500.5, "JPY"}},
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-bhd", 1.0005, "BHD"}},
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-pln", 2.5, "PLN"}},
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-bad", 2.675, "Zloty"}},
		{`INSERT INTO billing_packages (id, name, overage_rate, currency) VALUES ($1, $1, $2, $3)`, []any{"p-low", 0.105, "usd"}},
		{`INSERT INTO billing_contracts (id, target_key, package_id, overage_rate, hourly_rate, currency) VALUES ($1, $1, $2, $3, $4, $5)`, []any{"c-eur", "p-eur", nil, 19.99, "EUR"}},
		{`INSERT INTO billing_contracts (id, target_key, package_id, overage_rate, hourly_rate, currency) VALUES ($1, $1, $2, $3, $4, $5)`, []any{"c-jpy", "p-jpy", 2.5, 0.5, "JPY"}},
		{`INSERT INTO billing_contracts (id, target_key, package_id, overage_rate, hourly_rate, currency) VALUES ($1, $1, $2, $3, $4, $5)`, []any{"c-bhd", "p-bhd", 0.0125, 0.333, "BHD"}},
		// A contract in another currency than its package bills in the package's
		{`INSERT INTO billing_contracts (id, target_key, package_id, overage_rate, hourly_rate, currency) VALUES ($1, $1, $2, $3, $4, $5)`, []any{"c-mix", "p-eur", 1.005, 1.004, "PLN"}},
		{`INSERT INTO billing_sessions (id, org_id, device_id, started_at, amount_included, amount_overage, currency) VALUES ($1, 'o', 'd', '2026-03-01 10:00:00', $2, $3, $4)`, []any{"s-eur", 1.005, 2.675, "EUR"}},
		{`INSERT INTO billing_sessions (id, org_id, device_id, started_at, amount_included, amount_overage, currency) VALUES ($1, 'o', 'd', '2026-03-01 10:00:00', $2, $3, $4)`, []any{"s-jpy", 50.5, -49.5, "JPY"}},
		{`INSERT INTO billing_sessions (id, org_id, device_id, started_at, amount_included, amount_overage, currency) VALUES ($1, 'o', 'd', '2026-03-01 10:00:00', $2, $3, $4)`, []any{"s-bhd", 0.0005, 12.3456, "BHD"}},
		{`INSERT INTO billing_sessions (id, org_id, device_id, started_at, amount_included, amount_overage, currency) VALUES ($1, 'o', 'd', '2026-03-01 10:00:00', $2, $3, $4)`, []any{"s-bad", 3.333, 0, "€"}},
		{`INSERT INTO billing_currencies (code, exchange_rate_to_base) VALUES ($1, $2)`, []any{"USD", 0.92}},
		{`INSERT INTO billing_period_totals (contract_id, package_id, period_ym, amount_overage) VALUES ($1, $2, $3, $4)`, []any{"c-jpy", "p-jpy", "2026-03", 101.5}},
		{`INSERT INTO billing_period_totals (contract_id, package_id, period_ym, amount_overage) VALUES ($1, $2, $3, $4)`, []any{"c-bhd", "", "2026-03", 0.0125}},
		{`INSERT INTO billing_period_totals (contract_id, package_id, period_ym, amount_overage) VALUES ($1, $2, $3, $4)`, []any{"c-gone", "", "2026-03", 3.335}},
	}
)

// TestBillingMoneyMovesToMinorUnits: a database with float amounts comes
// out of Migrate with integer minor units, each rounded half away from
// zero to its currency's digits, an unknown currency taking the server
// default (EUR), a NULL overage rate staying NULL, the exchange rates
// gone, and the same table definitions a new database gets. A second
// Migrate changes nothing.
func TestBillingMoneyMovesToMinorUnits(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		old, err := OpenSQLite(filepath.Join(t.TempDir(), "old.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { old.Close() })
		for _, stmt := range sqliteFloatBilling {
			mustExecSQLite(t, old.db, stmt)
		}
		for _, r := range floatBillingRows {
			mustExecSQLite(t, old.db, r.sql, r.args...)
		}
		if err := old.Migrate(); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		checkMinorUnits(t, old)
		if err := old.Migrate(); err != nil {
			t.Fatalf("second Migrate: %v", err)
		}
		checkMinorUnits(t, old)
		fresh := newTestDB(t)
		if got, want := sqliteBillingShape(t, old.db), sqliteBillingShape(t, fresh.db); !reflect.DeepEqual(got, want) {
			t.Errorf("the migrated billing tables differ from new ones:\n%v\nwant\n%v", got, want)
		}
		var fk int
		if err := old.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
			t.Errorf("foreign key check: %d rows, %v", fk, err)
		}
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := pgTestDSN(t, pgFreshDatabase(t), nil)
		old, err := OpenPostgres(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { old.Close() })
		ctx := context.Background()
		for _, stmt := range pgFloatBilling {
			if _, err := old.pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		for _, r := range floatBillingRows {
			if _, err := old.pool.Exec(ctx, r.sql, r.args...); err != nil {
				t.Fatalf("%s: %v", r.sql, err)
			}
		}
		if err := old.Migrate(); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		checkMinorUnits(t, old)
		if err := old.Migrate(); err != nil {
			t.Fatalf("second Migrate: %v", err)
		}
		checkMinorUnits(t, old)
		fresh := openTestPostgres(t, pgTestDSN(t, pgFreshDatabase(t), nil))
		if got, want := pgBillingShape(t, old), pgBillingShape(t, fresh); !reflect.DeepEqual(got, want) {
			t.Errorf("the migrated billing tables differ from new ones:\n%v\nwant\n%v", got, want)
		}
	})
}

func mustExecSQLite(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func checkMinorUnits(t *testing.T, store Database) {
	t.Helper()
	for id, want := range map[string]struct {
		rate     int64
		currency string
	}{
		"p-eur": {1235, "EUR"}, // 12.345
		"p-jpy": {1501, "JPY"}, // 1500.5
		"p-bhd": {1001, "BHD"}, // 1.0005
		"p-pln": {250, "PLN"},
		"p-bad": {268, "EUR"}, // Zloty is no code: the default, 2.675 in cents
		"p-low": {11, "USD"},  // 0.105
	} {
		p, err := store.GetBillingPackage(id)
		if err != nil || p == nil {
			t.Fatalf("package %s: %v", id, err)
		}
		if p.OverageRateMinor != want.rate || p.Currency != want.currency {
			t.Errorf("package %s: %d %s, want %d %s", id, p.OverageRateMinor, p.Currency, want.rate, want.currency)
		}
	}
	for id, want := range map[string]struct {
		hourly   int64
		overage  *int64
		currency string
	}{
		"c-eur": {1999, nil, "EUR"},
		"c-jpy": {1, new(int64(3)), "JPY"},     // 0.5 and 2.5 yen
		"c-bhd": {333, new(int64(13)), "BHD"},  // 0.333 and 0.0125
		"c-mix": {100, new(int64(101)), "EUR"}, // 1.004 and 1.005 in the package's EUR
	} {
		c, err := store.GetBillingContract(id)
		if err != nil || c == nil {
			t.Fatalf("contract %s: %v", id, err)
		}
		if c.HourlyRateMinor != want.hourly || !reflect.DeepEqual(c.OverageRateMinor, want.overage) || c.Currency != want.currency {
			t.Errorf("contract %s: %d %v %s, want %d %v %s", id, c.HourlyRateMinor, c.OverageRateMinor, c.Currency, want.hourly, want.overage, want.currency)
		}
	}
	for id, want := range map[string]struct {
		included, overage int64
		currency          string
	}{
		"s-eur": {101, 268, "EUR"},
		"s-jpy": {51, -50, "JPY"},
		"s-bhd": {1, 12346, "BHD"},
		"s-bad": {333, 0, "EUR"},
	} {
		s, err := store.GetBillingSession(id)
		if err != nil || s == nil {
			t.Fatalf("session %s: %v", id, err)
		}
		if s.AmountIncludedMinor != want.included || s.AmountOverageMinor != want.overage || s.Currency != want.currency {
			t.Errorf("session %s: %d %d %s, want %d %d %s", id, s.AmountIncludedMinor, s.AmountOverageMinor, s.Currency, want.included, want.overage, want.currency)
		}
	}
	for contract, want := range map[string]struct {
		amount   int64
		currency string
	}{
		"c-jpy":  {102, "JPY"}, // its package's
		"c-bhd":  {13, "BHD"},  // its contract's package's
		"c-gone": {334, "EUR"}, // no contract: the default
	} {
		pt, err := store.GetBillingPeriodTotal(contract, "2026-03")
		if err != nil || pt == nil {
			t.Fatalf("period total of %s: %v", contract, err)
		}
		if pt.AmountOverageMinor != want.amount || pt.Currency != want.currency {
			t.Errorf("period total of %s: %d %s, want %d %s", contract, pt.AmountOverageMinor, pt.Currency, want.amount, want.currency)
		}
	}
}

var billingTableNames = []string{"billing_packages", "billing_contracts", "billing_sessions", "billing_period_totals", "billing_currencies"}

// sqliteBillingShape is the stored definition of the billing tables and
// their indexes.
func sqliteBillingShape(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT type || ' ' || name || ': ' || COALESCE(sql, '') FROM sqlite_master
		WHERE tbl_name IN ('` + strings.Join(billingTableNames, "','") + `') ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// pgBillingShape is the columns of the billing tables in their order,
// with type, nullability and default.
func pgBillingShape(t *testing.T, pg *PostgresDB) []string {
	t.Helper()
	rows, err := pg.pool.Query(context.Background(), `SELECT c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
			|| ' ' || a.attnotnull::text || ' ' || COALESCE(pg_get_expr(d.adbin, d.adrelid), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		WHERE n.nspname = current_schema() AND c.relkind = 'r' AND c.relname = ANY($1)
		ORDER BY c.relname, a.attnum`, billingTableNames)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}
