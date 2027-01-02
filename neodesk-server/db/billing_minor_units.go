package db

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/neo-stk/neodesk/neodesk-server/money"
)

// The billing tables on SQLite. Amounts and rates are integer minor units
// of an ISO 4217 currency (package money): a package has the currency,
// its contracts and their sessions take it. The tables of a database from
// before minor units are rebuilt from these statements, so both end up
// with the same definition.
const (
	sqliteBillingPackages = `CREATE TABLE IF NOT EXISTS billing_packages (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT DEFAULT '',
			included_minutes INTEGER NOT NULL DEFAULT 0,
			rounding_minutes INTEGER NOT NULL DEFAULT 1,
			overage_rate_minor INTEGER NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'EUR',
			rules TEXT NOT NULL DEFAULT '',
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now'))
		)`
	sqliteBillingContracts = `CREATE TABLE IF NOT EXISTS billing_contracts (
			id TEXT PRIMARY KEY,
			target_type TEXT NOT NULL DEFAULT 'org',
			target_key TEXT NOT NULL,
			package_id TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'active',
			remaining_minutes INTEGER NOT NULL DEFAULT 0,
			overage_rate_minor INTEGER,
			hourly_rate_minor INTEGER NOT NULL DEFAULT 0,
			valid_from TEXT,
			valid_until TEXT,
			current_period_ym TEXT NOT NULL DEFAULT '',
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now')),
			UNIQUE(target_type, target_key),
			FOREIGN KEY (package_id) REFERENCES billing_packages(id)
		)`
	sqliteBillingSessions = `CREATE TABLE IF NOT EXISTS billing_sessions (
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
			amount_included_minor INTEGER NOT NULL DEFAULT 0,
			amount_overage_minor INTEGER NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'EUR',
			clock_offset_ms_at_start INTEGER NOT NULL DEFAULT 0,
			clock_synced_at_start INTEGER NOT NULL DEFAULT 1,
			created_at TEXT DEFAULT (datetime('now')),
			updated_at TEXT DEFAULT (datetime('now'))
		)`
	sqliteBillingPeriodTotals = `CREATE TABLE IF NOT EXISTS billing_period_totals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			contract_id TEXT NOT NULL,
			package_id TEXT NOT NULL DEFAULT '',
			period_ym TEXT NOT NULL,
			timezone TEXT NOT NULL DEFAULT 'UTC',
			included_minutes_used INTEGER NOT NULL DEFAULT 0,
			overage_minutes INTEGER NOT NULL DEFAULT 0,
			amount_overage_minor INTEGER NOT NULL DEFAULT 0,
			currency TEXT NOT NULL DEFAULT 'EUR',
			included_limit_snapshot INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT DEFAULT (datetime('now')),
			UNIQUE(contract_id, period_ym)
		)`
)

// sqliteBillingIndexes are the indexes of the billing tables a rebuild
// drops with the old table.
var sqliteBillingIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_billing_contracts_target ON billing_contracts(target_type, target_key)`,
	`CREATE INDEX IF NOT EXISTS idx_billing_contracts_status ON billing_contracts(status)`,
	`CREATE INDEX IF NOT EXISTS idx_billing_sessions_org ON billing_sessions(org_id, started_at)`,
	`CREATE INDEX IF NOT EXISTS idx_billing_sessions_relay ON billing_sessions(relay_uuid)`,
	`CREATE INDEX IF NOT EXISTS idx_billing_period_totals_pkg ON billing_period_totals(package_id, period_ym)`,
}

// billingFloatTable is a billing table of a database from before minor
// units: the column only the old table has, the statement that makes the
// new one, the columns both have, and the conversion of each row.
type billingFloatTable struct {
	name, oldColumn, create string
	keep                    []string
	// read selects the key, the floats and the currency of each row from
	// the old table (%s), write sets the minor units and the currency on
	// the new one.
	read, write string
	convert     func(row []any) []any
}

// billingFloatTables are the four tables with money in them, in the order
// the conversion needs: a package's currency before its contracts'.
var billingFloatTables = []billingFloatTable{
	{
		name: "billing_packages", oldColumn: "overage_rate", create: sqliteBillingPackages,
		keep:  []string{"id", "name", "description", "included_minutes", "rounding_minutes", "currency", "rules", "created_at", "updated_at"},
		read:  `SELECT id, overage_rate, currency FROM %s`,
		write: `UPDATE billing_packages SET overage_rate_minor = $1, currency = $2 WHERE id = $3`,
		convert: func(row []any) []any {
			cur := billingCurrency(row[2])
			return []any{minorOrZero(row[1], cur), cur, row[0]}
		},
	},
	{
		name: "billing_contracts", oldColumn: "hourly_rate", create: sqliteBillingContracts,
		keep: []string{"id", "target_type", "target_key", "package_id", "status", "remaining_minutes", "valid_from", "valid_until", "current_period_ym", "created_at", "updated_at"},
		// A contract's rates are in its package's currency
		read:  `SELECT c.id, c.overage_rate, c.hourly_rate, p.currency FROM %s c LEFT JOIN billing_packages p ON p.id = c.package_id`,
		write: `UPDATE billing_contracts SET overage_rate_minor = $1, hourly_rate_minor = $2 WHERE id = $3`,
		convert: func(row []any) []any {
			cur := billingCurrency(row[3])
			var overage any
			if v, ok := minorOf(row[1], cur); ok {
				overage = v
			}
			return []any{overage, minorOrZero(row[2], cur), row[0]}
		},
	},
	{
		name: "billing_sessions", oldColumn: "amount_overage", create: sqliteBillingSessions,
		keep: []string{"id", "org_id", "contract_id", "operator_id", "operator_name", "device_id", "device_name", "relay_uuid", "transport",
			"status", "billing_phase", "started_at", "ended_at", "raw_seconds", "billed_minutes", "included_minutes_used", "overage_minutes",
			"currency", "clock_offset_ms_at_start", "clock_synced_at_start", "created_at", "updated_at"},
		read:  `SELECT id, amount_included, amount_overage, currency FROM %s`,
		write: `UPDATE billing_sessions SET amount_included_minor = $1, amount_overage_minor = $2, currency = $3 WHERE id = $4`,
		convert: func(row []any) []any {
			cur := billingCurrency(row[3])
			return []any{minorOrZero(row[1], cur), minorOrZero(row[2], cur), cur, row[0]}
		},
	},
	{
		name: "billing_period_totals", oldColumn: "amount_overage", create: sqliteBillingPeriodTotals,
		keep: []string{"id", "contract_id", "package_id", "period_ym", "timezone", "included_minutes_used", "overage_minutes", "included_limit_snapshot", "updated_at"},
		// A month's total is in the currency of its package, or of its
		// contract's package
		read: `SELECT t.id, t.amount_overage, COALESCE(p.currency, cp.currency) FROM %s t
			LEFT JOIN billing_packages p ON p.id = t.package_id
			LEFT JOIN billing_contracts c ON c.id = t.contract_id
			LEFT JOIN billing_packages cp ON cp.id = c.package_id`,
		write: `UPDATE billing_period_totals SET amount_overage_minor = $1, currency = $2 WHERE id = $3`,
		convert: func(row []any) []any {
			cur := billingCurrency(row[2])
			return []any{minorOrZero(row[1], cur), cur, row[0]}
		},
	},
}

// billingCurrency is the currency of a row from before minor units: its
// code when the ISO 4217 table has it, else the server default.
func billingCurrency(v any) string {
	s, _ := v.(string)
	if b, ok := v.([]byte); ok {
		s = string(b)
	}
	if code, ok := money.Normalize(s); ok {
		return code
	}
	return money.DefaultCurrency
}

// minorOf is a float column's value in minor units of cur, rounded half
// away from zero; false for NULL.
func minorOf(v any, cur string) (int64, bool) {
	var f float64
	switch x := v.(type) {
	case nil:
		return 0, false
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int64:
		f = float64(x)
	case int32:
		f = float64(x)
	case int:
		f = float64(x)
	default:
		log.Printf("[db] billing: a money value of type %T reads as 0", v)
		return 0, true
	}
	m, err := money.FromFloat(f, cur)
	if err != nil {
		log.Printf("[db] billing: %v reads as 0", err)
		return 0, true
	}
	return m, true
}

func minorOrZero(v any, cur string) int64 {
	m, _ := minorOf(v, cur)
	return m
}

// migrateBillingMinorUnits rebuilds the billing tables of a database from
// before minor units: each old table is renamed, the new one made from
// the same statement a new database gets, the rows copied over with their
// amounts in minor units, and the old table dropped. Foreign keys are off
// on the connection meanwhile and renames leave the references of other
// tables alone, so the contracts keep pointing at billing_packages. It
// drops the table of exchange rates, which nothing used.
func (s *SQLiteDB) migrateBillingMinorUnits() error {
	if _, err := s.db.Exec(`DROP TABLE IF EXISTS billing_currencies`); err != nil {
		return fmt.Errorf("db: drop billing_currencies: %w", err)
	}
	var old []billingFloatTable
	for _, t := range billingFloatTables {
		if s.hasColumn(t.name, t.oldColumn) {
			old = append(old, t)
		}
	}
	if len(old) == 0 {
		return nil
	}
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("db: billing minor units: %w", err)
	}
	defer conn.Close()
	for _, pragma := range []string{`PRAGMA foreign_keys = OFF`, `PRAGMA legacy_alter_table = ON`} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("db: billing minor units: %w", err)
		}
	}
	defer func() {
		_, _ = conn.ExecContext(ctx, `PRAGMA legacy_alter_table = OFF`)
		_, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: billing minor units: %w", err)
	}
	defer tx.Rollback()
	for _, t := range old {
		log.Printf("[db] migrating %s to integer minor units", t.name)
		if err := rebuildSQLiteBillingTable(ctx, tx, t); err != nil {
			return fmt.Errorf("db: billing minor units (%s): %w", t.name, err)
		}
	}
	for _, stmt := range sqliteBillingIndexes {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("db: billing minor units: %w", err)
		}
	}
	return tx.Commit()
}

func rebuildSQLiteBillingTable(ctx context.Context, tx *sql.Tx, t billingFloatTable) error {
	float := t.name + "_float"
	cols := joinColumns(t.keep)
	for _, stmt := range []string{
		`ALTER TABLE ` + t.name + ` RENAME TO ` + float,
		t.create,
		`INSERT INTO ` + t.name + ` (` + cols + `) SELECT ` + cols + ` FROM ` + float,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(t.read, float))
	if err != nil {
		return err
	}
	var updates [][]any
	for rows.Next() {
		n, err := rows.Columns()
		if err != nil {
			rows.Close()
			return err
		}
		vals := make([]any, len(n))
		ptrs := make([]any, len(n))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			rows.Close()
			return err
		}
		updates = append(updates, t.convert(vals))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, args := range updates {
		if _, err := tx.ExecContext(ctx, t.write, args...); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DROP TABLE `+float)
	return err
}

func joinColumns(cols []string) string { return strings.Join(cols, ", ") }

// pgBillingDrops are the columns a PostgreSQL database from before minor
// units loses once its rows are converted.
var pgBillingDrops = map[string][]string{
	"billing_packages":      {"overage_rate"},
	"billing_contracts":     {"overage_rate", "hourly_rate", "currency"},
	"billing_sessions":      {"amount_included", "amount_overage"},
	"billing_period_totals": {"amount_overage"},
}

// migrateBillingMinorUnits converts the billing tables of a database from
// before minor units: the integer columns are there by now (the column
// migrations add them), so each row gets its amounts in minor units and
// the float columns go. It drops the table of exchange rates, which
// nothing used.
func (pg *PostgresDB) migrateBillingMinorUnits() error {
	ctx := pg.ctx
	if _, err := pg.pool.Exec(ctx, `DROP TABLE IF EXISTS billing_currencies`); err != nil {
		return fmt.Errorf("db: drop billing_currencies: %w", err)
	}
	var old []billingFloatTable
	for _, t := range billingFloatTables {
		var exists bool
		if err := pg.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2)`, t.name, t.oldColumn).Scan(&exists); err != nil {
			return fmt.Errorf("db: billing minor units: %w", err)
		}
		if exists {
			old = append(old, t)
		}
	}
	if len(old) == 0 {
		return nil
	}
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: billing minor units: %w", err)
	}
	defer tx.Rollback(ctx)
	for _, t := range old {
		log.Printf("[db] migrating %s to integer minor units", t.name)
		if err := convertPGBillingTable(ctx, tx, t); err != nil {
			return fmt.Errorf("db: billing minor units (%s): %w", t.name, err)
		}
	}
	return tx.Commit(ctx)
}

func convertPGBillingTable(ctx context.Context, tx pgx.Tx, t billingFloatTable) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(t.read, t.name))
	if err != nil {
		return err
	}
	var updates [][]any
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			rows.Close()
			return err
		}
		updates = append(updates, t.convert(vals))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, args := range updates {
		if _, err := tx.Exec(ctx, t.write, args...); err != nil {
			return err
		}
	}
	for _, col := range pgBillingDrops[t.name] {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+t.name+` DROP COLUMN IF EXISTS `+col); err != nil {
			return err
		}
	}
	if t.name == "billing_packages" || t.name == "billing_sessions" {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+t.name+` ALTER COLUMN currency SET DEFAULT 'EUR'`); err != nil {
			return err
		}
	}
	if t.name == "billing_packages" {
		if _, err := tx.Exec(ctx, `ALTER TABLE billing_packages ALTER COLUMN rounding_minutes SET DEFAULT 1`); err != nil {
			return err
		}
	}
	return nil
}
