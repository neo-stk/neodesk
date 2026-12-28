package auth_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// waitingSince is the session field that says when the password step of a
// waiting sign-in was passed.
func waitingSince(at time.Time) string {
	return fmt.Sprintf(`"pendingTotpAt":%d`, at.UnixMilli())
}

// TestWrongCodesEndThePendingSignIn: five wrong codes end the wait for the
// second factor, so the right code needs the password again (BUGS.md AR4).
func TestWrongCodesEndThePendingSignIn(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret})
		a := w.agent()
		want(t, "password step", a.post("/api/auth/login", login("alice", password)), http.StatusOK, secondFactorDue)
		for i := 1; i <= 5; i++ {
			want(t, fmt.Sprintf("wrong code %d", i), a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, wrongCode(t, totpSecret))), http.StatusUnauthorized, invalidCode)
		}
		want(t, "the right code after five wrong ones", a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusBadRequest, noPendingSignIn)
		if stored := w.stored(a); strings.Contains(stored, "pendingTotp") {
			t.Errorf("the session still waits: %s", stored)
		}
		// The password starts a new wait with its own five codes
		a.post("/api/auth/login", login("alice", password))
		for i := 1; i <= 4; i++ {
			want(t, fmt.Sprintf("wrong code %d of the new wait", i), a.post("/api/auth/totp/verify", `{"code":"abcdef"}`), http.StatusUnauthorized, invalidCode)
		}
		res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)))
		if res.status != http.StatusOK || !strings.Contains(res.body, `"success":true`) {
			t.Errorf("the right code of the new wait: %d %s", res.status, res.body)
		}
		failed := 0
		for _, row := range w.audit() {
			if row == fmt.Sprintf("totp_failed|Method: totp|127.0.0.1|%d", alice) {
				failed++
			}
		}
		if failed != 9 {
			t.Errorf("%d totp_failed entries, want 9", failed)
		}
	})
}

// TestPendingSecondFactorExpires: the code must come within five minutes
// of the password step; a wait without that time, as an older console
// left one, is over too (BUGS.md AR5).
func TestPendingSecondFactorExpires(t *testing.T) {
	w := newWorld(t, nil, setup{})
	alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret})
	waiting := func(fields string) string {
		return fmt.Sprintf(`{"pendingTotpUserId":%d,"pendingTotpUser":{"id":%d,"username":"alice","role":"operator","preferred_language":null,"totpRequired":true}%s}`, alice, alice, fields)
	}
	for _, c := range []struct {
		what, fields string
		status       int
	}{
		{"six minutes after the password step", "," + waitingSince(time.Now().Add(-6*time.Minute)), http.StatusBadRequest},
		{"without the time of the password step", "", http.StatusBadRequest},
		{"four minutes after the password step", "," + waitingSince(time.Now().Add(-4*time.Minute)), http.StatusOK},
	} {
		a := w.agent()
		a.setSession(waiting(c.fields))
		res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)))
		if res.status != c.status {
			t.Errorf("%s: %d %s, want %d", c.what, res.status, res.body, c.status)
		}
		if c.status == http.StatusBadRequest {
			want(t, c.what, res, http.StatusBadRequest, noPendingSignIn)
			if stored := w.stored(a); strings.Contains(stored, "pendingTotp") {
				t.Errorf("%s: the session still waits: %s", c.what, stored)
			}
		}
	}

	// A sign-in through the password step waits five minutes
	a := w.agent()
	a.post("/api/auth/login", login("alice", password))
	a.setSession(`{` + waitingSince(time.Now().Add(-5*time.Minute-time.Second)) + `}`)
	want(t, "a password step over five minutes ago", a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusBadRequest, noPendingSignIn)
}

// Wrong codes of an account count over all addresses, apart from wrong
// passwords: after auth.MaxWrongCodes no further code is checked, and a
// recovery code still signs in.
func TestWrongCodesOfAnAccountCountOverAllAddresses(t *testing.T) {
	eachWorld(t, setup{trustProxy: "1"}, func(t *testing.T, w *world) {
		plain, stored := recoveryCodesFor(t)
		w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, recoveryCodes: stored})
		var a *agent
		for i := range auth.MaxWrongCodes {
			// Four codes from each address: no address reaches a limit of its own
			if i%4 == 0 {
				a = w.agent("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i+1))
				want(t, "password step", a.post("/api/auth/login", login("alice", password)), http.StatusOK, secondFactorDue)
			}
			want(t, fmt.Sprintf("wrong code %d", i+1), a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, wrongCode(t, totpSecret))), http.StatusUnauthorized, invalidCode)
		}
		b := w.agent("X-Forwarded-For", "192.0.2.200")
		want(t, "password step", b.post("/api/auth/login", login("alice", password)), http.StatusOK, secondFactorDue)
		res := b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)))
		if res.status != http.StatusTooManyRequests || !strings.Contains(res.body, `"code":"too_many_codes"`) || res.header.Get("Retry-After") == "" {
			t.Errorf("a code after %d wrong ones: %d %s, want 429", auth.MaxWrongCodes, res.status, res.body)
		}
		if res := b.post("/api/auth/totp/verify", fmt.Sprintf(`{"recovery_code":%q}`, plain)); res.status != http.StatusOK {
			t.Errorf("a recovery code: %d %s, want 200", res.status, res.body)
		}
	})
}

// The answer to an account whose codes are not checked says when they are
// again, in the account's time zone, and what helps until then: at the
// sign-in, and where a signed-in person confirms with a code. An account of
// a directory has no password here that would end the wait.
func TestTheAnswerAfterTooManyWrongCodesSaysWhen(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		plain, stored := recoveryCodesFor(t)
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, recoveryCodes: stored})
		w.exec(`INSERT INTO account_profile (user_id, time_zone) VALUES (?, 'Asia/Tokyo')`, alice)
		a := w.agent()
		want(t, "password step", a.post("/api/auth/login", login("alice", password)), http.StatusOK, secondFactorDue)
		tokyo := humanize.ForAccount(humanize.Account{Language: "en", TimeZone: "Asia/Tokyo"})
		before := time.Now()
		for i := range auth.MaxWrongCodes {
			if ok, err := w.s.Deps().Authn.VerifyTOTPCode(context.Background(), alice, wrongCode(t, totpSecret)); ok || err != nil {
				t.Fatalf("wrong code %d: %v %v", i+1, ok, err)
			}
		}
		says := func(what string, res answer, end string) {
			t.Helper()
			for _, first := range []time.Time{before, time.Now()} {
				text := "Too many wrong codes. Codes work again on " + tokyo.DateTimeZone(first.Add(auth.WrongCodeWindow)) +
					". Until then use a passkey, or a recovery code to sign in. " + end
				if res.status == http.StatusTooManyRequests && strings.Contains(res.body, `"error":"`+text+`","code":"too_many_codes"`) {
					return
				}
			}
			t.Errorf("%s: %d %s, want the time in Tokyo and %q", what, res.status, res.body, end)
		}
		code := func() string { return fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)) }
		says("at the sign-in", a.post("/api/auth/totp/verify", code()), "A new password ends the wait.")
		if res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"recovery_code":%q}`, plain)); res.status != http.StatusOK {
			t.Fatalf("a recovery code: %d %s, want 200", res.status, res.body)
		}
		says("new recovery codes", a.post("/api/auth/totp/recovery-codes", code()), "A new password ends the wait.")
		w.exec(`UPDATE users SET auth_provider = 'ldap' WHERE id = ?`, alice)
		says("turning it off, account of a directory", a.post("/api/auth/totp/disable", code()), "An administrator can end the wait.")
	})
}

// recoveryCodesFor is a recovery code and the stored list it is in.
func recoveryCodesFor(t *testing.T) (plain, stored string) {
	t.Helper()
	codes, err := auth.GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	stored, err = auth.HashRecoveryCodesCost(codes, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return codes[0], stored
}
