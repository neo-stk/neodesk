package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/billing"
)

// TestBillingCurrencyComesFromTheSettings: a package without a currency
// takes the default of the billing rules, EUR until it is set; the
// default takes ISO 4217 codes only.
func TestBillingCurrencyComesFromTheSettings(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 1, false))

	status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support"}`)
	if status != http.StatusCreated || !strings.Contains(body, `"currency":"EUR"`) {
		t.Fatalf("package without a currency: %d %s, want EUR", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/rules", `{"default_currency":"jpy"}`); status != http.StatusOK || !strings.Contains(body, `"default_currency":"JPY"`) {
		t.Fatalf("set the default to jpy: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p2","name":"Yen"}`); status != http.StatusCreated || !strings.Contains(body, `"currency":"JPY"`) {
		t.Errorf("package after the default changed: %d %s, want JPY", status, body)
	}
	for _, bad := range []string{`{"default_currency":"ZZZ"}`, `{"default_currency":""}`, `{"default_currency":"XAU"}`} {
		if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/rules", bad); status != http.StatusBadRequest {
			t.Errorf("PUT %s: %d %s, want 400", bad, status, body)
		}
	}
}

// TestBillingMoneyIsMinorUnitsOfAKnownCurrency: rates are integer minor
// units, a float rate field of the old API is refused rather than
// dropped, and currencies come from the ISO 4217 table.
func TestBillingMoneyIsMinorUnitsOfAKnownCurrency(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 1, false))

	status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support","currency":"bhd","overage_rate_minor":25500}`)
	if status != http.StatusCreated || !strings.Contains(body, `"currency":"BHD"`) || !strings.Contains(body, `"overage_rate_minor":25500`) {
		t.Fatalf("create: %d %s", status, body)
	}
	for _, bad := range []string{
		`{"name":"x","currency":"Euro"}`,
		`{"name":"x","currency":"EUR","overage_rate":12.5}`,
		`{"name":"x","currency":"EUR","overage_rate_minor":12.5}`,
		`{"name":"x","currency":"EUR","overage_rate_minor":-1}`,
	} {
		if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", bad); status != http.StatusBadRequest {
			t.Errorf("POST %s: %d %s, want 400", bad, status, body)
		}
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support","currency":"XYZ"}`); status != http.StatusBadRequest {
		t.Errorf("PUT with XYZ: %d %s, want 400", status, body)
	}
}

// TestContractTakesThePackagesCurrency: a contract bills in its package's
// currency, refuses another, and the package's currency is fixed while it
// has contracts.
func TestContractTakesThePackagesCurrency(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 1, false))
	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support","currency":"JPY","overage_rate_minor":9000}`); status != http.StatusCreated {
		t.Fatalf("package: %d %s", status, body)
	}

	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/contracts", `{"target_type":"device","target_key":"PEERAAA1","package_id":"p1","currency":"EUR"}`); status != http.StatusBadRequest {
		t.Errorf("contract in EUR on a JPY package: %d %s, want 400", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/contracts", `{"target_type":"device","target_key":"PEERAAA1","package_id":"p1","hourly_rate":60}`); status != http.StatusBadRequest {
		t.Errorf("contract with a float rate: %d %s, want 400", status, body)
	}
	status, body := asConsole(t, srv, http.MethodPost, "/api/billing/contracts", `{"id":"c1","target_type":"device","target_key":"PEERAAA1","package_id":"p1","hourly_rate_minor":6000}`)
	var c struct {
		Currency        string `json:"currency"`
		HourlyRateMinor int64  `json:"hourly_rate_minor"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &c) != nil || c.Currency != "JPY" || c.HourlyRateMinor != 6000 {
		t.Fatalf("contract: %d %s, want JPY and 6000", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodGet, "/api/billing/contracts", ""); status != http.StatusOK || !strings.Contains(body, `"currency":"JPY"`) {
		t.Errorf("contract list: %d %s, want the package's JPY", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/contracts/c1", `{"currency":"jpy"}`); status != http.StatusOK {
		t.Errorf("contract update naming its own currency: %d %s, want 200", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/contracts/c1", `{"currency":"EUR"}`); status != http.StatusBadRequest {
		t.Errorf("contract update to EUR: %d %s, want 400", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/contracts/c1", `{"overage_rate_minor":null,"hourly_rate_minor":7000}`); status != http.StatusOK || !strings.Contains(body, `"hourly_rate_minor":7000`) {
		t.Errorf("contract update: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support","currency":"EUR"}`); status != http.StatusConflict {
		t.Errorf("package with a contract to EUR: %d %s, want 409", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support renamed"}`); status != http.StatusOK || !strings.Contains(body, `"currency":"JPY"`) {
		t.Errorf("package update without a currency: %d %s, want it to keep JPY", status, body)
	}
}
