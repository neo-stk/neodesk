package db

import "github.com/neo-stk/neodesk/neodesk-server/console/httpx"

// BillingPeriodTotal is an immutable monthly usage snapshot for a contract.
// Limit edits later must not rewrite historical rows — only current remaining_minutes.
type BillingPeriodTotal struct {
	ID                    int64      `json:"id,omitempty"`
	ContractID            string     `json:"contract_id"`
	PackageID             string     `json:"package_id"`
	PeriodYM              string     `json:"period_ym"` // YYYY-MM in billing timezone
	Timezone              string     `json:"timezone"`
	IncludedMinutesUsed   int        `json:"included_minutes_used"`
	OverageMinutes        int        `json:"overage_minutes"`
	AmountOverageMinor    int64      `json:"amount_overage_minor"`
	Currency              string     `json:"currency"`
	IncludedLimitSnapshot int        `json:"included_limit_snapshot"` // package/contract limit at period open
	UpdatedAt             httpx.Time `json:"updated_at"`
}
