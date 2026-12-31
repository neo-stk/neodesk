package api

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A saved password belongs to the address it was saved for: a target that gets
// another host, port or protocol asks for its password again. Any other change
// keeps it.
func TestRemoteTargetPasswordStaysWithItsAddress(t *testing.T) {
	for name, c := range map[string]struct {
		change string
		keeps  bool
	}{
		"another host":            {`{"host":"10.9.9.8"}`, false},
		"another host, as saved":  {`{"host":"10.9.9.8","credential_mode":"saved"}`, false},
		"another port":            {`{"port":5901}`, false},
		"another protocol":        {`{"protocol":"rdp"}`, false},
		"another name":            {`{"name":"Till"}`, true},
		"the same address again":  {`{"host":"TILL.example.test","port":5900,"protocol":"vnc"}`, true},
		"another certificate use": {`{"tls_mode":"required"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, database := newInternalServer(t, nil)
			if err := srv.InitRemoteTargetCredentialVault("a-key-of-sixteen-or-more"); err != nil {
				t.Fatal(err)
			}
			if err := database.CreateRemoteTarget(&db.RemoteTarget{
				ID: "rt_till", Name: "Till", Protocol: "vnc", Host: "till.example.test", Port: 5900, CredentialMode: "prompt", TLSMode: "disabled", Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
			if status, body := asConsole(t, srv, http.MethodPut, "/api/remote-targets/rt_till/credentials", `{"username":"u","password":"made-up"}`); status != http.StatusOK {
				t.Fatalf("save the password: %d %s", status, body)
			}
			if status, body := asConsole(t, srv, http.MethodPatch, "/api/remote-targets/rt_till", c.change); status != http.StatusOK {
				t.Fatalf("change: %d %s", status, body)
			}
			// The mode alone saves no password
			if status, body := asConsole(t, srv, http.MethodPatch, "/api/remote-targets/rt_till", `{"credential_mode":"saved"}`); status != http.StatusOK {
				t.Fatalf("change the mode: %d %s", status, body)
			}
			target, err := database.GetRemoteTarget("rt_till")
			if err != nil || target == nil {
				t.Fatalf("target: %+v, %v", target, err)
			}
			if kept := target.CredentialCiphertext != "" && target.CredentialNonce != ""; kept != c.keeps {
				t.Errorf("the saved password is still there: %v, want %v", kept, c.keeps)
			}
		})
	}
}
