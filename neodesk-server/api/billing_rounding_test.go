package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/billing"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
)

// TestRoundingStepDefaultsToOneMinute: every path that picks a rounding
// step for a package that names none takes the one default, a minute:
// the configuration, the server-wide rules, the store and the API.
func TestRoundingStepDefaultsToOneMinute(t *testing.T) {
	if got := config.DefaultConfig().BillingRoundingMinutes; got != 1 {
		t.Errorf("config default = %d, want 1", got)
	}
	if got := billing.DefaultRules(0, false).DefaultRoundingMinutes; got != 1 {
		t.Errorf("DefaultRules(0) rounding = %d, want 1", got)
	}

	// Without a billing service, a package the API creates without a step
	srv, database := newInternalServer(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/billing/packages", strings.NewReader(`{"id":"pkg-r","name":"Support","currency":"EUR"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req = req.WithContext(WithIdentity(req.Context(), consoleBridge))
	rec := httptest.NewRecorder()
	srv.InternalHandler().ServeHTTP(rec, req)
	var created struct {
		RoundingMinutes int `json:"rounding_minutes"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &created) != nil || created.RoundingMinutes != 1 {
		t.Errorf("POST /api/billing/packages: %d %s, want rounding_minutes 1", rec.Code, rec.Body.String())
	}

	// The store, for a package written without a step
	pkg, err := database.GetBillingPackage("pkg-r")
	if err != nil || pkg.RoundingMinutes != 1 {
		t.Fatalf("stored package: %+v, %v", pkg, err)
	}
	pkg.RoundingMinutes = 0
	if err := database.UpdateBillingPackage(pkg); err != nil {
		t.Fatal(err)
	}
	if pkg, err = database.GetBillingPackage("pkg-r"); err != nil || pkg.RoundingMinutes != 1 {
		t.Errorf("package updated without a step: %+v, %v", pkg, err)
	}
}
