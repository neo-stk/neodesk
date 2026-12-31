package db

import (
	"encoding/json"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Billing package / contract target types.
const (
	BillingTargetOrg         = "org"
	BillingTargetDeviceGroup = "device_group"
	BillingTargetFolder      = "folder"
	BillingTargetDevice      = "device"
)

// BillingPackage is a reusable support-hours template.
type BillingPackage struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	IncludedMinutes int    `json:"included_minutes"`
	RoundingMinutes int    `json:"rounding_minutes"` // per-package billable minute rounding
	// OverageRateMinor is the rate per hour, in minor units of Currency,
	// once the included minutes are used up.
	OverageRateMinor int64 `json:"overage_rate_minor"`
	// Currency is the ISO 4217 code of the package, its contracts and
	// their sessions.
	Currency string `json:"currency"`
	// Rules are the package's own billing rules; a rule left out takes the
	// server-wide value (nil: the package takes all of them).
	Rules     *BillingRuleOverrides `json:"rules,omitempty"`
	CreatedAt httpx.Time            `json:"created_at"`
	UpdatedAt httpx.Time            `json:"updated_at"`
}

// BillingRuleOverrides are the billing rules a package sets for itself.
// nil fields take the server-wide rule.
type BillingRuleOverrides struct {
	RequireWorkReport    *bool `json:"require_work_report,omitempty"`
	FreeSeconds          *int  `json:"free_seconds,omitempty"`
	MinimumMinutes       *int  `json:"minimum_minutes,omitempty"`
	CapMinutes           *int  `json:"cap_minutes,omitempty"`
	IdleExclude          *bool `json:"idle_exclude,omitempty"`
	IdleThresholdMinutes *int  `json:"idle_threshold_minutes,omitempty"`
	IdleBillThreshold    *bool `json:"idle_bill_threshold,omitempty"`
}

// Empty reports whether o sets no rule.
func (o *BillingRuleOverrides) Empty() bool {
	return o == nil || (o.RequireWorkReport == nil && o.FreeSeconds == nil && o.MinimumMinutes == nil &&
		o.CapMinutes == nil && o.IdleExclude == nil && o.IdleThresholdMinutes == nil && o.IdleBillThreshold == nil)
}

// encodeRuleOverrides is the rules column of a package: "" for none.
func encodeRuleOverrides(o *BillingRuleOverrides) string {
	if o.Empty() {
		return ""
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return ""
	}
	return string(raw)
}

// decodeRuleOverrides reads the rules column; nil for none or a value it
// cannot read.
func decodeRuleOverrides(s string) *BillingRuleOverrides {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var o BillingRuleOverrides
	if json.Unmarshal([]byte(s), &o) != nil || o.Empty() {
		return nil
	}
	return &o
}

// BillingContract links a billing package to an org, group, folder, or device.
type BillingContract struct {
	ID               string `json:"id"`
	TargetType       string `json:"target_type"`
	TargetKey        string `json:"target_key"`
	PackageID        string `json:"package_id"`
	Status           string `json:"status"` // active, suspended, expired
	RemainingMinutes int    `json:"remaining_minutes"`
	// OverageRateMinor is the contract's own overage rate per hour in
	// minor units, nil for the package's.
	OverageRateMinor *int64 `json:"overage_rate_minor,omitempty"`
	// HourlyRateMinor is the rate per hour of the included minutes, in
	// minor units.
	HourlyRateMinor int64 `json:"hourly_rate_minor"`
	// Currency is the package's: a contract has no currency of its own.
	Currency    string      `json:"currency"`
	ValidFrom   *httpx.Time `json:"valid_from,omitempty"`
	ValidUntil  *httpx.Time `json:"valid_until,omitempty"`
	CreatedAt   httpx.Time  `json:"created_at"`
	UpdatedAt   httpx.Time  `json:"updated_at"`
	PackageName string      `json:"package_name,omitempty"`
	TargetName  string      `json:"target_name,omitempty"`
	// CurrentPeriodYM is the billing month (YYYY-MM) that RemainingMinutes applies to.
	CurrentPeriodYM string `json:"current_period_ym,omitempty"`
	// Legacy JSON fields when target_type=org
	OrgID   string `json:"org_id,omitempty"`
	OrgName string `json:"org_name,omitempty"`
}

// FillLegacyOrgFields sets org_id/org_name when the target is an organization.
func (c *BillingContract) FillLegacyOrgFields() {
	if c == nil {
		return
	}
	if c.TargetType == BillingTargetOrg {
		c.OrgID = c.TargetKey
		if c.TargetName != "" {
			c.OrgName = c.TargetName
		}
	}
}

// BillingOrgContract is kept as a type alias for backward-compatible internal references.
type BillingOrgContract = BillingContract

// BillingSession is the authoritative billable remote session record.
type BillingSession struct {
	ID                   string      `json:"id"`
	OrgID                string      `json:"org_id"`
	ContractID           string      `json:"contract_id,omitempty"`
	OperatorID           string      `json:"operator_id"`
	OperatorName         string      `json:"operator_name,omitempty"`
	DeviceID             string      `json:"device_id"`
	DeviceName           string      `json:"device_name,omitempty"`
	RelayUUID            string      `json:"relay_uuid,omitempty"`
	Transport            string      `json:"transport"`
	Status               string      `json:"status"`        // active, pending_report, closed
	BillingPhase         string      `json:"billing_phase"` // included, overage
	StartedAt            httpx.Time  `json:"started_at"`
	EndedAt              *httpx.Time `json:"ended_at,omitempty"`
	RawSeconds           int         `json:"raw_seconds"`
	BilledMinutes        int         `json:"billed_minutes"`
	IncludedMinutesUsed  int         `json:"included_minutes_used"`
	OverageMinutes       int         `json:"overage_minutes"`
	AmountIncludedMinor  int64       `json:"amount_included_minor"`
	AmountOverageMinor   int64       `json:"amount_overage_minor"`
	Currency             string      `json:"currency"`
	ClockOffsetMSAtStart int64       `json:"clock_offset_ms_at_start"`
	ClockSyncedAtStart   bool        `json:"clock_synced_at_start"`
	CreatedAt            httpx.Time  `json:"created_at"`
	UpdatedAt            httpx.Time  `json:"updated_at"`
}

// BillingSessionLedger records in-session billing events.
type BillingSessionLedger struct {
	ID        int64      `json:"id"`
	SessionID string     `json:"session_id"`
	EventType string     `json:"event_type"`
	Details   string     `json:"details,omitempty"`
	CreatedAt httpx.Time `json:"created_at"`
}

// BillingWorkReport is submitted by a technician after a session.
type BillingWorkReport struct {
	ID         int64      `json:"id"`
	SessionID  string     `json:"session_id"`
	OperatorID string     `json:"operator_id"`
	Summary    string     `json:"summary"`
	Category   string     `json:"category,omitempty"`
	TicketRef  string     `json:"ticket_ref,omitempty"`
	CreatedAt  httpx.Time `json:"created_at"`
}

// BillingSessionFilter filters session listings.
type BillingSessionFilter struct {
	OrgID    string
	DeviceID string
	// DeviceIDs keeps the sessions of these devices: nil is every device,
	// an empty list none.
	DeviceIDs []string
	Status    string
	Limit     int
	Offset    int
}

// BillingIncludedUse is a session's stretch in a billing month that asks for
// included minutes. Limit is the month's included minutes, for a total that
// doesn't hold them yet.
type BillingIncludedUse struct {
	ContractID, PackageID, PeriodYM, Timezone, Currency string
	Minutes, Limit                                      int
}

// monthWithoutTotal are the used minutes and the limit of a month that ends
// before anything wrote its total: what is missing of the included minutes
// counts as used.
func monthWithoutTotal(left, included int) (used, limit int) {
	left = max(left, 0)
	used = max(included-left, 0)
	return used, used + left
}

// got is how many included minutes a use gets of the ones left.
func (u BillingIncludedUse) got(left int) int { return max(min(u.Minutes, left), 0) }

// BillingReportFilter filters work report listings.
type BillingReportFilter struct {
	OrgID string
	// DeviceIDs keeps the reports of these devices' sessions, as in
	// BillingSessionFilter.
	DeviceIDs []string
	Limit     int
	Offset    int
}

// BillingContractFilter filters billing contracts.
type BillingContractFilter struct {
	TargetType string
	TargetKey  string
	OrgID      string // legacy: maps to org target
	Status     string
}
