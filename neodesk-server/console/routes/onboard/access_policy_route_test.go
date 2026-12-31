package onboard_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestAccessPolicyChangesNeedTheOrgPolicyRight: who may connect to a
// receiver without asking is the organization policy's kind of right
// (A279, security review): an Operator, who may edit devices, can't change
// a device's access policy, an admin can, the server records the admin's
// account (the console forwards the call as the account, not with its own
// key), and every change is in the audit log.
func TestAccessPolicyChangesNeedTheOrgPolicyRight(t *testing.T) {
	sdb := storetest.Migrated(t)
	w := newWorld(t, sdb)
	ctx := context.Background()
	const device = "623456790"
	if err := w.gdb.UpsertPeer(&db.Peer{ID: device, Hostname: "front-desk", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	body := `{"unattended_enabled":true,"schedule_enabled":false,"allowed_operators":"e2e_operator"}`
	path := "/api/devices/" + device + "/access-policy"

	for _, role := range []string{"operator", "viewer"} {
		res := w.browser(role).do(http.MethodPut, path, body)
		if res.status != http.StatusForbidden {
			t.Errorf("%s's save: %d %s, want 403", role, res.status, res.body)
		}
		if res := w.browser(role).do(http.MethodDelete, path, ""); res.status != http.StatusForbidden {
			t.Errorf("%s's delete: %d %s, want 403", role, res.status, res.body)
		}
	}
	if p, err := w.gdb.GetAccessPolicy(device); err == nil {
		t.Fatalf("a refused save stored a policy: %+v", p)
	}

	admin := w.browser("admin")
	if res := admin.do(http.MethodPut, path, body); res.status != http.StatusOK || !strings.Contains(res.body, `"success":true`) {
		t.Fatalf("admin's save: %d %s", res.status, res.body)
	}
	p, err := w.gdb.GetAccessPolicy(device)
	if err != nil || !p.UnattendedEnabled {
		t.Fatalf("admin's save not stored: %+v %v", p, err)
	}
	if p.UpdatedBy != "e2e_admin" {
		t.Errorf("updated_by %q, want the admin's account e2e_admin", p.UpdatedBy)
	}
	// A global admin with org.edit passes the console's gate and the API
	// server's alike
	if res := w.browser("global_admin").do(http.MethodPut, path, body); res.status != http.StatusOK || !strings.Contains(res.body, `"success":true`) {
		t.Fatalf("global admin's save: %d %s", res.status, res.body)
	}
	if p, err := w.gdb.GetAccessPolicy(device); err != nil || p.UpdatedBy != "e2e_global_admin" {
		t.Fatalf("global admin's save: %+v %v", p, err)
	}
	if res := admin.do(http.MethodDelete, path, ""); res.status != http.StatusOK {
		t.Fatalf("admin's delete: %d %s", res.status, res.body)
	}
	for _, action := range []string{"access_policy_deleted"} {
		var n int
		var details string
		if err := sdb.QueryRow(ctx, `SELECT COUNT(*), COALESCE(MAX(details), '') FROM audit_log WHERE action = ? AND user_id = 1`, action).Scan(&n, &details); err != nil {
			t.Fatal(err)
		}
		if n != 1 || !strings.Contains(details, "device "+device) {
			t.Errorf("%s: %d entries, %q; want one by the admin naming the device", action, n, details)
		}
	}
	// A value can't read as another field of the entry
	if res := admin.do(http.MethodPut, path, `{"unattended_enabled":true,"allowed_operators":"eve; unattended=false"}`); res.status != http.StatusOK {
		t.Fatalf("save with a crafted value: %d %s", res.status, res.body)
	}
	var details string
	if err := sdb.QueryRow(ctx, `SELECT details FROM audit_log WHERE action = 'access_policy_updated' ORDER BY id DESC LIMIT 1`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if strings.Count(details, "unattended=") != 1 || strings.Contains(details, "eve; ") {
		t.Errorf("a value forged a field: %q", details)
	}
	// and the members the save left out are not in it
	if !strings.HasSuffix(details, " saved; unattended=true; operators=eve, unattended:false") {
		t.Errorf("the entry of the save: %q", details)
	}
}
