package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// Trusting the first certificate of a target is part of connecting; trusting
// another one in its place is an edit of the target.
func TestRemoteTargetCertificateIsReplacedByAnEditor(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.CreateRemoteTarget(&db.RemoteTarget{
		ID: "rt_till", Name: "Till", Protocol: "rdp", Host: "10.9.9.9", Port: 3389, CredentialMode: "prompt", TLSMode: "required", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	first, second := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, c := range []struct {
		what, fingerprint string
		edit              bool
		status            int
		trusted           string
	}{
		{"the first one", first, false, http.StatusOK, first},
		{"the first one with colons", strings.TrimSuffix(strings.Repeat("AB:", 32), ":"), false, http.StatusOK, first},
		{"the same one again", strings.ToUpper(first), false, http.StatusOK, first},
		{"another one with connect alone", second, false, http.StatusForbidden, first},
		{"another one with edit", second, true, http.StatusOK, second},
	} {
		if err := database.SetRolePermission(auth.RoleOperator, auth.PermRemoteTargetEdit, c.edit); err != nil {
			t.Fatal(err)
		}
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/remote-targets/rt_till/certificate/accept", `{"fingerprint":"`+c.fingerprint+`"}`, key); status != c.status {
			t.Errorf("%s: %d %s, want %d", c.what, status, body, c.status)
		}
		if target, err := database.GetRemoteTarget("rt_till"); err != nil || target == nil || target.CertFingerprint != c.trusted {
			t.Errorf("%s: the target trusts %+v (%v), want %s", c.what, target, err, c.trusted)
		}
	}
}
