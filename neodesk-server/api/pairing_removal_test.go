package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A code that can't be removed is not said to be: the person who takes it
// back would think that it is gone. What is used up is refused all the same.
func TestACodeThatCannotBeRemovedIsNotSaidToBe(t *testing.T) {
	srv, raw := auditRetryServer(t)
	code := mintCode(t, srv, "one")
	spent := mintCode(t, srv, "two")
	id := srv.loadPairingRecord(pairingCodeHash(code)).ID
	status, body := asConsole(t, srv, http.MethodPost, "/api/onboard/codes", `{"kind":"join","ttl_seconds":3600,"max_uses":1}`)
	var made onboardAnswer
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.Record.ID == "" {
		t.Fatalf("make an invite: %d %s", status, body)
	}
	if _, err := raw.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON server_config BEGIN SELECT RAISE(ABORT, 'broken'); END`); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/api/pairing/codes/" + id: "", "/api/onboard/codes/" + made.Record.ID: "store_failed"} {
		if status, body := asConsole(t, srv, http.MethodDelete, path, ""); status != http.StatusInternalServerError || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s, want 500", path, status, body)
		}
	}
	if srv.loadPairingRecord(pairingCodeHash(code)) == nil {
		t.Error("the code is gone")
	}
	// The use is stored before the computer is let in, so a used code is
	// refused although its record is still there
	for i, used := range []bool{true, false} {
		record, err := srv.spendPairingUse(pairingCodeHash(spent))
		if err != nil || (record != nil) != used {
			t.Errorf("use %d: %+v %v", i+1, record, err)
		}
	}
	if _, err := raw.Exec(`DROP TRIGGER no_delete`); err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodDelete, "/api/pairing/codes/"+id, ""); status != http.StatusOK || srv.loadPairingRecord(pairingCodeHash(code)) != nil {
		t.Errorf("once it can be removed: %d %s", status, body)
	}
}

// Codes that can't be read are an error, not an empty list, and a code to
// take back is not "not found".
func TestCodesThatCannotBeReadAreAnError(t *testing.T) {
	srv, raw := auditRetryServer(t)
	id := srv.loadPairingRecord(pairingCodeHash(mintCode(t, srv, "one"))).ID
	if _, err := raw.Exec(`ALTER TABLE server_config RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/pairing/codes"}, {http.MethodDelete, "/api/pairing/codes/" + id},
		{http.MethodGet, "/api/onboard/codes?kind=join"}, {http.MethodDelete, "/api/onboard/codes/" + id}, {http.MethodGet, "/api/onboard/codes/" + id},
	} {
		if status, body := asConsole(t, srv, c.method, c.path, ""); status != http.StatusInternalServerError {
			t.Errorf("%s %s: %d %s, want 500", c.method, c.path, status, body)
		}
	}
}
