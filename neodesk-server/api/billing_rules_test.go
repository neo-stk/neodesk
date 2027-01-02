package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/billing"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// TestBillingRulesRoutes: the rules read back as saved, a body keeps the
// rules it leaves out, and rules out of bounds are refused with 400.
func TestBillingRulesRoutes(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 15, false))

	status, body := asConsole(t, srv, http.MethodGet, "/api/billing/rules", "")
	if status != http.StatusOK || !strings.Contains(body, `"default_rounding_minutes":15`) || !strings.Contains(body, `"idle_threshold_minutes":2`) {
		t.Fatalf("GET defaults: %d %s, want rounding 15 from the environment and a 2 minute threshold", status, body)
	}
	status, body = asConsole(t, srv, http.MethodPut, "/api/billing/rules", `{"idle_exclude":true,"idle_threshold_minutes":5,"cap_minutes":240}`)
	if status != http.StatusOK {
		t.Fatalf("PUT: %d %s", status, body)
	}
	_, body = asConsole(t, srv, http.MethodGet, "/api/billing/rules", "")
	var got struct{ Rules billing.Rules }
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Rules.IdleExclude || got.Rules.IdleThresholdMinutes != 5 || got.Rules.CapMinutes != 240 || got.Rules.DefaultRoundingMinutes != 15 {
		t.Errorf("after PUT: %+v", got.Rules)
	}
	for _, bad := range []string{`{"idle_threshold_minutes":0}`, `{"minimum_minutes":300}`, `{"free_seconds":-5}`} {
		if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/rules", bad); status != http.StatusBadRequest {
			t.Errorf("PUT %s: %d %s, want 400", bad, status, body)
		}
	}
	if status, body := listenerCall(t, srv, http.MethodPut, "/api/billing/rules", `{}`, map[string]string{"X-API-Key": testViewerKey}); status != http.StatusForbidden {
		t.Errorf("PUT as a viewer: %d %s, want 403", status, body)
	}
}

// TestPackageRulesKeptOnUpdate: a package's own rules survive a PUT that
// does not name them and are cleared by one that sends null.
func TestPackageRulesKeptOnUpdate(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 10, false))
	status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support","included_minutes":60,"rules":{"idle_exclude":true,"minimum_minutes":15}}`)
	if status != http.StatusCreated {
		t.Fatalf("POST: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support 2","included_minutes":60,"rounding_minutes":10,"currency":"EUR"}`); status != http.StatusOK {
		t.Fatalf("PUT: %d %s", status, body)
	}
	pkg, err := database.GetBillingPackage("p1")
	if err != nil || pkg.Rules == nil || pkg.Rules.MinimumMinutes == nil || *pkg.Rules.MinimumMinutes != 15 {
		t.Fatalf("after a PUT without rules: %+v %v, want the minimum of 15 kept", pkg, err)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support 2","included_minutes":60,"rules":null}`); status != http.StatusOK {
		t.Fatalf("PUT null: %d %s", status, body)
	}
	if pkg, _ := database.GetBillingPackage("p1"); pkg.Rules != nil {
		t.Errorf("after rules null: %+v, want none", pkg.Rules)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"name":"Bad","rules":{"minimum_minutes":30,"cap_minutes":10}}`); status != http.StatusBadRequest {
		t.Errorf("POST with a minimum above the cap: %d %s, want 400", status, body)
	}
}

// TestPackageUpdateNeedsAPackageAndAName: a PUT of an id without a package
// answers 404 and adds none; one without a name answers 400 and keeps the
// stored one.
func TestPackageUpdateNeedsAPackageAndAName(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 10, false))
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/gone", `{"name":"Support"}`); status != http.StatusNotFound || !strings.Contains(body, "package not found") {
		t.Errorf("PUT of an unknown id: %d %s, want 404", status, body)
	}
	if all, err := database.ListBillingPackages(); err != nil || len(all) != 0 {
		t.Errorf("after it: %d packages, %v, want none", len(all), err)
	}

	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support"}`); status != http.StatusCreated {
		t.Fatalf("POST: %d %s", status, body)
	}
	for _, nameless := range []string{`{}`, `{"name":"  ","included_minutes":60}`} {
		if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", nameless); status != http.StatusBadRequest || !strings.Contains(body, "name required") {
			t.Errorf("PUT %s: %d %s, want 400", nameless, status, body)
		}
	}
	if pkg, err := database.GetBillingPackage("p1"); err != nil || pkg.Name != "Support" {
		t.Errorf("after them: %+v %v, want the name kept", pkg, err)
	}
}

// uncountedContracts is a database that cannot count a package's contracts
type uncountedContracts struct{ db.Database }

func (uncountedContracts) CountBillingContractsByPackage(string) (int, error) {
	return 0, errors.New("the database is away")
}

// TestPackageStaysWhenItsContractsAreNotCounted: whether contracts use the
// package is not known then, so it keeps its currency and is not deleted.
func TestPackageStaysWhenItsContractsAreNotCounted(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 10, false))
	if status, body := asConsole(t, srv, http.MethodPost, "/api/billing/packages", `{"id":"p1","name":"Support","currency":"EUR"}`); status != http.StatusCreated {
		t.Fatalf("POST: %d %s", status, body)
	}
	srv.db = uncountedContracts{database}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/billing/packages/p1", `{"name":"Support","currency":"USD"}`); status != http.StatusInternalServerError {
		t.Errorf("PUT of another currency: %d %s, want 500", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodDelete, "/api/billing/packages/p1", ""); status != http.StatusInternalServerError {
		t.Errorf("DELETE: %d %s, want 500", status, body)
	}
	if pkg, err := database.GetBillingPackage("p1"); err != nil || pkg.Currency != "EUR" {
		t.Errorf("after both: %+v %v, want the package in EUR", pkg, err)
	}
}

// TestBillingActivityRoute: a known device's idle report opens a pause
// on its running session, without a credential; an unknown device gets
// 404 and a bad state 400.
func TestBillingActivityRoute(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetBillingService(billing.NewService(database, nil, 1, false))
	if err := database.UpsertPeer(&db.Peer{ID: "PEERAAA1", UUID: "dXVpZC1h", Hostname: "host-a", OS: "Windows", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBillingSession(&db.BillingSession{ID: "bs-run", DeviceID: "PEERAAA1", OperatorID: "OP1", RelayUUID: "relay-run", Transport: "rustdesk",
		Status: billing.StatusActive, BillingPhase: billing.PhaseIncluded, StartedAt: httpx.TimeOf(time.Now().Add(-time.Hour)), Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	status, body := listenerCall(t, srv, http.MethodPost, "/api/billing/activity", `{"id":"PEERAAA1","uuid":"dXVpZC1h","peer_id":"OP1","relay_uuid":"relay-run","state":"idle","idle_seconds":120}`, nil)
	if status != http.StatusOK || !strings.Contains(body, `"billed":true`) {
		t.Fatalf("idle report: %d %s", status, body)
	}
	entries, _ := database.ListBillingLedger("bs-run")
	if len(entries) != 1 || entries[0].EventType != billing.LedgerPauseOpen {
		t.Errorf("ledger %+v, want one pause_open", entries)
	}
	for _, unknown := range []string{`{"id":"NOSUCH99","uuid":"dXVpZC1h","state":"idle","idle_seconds":120}`, `{"id":"PEERAAA1","uuid":"b3RoZXI=","state":"idle","idle_seconds":120}`} {
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/billing/activity", unknown, nil); status != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", unknown, status, body)
		}
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/billing/activity", `{"id":"PEERAAA1","uuid":"dXVpZC1h","state":"away","idle_seconds":120}`, nil); status != http.StatusBadRequest {
		t.Errorf("bad state: %d %s, want 400", status, body)
	}
	status, body = asConsole(t, srv, http.MethodGet, "/api/billing/sessions/bs-run", "")
	if status != http.StatusOK || !strings.Contains(body, `"breakdown":{"pauses":[{"from"`) {
		t.Errorf("session: %d %s, want a breakdown with the pause", status, body)
	}
}
