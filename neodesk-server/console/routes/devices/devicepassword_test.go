package devices_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// devicePasswordTest is made up and opens nothing.
const devicePasswordTest = "Made-Up-Console-Pass-7"

// accountPassword is the console password the tests give the accounts.
const accountPassword = "correct horse 42"

// stepupSecret is a two-factor secret for the tests.
const stepupSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// neodeskClient makes the test device a NeoDesk client that needs an
// update: it takes a password from the console once updated, where the
// server refuses one for a stock RustDesk client (#615).
func neodeskClient(t *testing.T, gdb db.Database, id string) {
	t.Helper()
	if err := gdb.UpsertPeer(&db.Peer{ID: id, UUID: "u-" + id, OS: "Windows", DeviceType: "neodesk"}); err != nil {
		t.Fatal(err)
	}
}

// stepupCode is the current code of stepupSecret, from the next step when
// less than 15 seconds of this one are left.
func stepupCode(t *testing.T) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(stepupSecret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if left := 30 - now.Unix()%30; left < 15 {
		time.Sleep(time.Duration(left)*time.Second - time.Duration(now.Nanosecond()) + 100*time.Millisecond)
		now = time.Now()
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(now.Unix()/30))
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// TestDevicePasswordThroughTheConsole: a super admin sets and generates a
// device's password and sets a policy, each with an audit entry, and the
// answers and the audit log never hold the password; Show needs two-factor
// sign-in on the account, the password and the current code, writes its
// audit entry and answers with no-store; every refusal is audited. On
// SQLite and PostgreSQL.
func TestDevicePasswordThroughTheConsole(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, nil)
		admin := w.As("super_admin")
		got := admin.Do(http.MethodGet, "/api/devices/SIGNC1/password", "")
		if !strings.Contains(got.Body, `"client":"stock"`) {
			t.Fatalf("a stock client before: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"generate":true}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "stock_client") {
			t.Fatalf("a stock client takes no password: %d %s", got.Status, got.Body)
		}
		neodeskClient(t, gdb, "SIGNC1")

		got = admin.Do(http.MethodGet, "/api/devices/SIGNC1/password", "")
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"set":false`) || !strings.Contains(got.Body, `"may_show":true`) ||
			!strings.Contains(got.Body, `"show_needs":{"password":true,"code":false,"passkey":false,"app":false}`) || !strings.Contains(got.Body, `"client":"needs_update"`) {
			t.Fatalf("status before: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"password":"short"}`); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "password_too_short") {
			t.Fatalf("short password: %d %s", got.Status, got.Body)
		}
		got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"password":"`+devicePasswordTest+`"}`)
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"state":"pending"`) || strings.Contains(got.Body, devicePasswordTest) {
			t.Fatalf("set: %d %s", got.Status, got.Body)
		}
		if row, _ := gdb.GetDevicePassword("SIGNC1"); row == nil || strings.Contains(row.Cipher, devicePasswordTest) {
			t.Fatalf("row: %+v", row)
		}

		// Show needs a second factor on the account
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"`+accountPassword+`"}`); got.Status != http.StatusForbidden ||
			!strings.Contains(got.Body, "second_factor_required") || strings.Contains(got.Body, devicePasswordTest) {
			t.Fatalf("show without two-factor sign-in: %d %s", got.Status, got.Body)
		}
		ctx := context.Background()
		hash, err := w.Server.Deps().Authn.HashPassword(ctx, accountPassword)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.DB.Exec(ctx, `UPDATE users SET password_hash = ?, totp_enabled = ?, totp_secret = ? WHERE id = ?`, hash, true, stepupSecret, routetest.RoleIDs["super_admin"]); err != nil {
			t.Fatal(err)
		}
		if got = admin.Do(http.MethodGet, "/api/devices/SIGNC1/password", ""); !strings.Contains(got.Body, `"show_needs":{"password":true,"code":true,"passkey":false,"app":true}`) {
			t.Fatalf("status with two-factor sign-in: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"`+accountPassword+`"}`); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "code_required") {
			t.Fatalf("show without a code: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"wrong","code":"`+stepupCode(t)+`"}`); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "wrong_password") {
			t.Fatalf("show with a wrong password: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"`+accountPassword+`","code":"000000"}`); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "wrong_code") {
			t.Fatalf("show with a wrong code: %d %s", got.Status, got.Body)
		}
		got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"`+accountPassword+`","code":"`+stepupCode(t)+`"}`)
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"password":"`+devicePasswordTest+`"`) || !strings.Contains(got.Body, `"hide_after":30`) {
			t.Fatalf("show: %d %s", got.Status, got.Body)
		}
		if cc := got.Header.Get("Cache-Control"); cc != "no-store" {
			t.Errorf("show answer Cache-Control %q", cc)
		}
		for range auth.MaxWrongCodes {
			_, _ = w.Server.Deps().Authn.VerifyTOTPCode(ctx, routetest.RoleIDs["super_admin"], "000000")
		}
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{"password":"`+accountPassword+`","code":"`+stepupCode(t)+`"}`); got.Status != http.StatusTooManyRequests ||
			!strings.Contains(got.Body, "Codes work again on ") || !strings.Contains(got.Body, `"code":"too_many_codes"`) {
			t.Fatalf("show after too many wrong codes: %d %s", got.Status, got.Body)
		}

		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"generate":true}`); got.Status != http.StatusOK || strings.Contains(got.Body, `"password"`) {
			t.Fatalf("generate: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/device-password-policies", `{"target_type":"device","target_id":"SIGNC1","rotate_days":14,"rotate_after_session":true}`); got.Status != http.StatusOK {
			t.Fatalf("policy: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPost, "/api/device-passwords/bulk", `{"target_type":"device","target_id":"SIGNC2","mode":"same","password":"`+devicePasswordTest+`"}`); got.Status != http.StatusOK ||
			!strings.Contains(got.Body, `"stock":1`) {
			t.Fatalf("bulk: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodDelete, "/api/devices/SIGNC1/password", ""); got.Status != http.StatusOK || !strings.Contains(got.Body, `"set":false`) {
			t.Fatalf("remove for a stock client: %d %s", got.Status, got.Body)
		}

		rows := w.AuditRows()
		for _, want := range [][2]string{
			{"device_password_set", "Device password set for SIGNC1"},
			{"device_password_refused", "show on SIGNC1 refused: the account has no two-factor sign-in"},
			{"device_password_refused", "show on SIGNC1 refused: code_required"},
			{"device_password_refused", "show on SIGNC1 refused: wrong_password"},
			{"device_password_shown", "Device password of SIGNC1 shown to e2e_super_admin"},
			{"device_password_generated", "Device password generated for SIGNC1"},
			{"device_password_policy_changed", "Device password policy of device SIGNC1: generate false, change every 14 days, change after a session true"},
			{"device_password_bulk", "device SIGNC2: the same password for all devices; 0 set, 0 outside the scope, 1 stock clients left out"},
			{"device_password_removed", "Device password of SIGNC1 forgotten by the server"},
		} {
			if !auditHas(rows, want[0], want[1]) {
				t.Errorf("no audit entry %s %q in %v", want[0], want[1], rows)
			}
		}
		for _, row := range rows {
			if strings.Contains(row, devicePasswordTest) || strings.Contains(row, accountPassword) {
				t.Errorf("an audit entry holds a password: %s", row)
			}
		}
	})
}

// TestDevicePasswordRefusesTokensAndAccountsWithoutIt: an account without
// the permissions reads and writes nothing; a token with every permission
// may set a password but never show one; both refusals are audited.
func TestDevicePasswordRefusesTokensAndAccountsWithoutIt(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, nil)
		neodeskClient(t, gdb, "SIGNC1")
		operator := w.As("operator")
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/devices/SIGNC1/password", ""},
			{http.MethodPut, "/api/devices/SIGNC1/password", `{"generate":true}`},
			{http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{}`},
			{http.MethodPost, "/api/device-passwords/bulk", `{"target_type":"device","target_id":"SIGNC1","mode":"generate"}`},
			{http.MethodPut, "/api/device-password-policies", `{"target_type":"device","target_id":"SIGNC1","generate":true}`},
		} {
			if got := operator.Do(c.method, c.path, c.body); got.Status != http.StatusForbidden {
				t.Errorf("operator %s %s: %d %s", c.method, c.path, got.Status, got.Body)
			}
		}
		tokens := w.Server.Deps().AdminTokens
		value, _, err := tokens.Create(context.Background(),
			admintoken.Creator{ID: routetest.RoleIDs["super_admin"], Username: "e2e_super_admin", Holds: func(string) bool { return true }},
			admintoken.Input{Name: "device password test", Permissions: auth.AllPermissions, ExpiresAt: time.Now().Add(time.Hour)}, auth.AllPermissions)
		if err != nil {
			t.Fatal(err)
		}
		bearer := []string{"Authorization", "Bearer " + value}
		script := w.SignedOut()
		if got := script.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"password":"`+devicePasswordTest+`"}`, bearer...); got.Status != http.StatusOK {
			t.Fatalf("a token sets the password: %d %s", got.Status, got.Body)
		}
		if got := script.Do(http.MethodGet, "/api/devices/SIGNC1/password", "", bearer...); got.Status != http.StatusOK ||
			!strings.Contains(got.Body, `"may_set":true`) || !strings.Contains(got.Body, `"may_show":false`) {
			t.Errorf("what a token may do: %d %s", got.Status, got.Body)
		}
		if got := script.Do(http.MethodPost, "/api/devices/SIGNC1/password/reveal", `{}`, bearer...); got.Status != http.StatusForbidden ||
			!strings.Contains(got.Body, "token_not_allowed") || strings.Contains(got.Body, devicePasswordTest) {
			t.Errorf("a token shows the password: %d %s", got.Status, got.Body)
		}
		rows := w.AuditRows()
		for _, want := range [][2]string{
			{"device_password_refused", "set on SIGNC1 refused: no permission device.password_set"},
			{"device_password_refused", "show on SIGNC1 refused (API token): showing needs a person in the console"},
		} {
			if !auditHas(rows, want[0], want[1]) {
				t.Errorf("no audit entry %s %q in %v", want[0], want[1], rows)
			}
		}
	})
}

// TestDevicePasswordStatusSaysWhatTheAccountMayDo: an account that may
// only set a password is told so, for the page to leave Show and Use out.
func TestDevicePasswordStatusSaysWhatTheAccountMayDo(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, routetest.Overrides{"operator": {auth.PermDevicePasswordSet: true}})
		neodeskClient(t, gdb, "SIGNC1")
		got := w.As("operator").Do(http.MethodGet, "/api/devices/SIGNC1/password", "")
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"may_set":true`) ||
			!strings.Contains(got.Body, `"may_use":false`) || !strings.Contains(got.Body, `"may_show":false`) {
			t.Fatalf("status: %d %s", got.Status, got.Body)
		}
	})
}

// TestDevicePasswordRemoveForgetsWithEitherSpelling: on a device whose
// NeoDesk client takes passwords from the console, Remove asks the device
// to remove it, and Remove with forget, as the console page (forget=1) or
// the command line (forget=true) sends it, only forgets the server's copy.
func TestDevicePasswordRemoveForgetsWithEitherSpelling(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, nil)
		admin := w.As("super_admin")
		identity := `{"product_sku":"neodesk-desktop","capabilities":["` + devicevault.PasswordCapability + `"]}`
		if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "SIGNC1", Kind: db.VerifiedIdentityKind, Status: "ok",
			Payload: identity, CollectedAt: httpx.TimeOf(time.Now())}); err != nil {
			t.Fatal(err)
		}
		set := func() {
			t.Helper()
			if got := admin.Do(http.MethodPut, "/api/devices/SIGNC1/password", `{"password":"`+devicePasswordTest+`"}`); got.Status != http.StatusOK {
				t.Fatalf("set: %d %s", got.Status, got.Body)
			}
		}

		set()
		if got := admin.Do(http.MethodDelete, "/api/devices/SIGNC1/password", ""); got.Status != http.StatusOK {
			t.Fatalf("remove: %d %s", got.Status, got.Body)
		}
		if row, _ := gdb.GetDevicePassword("SIGNC1"); row == nil || row.Op != db.DevicePasswordOpClear {
			t.Fatalf("remove did not ask the device to clear it: %+v", row)
		}
		for _, forget := range []string{"1", "true"} {
			if _, err := gdb.DeleteDevicePassword("SIGNC1"); err != nil {
				t.Fatal(err)
			}
			set()
			if got := admin.Do(http.MethodDelete, "/api/devices/SIGNC1/password?forget="+forget, ""); got.Status != http.StatusOK || !strings.Contains(got.Body, `"set":false`) {
				t.Fatalf("forget=%s: %d %s", forget, got.Status, got.Body)
			}
			if row, _ := gdb.GetDevicePassword("SIGNC1"); row != nil {
				t.Fatalf("forget=%s left a row, the device was asked to remove it: %+v", forget, row)
			}
		}
		if rows := w.AuditRows(); !auditHas(rows, "device_password_removed", "Device password of SIGNC1 removed; the device is asked to remove it") ||
			!auditHas(rows, "device_password_removed", "Device password of SIGNC1 forgotten by the server; the device keeps it") {
			t.Errorf("audit entries: %v", rows)
		}
	})
}
