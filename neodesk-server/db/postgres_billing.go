package db

import (
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/money"
)

type pgScanner interface {
	Scan(dest ...any) error
}

func scanBillingSessionPG(row pgScanner) (*BillingSession, error) {
	var sess BillingSession
	var endedAt *time.Time
	err := row.Scan(
		&sess.ID, &sess.OrgID, &sess.ContractID, &sess.OperatorID, &sess.OperatorName,
		&sess.DeviceID, &sess.DeviceName, &sess.RelayUUID, &sess.Transport, &sess.Status,
		&sess.BillingPhase, &sess.StartedAt, &endedAt, &sess.RawSeconds, &sess.BilledMinutes,
		&sess.IncludedMinutesUsed, &sess.OverageMinutes, &sess.AmountIncludedMinor, &sess.AmountOverageMinor,
		&sess.Currency, &sess.ClockOffsetMSAtStart, &sess.ClockSyncedAtStart, &sess.CreatedAt, &sess.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	sess.EndedAt = httpx.TimePtr(endedAt)
	return &sess, nil
}

func (pg *PostgresDB) CreateBillingPackage(p *BillingPackage) error {
	if p.RoundingMinutes <= 0 {
		p.RoundingMinutes = money.DefaultRoundingMinutes
	}
	err := pg.pool.QueryRow(pg.ctx,
		`INSERT INTO billing_packages (id, name, description, included_minutes, rounding_minutes, overage_rate_minor, currency, rules, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW(), NOW()) RETURNING created_at, updated_at`,
		p.ID, p.Name, p.Description, p.IncludedMinutes, p.RoundingMinutes, p.OverageRateMinor, p.Currency, encodeRuleOverrides(p.Rules),
	).Scan(&p.CreatedAt, &p.UpdatedAt)
	return err
}

func (pg *PostgresDB) GetBillingPackage(id string) (*BillingPackage, error) {
	var p BillingPackage
	var rules string
	err := pg.pool.QueryRow(pg.ctx,
		`SELECT id, name, description, included_minutes, rounding_minutes, overage_rate_minor, currency, COALESCE(rules, ''), created_at, updated_at
		 FROM billing_packages WHERE id = $1`, id,
	).Scan(&p.ID, &p.Name, &p.Description, &p.IncludedMinutes, &p.RoundingMinutes, &p.OverageRateMinor, &p.Currency, &rules, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	p.Rules = decodeRuleOverrides(rules)
	return &p, nil
}

func (pg *PostgresDB) ListBillingPackages() ([]*BillingPackage, error) {
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT id, name, description, included_minutes, rounding_minutes, overage_rate_minor, currency, COALESCE(rules, ''), created_at, updated_at
		 FROM billing_packages ORDER BY name`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*BillingPackage
	for rows.Next() {
		var p BillingPackage
		var rules string
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.IncludedMinutes, &p.RoundingMinutes, &p.OverageRateMinor, &p.Currency, &rules, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Rules = decodeRuleOverrides(rules)
		out = append(out, &p)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) UpdateBillingPackage(p *BillingPackage) error {
	if p.RoundingMinutes <= 0 {
		p.RoundingMinutes = money.DefaultRoundingMinutes
	}
	_, err := pg.pool.Exec(pg.ctx,
		`UPDATE billing_packages SET name = $1, description = $2, included_minutes = $3, rounding_minutes = $4, overage_rate_minor = $5, currency = $6, rules = $7, updated_at = NOW()
		 WHERE id = $8`,
		p.Name, p.Description, p.IncludedMinutes, p.RoundingMinutes, p.OverageRateMinor, p.Currency, encodeRuleOverrides(p.Rules), p.ID,
	)
	return err
}

func (pg *PostgresDB) DeleteBillingPackage(id string) error {
	_, err := pg.pool.Exec(pg.ctx, `DELETE FROM billing_packages WHERE id = $1`, id)
	return err
}

func (pg *PostgresDB) CreateBillingContract(c *BillingContract) error {
	err := pg.pool.QueryRow(pg.ctx,
		`INSERT INTO billing_contracts (id, target_type, target_key, package_id, status, remaining_minutes, overage_rate_minor, hourly_rate_minor, valid_from, valid_until, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW(), NOW()) RETURNING created_at, updated_at`,
		c.ID, c.TargetType, c.TargetKey, c.PackageID, c.Status, c.RemainingMinutes, c.OverageRateMinor, c.HourlyRateMinor,
		c.ValidFrom, c.ValidUntil,
	).Scan(&c.CreatedAt, &c.UpdatedAt)
	return err
}

func (pg *PostgresDB) CreateBillingOrgContract(c *BillingOrgContract) error {
	return pg.CreateBillingContract(c)
}

func (pg *PostgresDB) GetBillingContract(id string) (*BillingContract, error) {
	c, err := pg.queryBillingContract(`WHERE c.id = $1`, id)
	if err != nil && strings.Contains(err.Error(), "no rows") {
		return nil, nil
	}
	return c, err
}

func (pg *PostgresDB) GetBillingOrgContract(id string) (*BillingOrgContract, error) {
	return pg.GetBillingContract(id)
}

func (pg *PostgresDB) GetActiveBillingContract(targetType, targetKey string) (*BillingContract, error) {
	c, err := pg.queryBillingContract(
		`WHERE c.target_type = $1 AND c.target_key = $2 AND c.status IN ('active', 'suspended') ORDER BY c.updated_at DESC LIMIT 1`,
		targetType, targetKey,
	)
	if err != nil && strings.Contains(err.Error(), "no rows") {
		return nil, nil
	}
	return c, err
}

func (pg *PostgresDB) GetActiveBillingOrgContract(orgID string) (*BillingOrgContract, error) {
	return pg.GetActiveBillingContract(BillingTargetOrg, orgID)
}

const pgBillingContractTargetNameSQL = `
	COALESCE(
		CASE c.target_type
			WHEN 'org' THEN (SELECT name FROM organizations WHERE id = c.target_key LIMIT 1)
			WHEN 'device' THEN (SELECT COALESCE(NULLIF(display_name, ''), hostname, c.target_key) FROM peers WHERE id = c.target_key LIMIT 1)
			WHEN 'device_group' THEN (SELECT name FROM device_groups WHERE guid = c.target_key LIMIT 1)
			WHEN 'folder' THEN (SELECT name FROM folders WHERE id::text = c.target_key LIMIT 1)
			ELSE c.target_key
		END, c.target_key)`

func (pg *PostgresDB) queryBillingContract(where string, args ...any) (*BillingContract, error) {
	query := `SELECT c.id, c.target_type, c.target_key, c.package_id, c.status, c.remaining_minutes, c.overage_rate_minor,
		c.hourly_rate_minor, COALESCE(p.currency, ''), c.valid_from, c.valid_until, c.created_at, c.updated_at,
		COALESCE(c.current_period_ym, ''), COALESCE(p.name, ''), ` + pgBillingContractTargetNameSQL + `
		FROM billing_contracts c
		LEFT JOIN billing_packages p ON p.id = c.package_id ` + where

	var c BillingContract
	var overage *int64
	var validFrom, validUntil *time.Time
	err := pg.pool.QueryRow(pg.ctx, query, args...).Scan(
		&c.ID, &c.TargetType, &c.TargetKey, &c.PackageID, &c.Status, &c.RemainingMinutes, &overage,
		&c.HourlyRateMinor, &c.Currency, &validFrom, &validUntil, &c.CreatedAt, &c.UpdatedAt,
		&c.CurrentPeriodYM, &c.PackageName, &c.TargetName,
	)
	if err != nil {
		return nil, err
	}
	c.OverageRateMinor = overage
	c.ValidFrom = httpx.TimePtr(validFrom)
	c.ValidUntil = httpx.TimePtr(validUntil)
	c.FillLegacyOrgFields()
	return &c, nil
}

func (pg *PostgresDB) ListBillingContracts(filter BillingContractFilter) ([]*BillingContract, error) {
	var (
		conds []string
		args  []any
	)
	idx := 1
	if filter.TargetType != "" && filter.TargetKey != "" {
		conds = append(conds, "c.target_type = $"+itoa(idx))
		args = append(args, filter.TargetType)
		idx++
		conds = append(conds, "c.target_key = $"+itoa(idx))
		args = append(args, filter.TargetKey)
		idx++
	} else if filter.OrgID != "" {
		conds = append(conds, "c.target_type = $"+itoa(idx))
		args = append(args, BillingTargetOrg)
		idx++
		conds = append(conds, "c.target_key = $"+itoa(idx))
		args = append(args, filter.OrgID)
		idx++
	} else if filter.TargetType != "" {
		conds = append(conds, "c.target_type = $"+itoa(idx))
		args = append(args, filter.TargetType)
		idx++
	}
	if filter.Status != "" {
		conds = append(conds, "c.status = $"+itoa(idx))
		args = append(args, filter.Status)
		idx++
	}

	query := `SELECT c.id, c.target_type, c.target_key, c.package_id, c.status, c.remaining_minutes, c.overage_rate_minor,
		c.hourly_rate_minor, COALESCE(p.currency, ''), c.valid_from, c.valid_until, c.created_at, c.updated_at,
		COALESCE(c.current_period_ym, ''), COALESCE(p.name, ''), ` + pgBillingContractTargetNameSQL + `
		FROM billing_contracts c
		LEFT JOIN billing_packages p ON p.id = c.package_id`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY c.updated_at DESC"

	rows, err := pg.pool.Query(pg.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*BillingContract
	for rows.Next() {
		var c BillingContract
		var overage *int64
		var validFrom, validUntil *time.Time
		if err := rows.Scan(
			&c.ID, &c.TargetType, &c.TargetKey, &c.PackageID, &c.Status, &c.RemainingMinutes, &overage,
			&c.HourlyRateMinor, &c.Currency, &validFrom, &validUntil, &c.CreatedAt, &c.UpdatedAt,
			&c.CurrentPeriodYM, &c.PackageName, &c.TargetName,
		); err != nil {
			return nil, err
		}
		c.OverageRateMinor = overage
		c.ValidFrom = httpx.TimePtr(validFrom)
		c.ValidUntil = httpx.TimePtr(validUntil)
		c.FillLegacyOrgFields()
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) ListBillingOrgContracts(filter BillingContractFilter) ([]*BillingOrgContract, error) {
	return pg.ListBillingContracts(filter)
}

func (pg *PostgresDB) UpdateBillingContract(c *BillingContract) error {
	_, err := pg.pool.Exec(pg.ctx,
		`UPDATE billing_contracts SET status = $1, remaining_minutes = $2, overage_rate_minor = $3, hourly_rate_minor = $4,
		 valid_from = $5, valid_until = $6, current_period_ym = $7, updated_at = NOW() WHERE id = $8`,
		c.Status, c.RemainingMinutes, c.OverageRateMinor, c.HourlyRateMinor,
		c.ValidFrom, c.ValidUntil, c.CurrentPeriodYM, c.ID,
	)
	return err
}

func (pg *PostgresDB) UpdateBillingOrgContract(c *BillingOrgContract) error {
	return pg.UpdateBillingContract(c)
}

func (pg *PostgresDB) DeleteBillingContract(id string) error {
	_, err := pg.pool.Exec(pg.ctx, `DELETE FROM billing_contracts WHERE id = $1`, id)
	return err
}

func (pg *PostgresDB) CountBillingContractsByPackage(packageID string) (int, error) {
	var n int
	err := pg.pool.QueryRow(pg.ctx, `SELECT COUNT(*) FROM billing_contracts WHERE package_id = $1`, packageID).Scan(&n)
	return n, err
}

func (pg *PostgresDB) CountBillingContractsExpiringWithin(days int) (int, error) {
	if days <= 0 {
		days = 30
	}
	var n int
	err := pg.pool.QueryRow(pg.ctx,
		`SELECT COUNT(*) FROM billing_contracts
		 WHERE status = 'active' AND valid_until IS NOT NULL
		 AND valid_until <= NOW() + ($1 * INTERVAL '1 day')`,
		days,
	).Scan(&n)
	return n, err
}

func (pg *PostgresDB) CreateBillingSession(sess *BillingSession) error {
	_, err := pg.pool.Exec(pg.ctx,
		`INSERT INTO billing_sessions (`+billingSessionCols+`)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, NOW(), NOW())`,
		sess.ID, sess.OrgID, sess.ContractID, sess.OperatorID, sess.OperatorName,
		sess.DeviceID, sess.DeviceName, sess.RelayUUID, sess.Transport, sess.Status,
		sess.BillingPhase, sess.StartedAt, sess.EndedAt,
		sess.RawSeconds, sess.BilledMinutes, sess.IncludedMinutesUsed, sess.OverageMinutes,
		sess.AmountIncludedMinor, sess.AmountOverageMinor, sess.Currency, sess.ClockOffsetMSAtStart, sess.ClockSyncedAtStart,
	)
	return err
}

func (pg *PostgresDB) GetBillingSession(id string) (*BillingSession, error) {
	row := pg.pool.QueryRow(pg.ctx, `SELECT `+billingSessionCols+` FROM billing_sessions WHERE id = $1`, id)
	return scanBillingSessionPG(row)
}

func (pg *PostgresDB) GetBillingSessionByRelayUUID(relayUUID string) (*BillingSession, error) {
	row := pg.pool.QueryRow(pg.ctx,
		`SELECT `+billingSessionCols+` FROM billing_sessions WHERE relay_uuid = $1 ORDER BY started_at DESC LIMIT 1`,
		relayUUID,
	)
	return scanBillingSessionPG(row)
}

func (pg *PostgresDB) UpdateBillingSession(sess *BillingSession) error {
	_, err := pg.pool.Exec(pg.ctx,
		`UPDATE billing_sessions SET status = $1, billing_phase = $2, ended_at = $3, raw_seconds = $4, billed_minutes = $5,
		 included_minutes_used = $6, overage_minutes = $7, amount_included_minor = $8, amount_overage_minor = $9, updated_at = NOW()
		 WHERE id = $10`,
		sess.Status, sess.BillingPhase, sess.EndedAt, sess.RawSeconds, sess.BilledMinutes,
		sess.IncludedMinutesUsed, sess.OverageMinutes, sess.AmountIncludedMinor, sess.AmountOverageMinor, sess.ID,
	)
	return err
}

func (pg *PostgresDB) KeepBillingSessions(ids []string, at time.Time) error {
	_, err := pg.pool.Exec(pg.ctx, `UPDATE billing_sessions SET updated_at = $1 WHERE ended_at IS NULL AND id = ANY($2)`, at, ids)
	return err
}

func (pg *PostgresDB) TakeLostBillingSession(before, now time.Time) (*BillingSession, error) {
	sess, err := scanBillingSessionPG(pg.pool.QueryRow(pg.ctx,
		`UPDATE billing_sessions SET ended_at = COALESCE(ended_at, updated_at), updated_at = $2
		 WHERE id = (SELECT id FROM billing_sessions WHERE status = 'active' AND updated_at < $1
		 	ORDER BY updated_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		 RETURNING `+billingSessionCols, before, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return sess, err
}

func (pg *PostgresDB) ListBillingSessions(filter BillingSessionFilter) ([]*BillingSession, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	var (
		conds []string
		args  []any
	)
	idx := 1
	if filter.OrgID != "" {
		conds = append(conds, "org_id = $"+itoa(idx))
		args = append(args, filter.OrgID)
		idx++
	}
	if filter.Status != "" {
		conds = append(conds, "status = $"+itoa(idx))
		args = append(args, filter.Status)
		idx++
	}
	if filter.DeviceID != "" {
		conds = append(conds, "device_id = $"+itoa(idx))
		args = append(args, filter.DeviceID)
		idx++
	}
	if filter.DeviceIDs != nil {
		conds = append(conds, "device_id = ANY($"+itoa(idx)+")")
		args = append(args, filter.DeviceIDs)
		idx++
	}

	query := `SELECT ` + billingSessionCols + ` FROM billing_sessions`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY started_at DESC LIMIT $" + itoa(idx) + " OFFSET $" + itoa(idx+1)
	args = append(args, limit, offset)

	rows, err := pg.pool.Query(pg.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*BillingSession
	for rows.Next() {
		sess, err := scanBillingSessionPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) InsertBillingLedgerEntry(e *BillingSessionLedger) error {
	_, err := pg.pool.Exec(pg.ctx,
		`INSERT INTO billing_session_ledger (session_id, event_type, details, created_at) VALUES ($1, $2, $3, NOW())`,
		e.SessionID, e.EventType, e.Details,
	)
	return err
}

func (pg *PostgresDB) ListBillingLedger(sessionID string) ([]*BillingSessionLedger, error) {
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT id, session_id, event_type, details, created_at FROM billing_session_ledger WHERE session_id = $1 ORDER BY id`,
		sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*BillingSessionLedger
	for rows.Next() {
		var e BillingSessionLedger
		if err := rows.Scan(&e.ID, &e.SessionID, &e.EventType, &e.Details, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &e)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) CreateBillingWorkReport(r *BillingWorkReport) error {
	err := pg.pool.QueryRow(pg.ctx,
		`INSERT INTO billing_work_reports (session_id, operator_id, summary, category, ticket_ref, created_at)
		 VALUES ($1, $2, $3, $4, $5, NOW()) RETURNING id`,
		r.SessionID, r.OperatorID, r.Summary, r.Category, r.TicketRef,
	).Scan(&r.ID)
	return err
}

func (pg *PostgresDB) GetBillingWorkReportBySession(sessionID string) (*BillingWorkReport, error) {
	var r BillingWorkReport
	err := pg.pool.QueryRow(pg.ctx,
		`SELECT id, session_id, operator_id, summary, category, ticket_ref, created_at FROM billing_work_reports WHERE session_id = $1`,
		sessionID,
	).Scan(&r.ID, &r.SessionID, &r.OperatorID, &r.Summary, &r.Category, &r.TicketRef, &r.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (pg *PostgresDB) ListBillingWorkReports(filter BillingReportFilter) ([]*BillingWorkReport, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	query := `SELECT w.id, w.session_id, w.operator_id, w.summary, w.category, w.ticket_ref, w.created_at
		FROM billing_work_reports w`
	var conds []string
	var args []any
	if filter.OrgID != "" {
		args = append(args, filter.OrgID)
		conds = append(conds, "s.org_id = $"+itoa(len(args)))
	}
	if filter.DeviceIDs != nil {
		args = append(args, filter.DeviceIDs)
		conds = append(conds, "s.device_id = ANY($"+itoa(len(args))+")")
	}
	if len(conds) > 0 {
		query += ` INNER JOIN billing_sessions s ON s.id = w.session_id WHERE ` + strings.Join(conds, " AND ")
	}
	args = append(args, limit, max(filter.Offset, 0))
	query += ` ORDER BY w.id DESC LIMIT $` + itoa(len(args)-1) + ` OFFSET $` + itoa(len(args))

	rows, err := pg.pool.Query(pg.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*BillingWorkReport
	for rows.Next() {
		var r BillingWorkReport
		if err := rows.Scan(&r.ID, &r.SessionID, &r.OperatorID, &r.Summary, &r.Category, &r.TicketRef, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) UpsertBillingPeriodTotal(t *BillingPeriodTotal) error {
	_, err := pg.pool.Exec(pg.ctx,
		`INSERT INTO billing_period_totals (contract_id, package_id, period_ym, timezone, included_minutes_used, overage_minutes, amount_overage_minor, currency, included_limit_snapshot, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW())
		 ON CONFLICT (contract_id, period_ym) DO UPDATE SET
		   package_id = EXCLUDED.package_id,
		   timezone = EXCLUDED.timezone,
		   included_minutes_used = EXCLUDED.included_minutes_used,
		   overage_minutes = EXCLUDED.overage_minutes,
		   amount_overage_minor = EXCLUDED.amount_overage_minor,
		   currency = EXCLUDED.currency,
		   included_limit_snapshot = CASE WHEN EXCLUDED.included_limit_snapshot > 0 THEN EXCLUDED.included_limit_snapshot ELSE billing_period_totals.included_limit_snapshot END,
		   updated_at = NOW()`,
		t.ContractID, t.PackageID, t.PeriodYM, t.Timezone, t.IncludedMinutesUsed, t.OverageMinutes, t.AmountOverageMinor, t.Currency, t.IncludedLimitSnapshot,
	)
	return err
}

const postgresAddBillingPeriodUsage = `INSERT INTO billing_period_totals (contract_id, package_id, period_ym, timezone, currency, included_minutes_used, overage_minutes, amount_overage_minor, included_limit_snapshot, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW())
		 ON CONFLICT (contract_id, period_ym) DO UPDATE SET
		   package_id = EXCLUDED.package_id,
		   timezone = EXCLUDED.timezone,
		   included_minutes_used = billing_period_totals.included_minutes_used + EXCLUDED.included_minutes_used,
		   overage_minutes = billing_period_totals.overage_minutes + EXCLUDED.overage_minutes,
		   amount_overage_minor = billing_period_totals.amount_overage_minor + EXCLUDED.amount_overage_minor,
		   updated_at = NOW()`

func (pg *PostgresDB) AddBillingPeriodUsage(contractID, packageID, periodYM, timezone, currency string, includedUsed, overageMin int, amountOverageMinor int64, limitSnapshot int) error {
	_, err := pg.pool.Exec(pg.ctx, postgresAddBillingPeriodUsage,
		contractID, packageID, periodYM, timezone, currency, includedUsed, overageMin, amountOverageMinor, limitSnapshot,
	)
	return err
}

func (pg *PostgresDB) RollBillingPeriod(contractID, from, to, timezone string, included int) (bool, error) {
	rolled := false
	err := pgx.BeginFunc(pg.ctx, pg.pool, func(tx pgx.Tx) error {
		var left int
		var packageID string
		err := tx.QueryRow(pg.ctx, `SELECT remaining_minutes, package_id FROM billing_contracts WHERE id = $1 AND COALESCE(current_period_ym, '') = $2 FOR UPDATE`,
			contractID, from).Scan(&left, &packageID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if from != "" {
			used, limit := monthWithoutTotal(left, included)
			if _, err := tx.Exec(pg.ctx, `INSERT INTO billing_period_totals (contract_id, package_id, period_ym, timezone, currency, included_minutes_used, included_limit_snapshot, updated_at)
				VALUES ($1, $2, $3, $4, COALESCE((SELECT currency FROM billing_packages WHERE id = $2), 'EUR'), $5, $6, NOW())
				ON CONFLICT (contract_id, period_ym) DO UPDATE SET
				  included_limit_snapshot = billing_period_totals.included_minutes_used + $7, updated_at = NOW()`,
				contractID, packageID, from, timezone, used, limit, max(left, 0)); err != nil {
				return err
			}
		}
		_, err = tx.Exec(pg.ctx, `UPDATE billing_contracts SET current_period_ym = $1, remaining_minutes = $2, updated_at = NOW() WHERE id = $3`,
			to, included, contractID)
		rolled = err == nil
		return err
	})
	return rolled && err == nil, err
}

func (pg *PostgresDB) TakeBillingIncluded(use BillingIncludedUse) (int, error) {
	got := 0
	err := pgx.BeginFunc(pg.ctx, pg.pool, func(tx pgx.Tx) error {
		// The contract's row: the uses of one contract go one at a time
		var period string
		var left int
		if err := tx.QueryRow(pg.ctx, `SELECT COALESCE(current_period_ym, ''), remaining_minutes FROM billing_contracts WHERE id = $1 FOR UPDATE`,
			use.ContractID).Scan(&period, &left); err != nil {
			return err
		}
		if period == use.PeriodYM {
			if _, err := tx.Exec(pg.ctx, `UPDATE billing_contracts SET remaining_minutes = remaining_minutes - $1, updated_at = NOW() WHERE id = $2`,
				use.got(left), use.ContractID); err != nil {
				return err
			}
		} else {
			left = use.Limit
			err := tx.QueryRow(pg.ctx, `SELECT included_limit_snapshot - included_minutes_used
				FROM billing_period_totals WHERE contract_id = $1 AND period_ym = $2`, use.ContractID, use.PeriodYM).Scan(&left)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		got = use.got(left)
		_, err := tx.Exec(pg.ctx, postgresAddBillingPeriodUsage, use.ContractID, use.PackageID, use.PeriodYM, use.Timezone, use.Currency, got, 0, 0, use.Limit)
		return err
	})
	if err != nil {
		return 0, err
	}
	return got, nil
}

func (pg *PostgresDB) GetBillingPeriodTotal(contractID, periodYM string) (*BillingPeriodTotal, error) {
	var t BillingPeriodTotal
	err := pg.pool.QueryRow(pg.ctx,
		`SELECT id, contract_id, package_id, period_ym, timezone, included_minutes_used, overage_minutes, amount_overage_minor, currency, included_limit_snapshot, updated_at
		 FROM billing_period_totals WHERE contract_id = $1 AND period_ym = $2`, contractID, periodYM,
	).Scan(&t.ID, &t.ContractID, &t.PackageID, &t.PeriodYM, &t.Timezone, &t.IncludedMinutesUsed, &t.OverageMinutes, &t.AmountOverageMinor, &t.Currency, &t.IncludedLimitSnapshot, &t.UpdatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

func (pg *PostgresDB) ListBillingPeriodTotalsByPackage(packageID string) ([]*BillingPeriodTotal, error) {
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT id, contract_id, package_id, period_ym, timezone, included_minutes_used, overage_minutes, amount_overage_minor, currency, included_limit_snapshot, updated_at
		 FROM billing_period_totals WHERE package_id = $1 ORDER BY period_ym DESC`, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBillingPeriodTotalsPG(rows)
}

func (pg *PostgresDB) ListBillingPeriodTotalsByContract(contractID string) ([]*BillingPeriodTotal, error) {
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT id, contract_id, package_id, period_ym, timezone, included_minutes_used, overage_minutes, amount_overage_minor, currency, included_limit_snapshot, updated_at
		 FROM billing_period_totals WHERE contract_id = $1 ORDER BY period_ym DESC`, contractID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBillingPeriodTotalsPG(rows)
}

func scanBillingPeriodTotalsPG(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]*BillingPeriodTotal, error) {
	var out []*BillingPeriodTotal
	for rows.Next() {
		var t BillingPeriodTotal
		if err := rows.Scan(&t.ID, &t.ContractID, &t.PackageID, &t.PeriodYM, &t.Timezone, &t.IncludedMinutesUsed, &t.OverageMinutes, &t.AmountOverageMinor, &t.Currency, &t.IncludedLimitSnapshot, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}
