package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/metrics"
)

func authLines(t *testing.T, mc *metrics.Collector) string {
	t.Helper()
	var out bytes.Buffer
	if err := mc.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	return grepLines(out.String(), "neodesk_auth_")
}

// Sign-ins on the API are counted by result; a password step that waits
// for its second factor is no sign-in yet, and a wrong code counts as a
// failed sign-in and a 2FA failure.
func TestAuthMetricsCountSignIns(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("auth-metrics-test-secret", time.Hour))
	mc := metrics.NewCollector()
	srv.SetMetrics(mc)
	if err := database.CreateUser(&db.User{Username: "mira", PasswordHash: mustHash(t, "mira-pass-1"), Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	secret := auth.GenerateTOTPSecret()
	if err := database.CreateUser(&db.User{Username: "tfa-mira", PasswordHash: mustHash(t, "mira-pass-1"), Role: auth.RoleOperator, TOTPSecret: secret, TOTPEnabled: true}); err != nil {
		t.Fatal(err)
	}

	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"mira","password":"mira-pass-1"}`, nil); status != http.StatusOK {
		t.Fatalf("good password: %d %s", status, body)
	}
	if status, _ := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"mira","password":"wrong-pass"}`, nil); status != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", status)
	}
	status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"tfa-mira","password":"mira-pass-1"}`, nil)
	var out struct {
		PartialToken string `json:"partial_token"`
	}
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil || out.PartialToken == "" {
		t.Fatalf("password of a 2FA account: %d %s", status, body)
	}
	if status, _ := listenerCall(t, srv, http.MethodPost, "/api/auth/login/2fa", `{"partial_token":"`+out.PartialToken+`","code":"000000"}`, nil); status != http.StatusUnauthorized {
		t.Fatalf("wrong code: %d", status)
	}
	code, err := auth.ComputeTOTP(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login/2fa", `{"partial_token":"`+out.PartialToken+`","code":"`+code+`"}`, nil); status != http.StatusOK {
		t.Fatalf("right code: %d %s", status, body)
	}

	got := authLines(t, mc)
	for _, want := range []string{
		`neodesk_auth_logins_total{result="success"} 2`,
		`neodesk_auth_logins_total{result="failure"} 2`,
		`neodesk_auth_logins_total{result="locked"} 0`,
		`neodesk_auth_2fa_failures_total 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics lack %s:\n%s", want, got)
		}
	}
}

// The console checks passwords through the API inside the process; it
// counts its sign-ins itself, so the API does not count them again.
func TestAuthMetricsLeaveInternalCallsToTheConsole(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("auth-metrics-test-secret", time.Hour))
	mc := metrics.NewCollector()
	srv.SetMetrics(mc)
	if err := database.CreateUser(&db.User{Username: "nina", PasswordHash: mustHash(t, "nina-pass-1"), Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	if status, body := callAs(t, srv, consoleBridge, http.MethodPost, "/api/auth/login", `{"username":"nina","password":"nina-pass-1"}`); status != http.StatusOK {
		t.Fatalf("in-process sign-in: %d %s", status, body)
	}
	if got := authLines(t, mc); !strings.Contains(got, `neodesk_auth_logins_total{result="success"} 0`) {
		t.Errorf("an in-process sign-in was counted:\n%s", got)
	}
}
