package backup

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/money"
)

// floatMoney are the float columns of the billing tables in a backup made
// before money was integer minor units, with the integer column each
// became.
var floatMoney = map[string][][2]string{
	"billing_packages":      {{"overage_rate", "overage_rate_minor"}},
	"billing_contracts":     {{"overage_rate", "overage_rate_minor"}, {"hourly_rate", "hourly_rate_minor"}},
	"billing_sessions":      {{"amount_included", "amount_included_minor"}, {"amount_overage", "amount_overage_minor"}},
	"billing_period_totals": {{"amount_overage", "amount_overage_minor"}},
}

// billingInMinorUnits gives the billing rows of a backup made before money
// was integer minor units their amounts in minor units, as the database
// migration does for the rows it finds: rounded half away from zero to the
// currency's digits, a code the ISO 4217 table lacks taking the default
// (EUR). A contract's rates are in its package's currency, a month's
// total in its package's or its contract's package's. The restore writes
// into tables without the float columns, and nothing converts the rows
// after it.
func billingInMinorUnits(jobs []*tableJob) {
	byName := map[string]*tableJob{}
	for _, j := range jobs {
		byName[j.name] = j
	}
	old := func(table string) *tableJob {
		j := byName[table]
		if j == nil {
			return nil
		}
		for _, c := range floatMoney[table] {
			if _, hasFloat := j.cols[c[0]]; hasFloat {
				return nil
			}
			if _, hasMinor := j.cols[c[1]]; !hasMinor {
				return nil
			}
		}
		return j
	}

	packageCurrency := map[string]string{}
	if j := byName["billing_packages"]; j != nil {
		for _, row := range j.rows {
			if id, ok := branding.Field(row, "id").(string); ok {
				packageCurrency[id] = currencyOf(branding.Field(row, "currency"))
			}
		}
	}
	contractPackage := map[string]string{}
	if j := byName["billing_contracts"]; j != nil {
		for _, row := range j.rows {
			id, _ := branding.Field(row, "id").(string)
			pkg, _ := branding.Field(row, "package_id").(string)
			contractPackage[id] = pkg
		}
	}
	ofPackage := func(id string) string {
		if c, ok := packageCurrency[id]; ok {
			return c
		}
		return money.DefaultCurrency
	}

	for table, cols := range floatMoney {
		j := old(table)
		if j == nil {
			continue
		}
		for _, row := range j.rows {
			o, ok := row.(*branding.Object)
			if !ok || o == nil {
				continue
			}
			var cur string
			switch table {
			case "billing_packages", "billing_sessions":
				cur = currencyOf(branding.Field(row, "currency"))
				o.Set("currency", cur)
			case "billing_contracts":
				pkg, _ := branding.Field(row, "package_id").(string)
				cur = ofPackage(pkg)
			case "billing_period_totals":
				pkg, _ := branding.Field(row, "package_id").(string)
				if _, known := packageCurrency[pkg]; !known {
					contract, _ := branding.Field(row, "contract_id").(string)
					pkg = contractPackage[contract]
				}
				cur = ofPackage(pkg)
				o.Set("currency", cur)
			}
			for _, c := range cols {
				if !o.Has(c[0]) {
					continue
				}
				switch v := branding.Field(row, c[0]).(type) {
				case nil:
					o.Set(c[1], nil)
				case float64:
					if m, err := money.FromFloat(v, cur); err == nil {
						o.Set(c[1], float64(m))
					}
				}
			}
		}
	}
}

// currencyOf is a dumped currency as an ISO 4217 code: the code in
// capitals when the table has it, else the default.
func currencyOf(v any) string {
	s, _ := v.(string)
	if code, ok := money.Normalize(s); ok {
		return code
	}
	return money.DefaultCurrency
}
