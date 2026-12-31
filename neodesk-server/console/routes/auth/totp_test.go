package auth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qr"
)

const (
	secondFactorDue = `{"success":true,"totp_required":true}`
	noPendingSignIn = `{"success":false,"error":"Session expired. Sign in again."}`
	recoveryCodes   = `["3FA9-0C7E","AAAA-BBBB","1234-5678"]`
)

func TestPasswordStepOfATwoFactorAccount(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, language: "pl"})
		a := w.agent("X-Client-Fingerprint", "fp-of-the-password-step")
		// A session from before the password step, as one someone planted
		a.setSession(`{"before":"sign-in"}`)
		before := a.sessionID()
		res := a.post("/api/auth/login", login("alice", password))
		want(t, "password step", res, http.StatusOK, secondFactorDue)
		if len(res.cookies()) != 1 || res.cookie("nd.sid") == "" {
			t.Errorf("cookies of the password step: %q", res.cookies())
		}
		// The pending account is in a new session; the old one is empty
		if after := a.sessionID(); after == before || after == "" {
			t.Errorf("the password step kept the session id")
		}
		if left := w.text(`SELECT COALESCE(MAX(session_json), '') FROM panel_sessions WHERE sid = ?`, before); left != "{}" && left != "" {
			t.Errorf("the session from before the password step still holds %s", left)
		}
		// The session waits for the code and is not signed in
		wantStored := regexp.MustCompile(`^\{"cookie":\{[^}]+\},` +
			fmt.Sprintf(`"pendingTotpUserId":%d,"pendingTotpUser":\{"id":%d,"username":"alice","role":"operator","preferred_language":"pl","totpRequired":true,"goPartialToken":null\},`, alice, alice) +
			`"pendingClientMeta":\{"ip":"127\.0\.0\.1","userAgent":"auth-test/1","clientFingerprint":"fp-of-the-password-step"\},"pendingTotpAt":\d{13}\}$`)
		if stored := w.stored(a); !wantStored.MatchString(stored) {
			t.Errorf("stored session:\n%s", stored)
		}
		want(t, "verify while pending", a.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		if at := w.text(`SELECT CAST(last_login AS TEXT) FROM users WHERE id = ?`, alice); at != "" {
			t.Errorf("the password step noted a sign-in on the account: %q", at)
		}
		// the password step is audited as a step, not as a sign-in
		equal(t, "audit of the password step", w.audit(), []string{
			fmt.Sprintf("login_second_factor|Password accepted, second factor due; ip=127.0.0.1; ua=auth-test/1|127.0.0.1|%d", alice),
		})
		// The success is noted once the code is right (RV122)
		if rows := w.attempts(); len(rows) != 0 {
			t.Errorf("the password step noted an attempt: %v", rows)
		}
	})
}

func TestSecondFactor(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, recoveryCodes: recoveryCodes})
		a := w.agent("X-Client-Fingerprint", "fp-of-the-password-step")

		want(t, "without the password step", a.post("/api/auth/totp/verify", `{"code":"123456"}`), http.StatusBadRequest, noPendingSignIn)
		a.post("/api/auth/login", login("alice", password))
		pending := a.sessionID()

		want(t, "wrong code", a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, wrongCode(t, totpSecret))), http.StatusUnauthorized, invalidCode)
		want(t, "no code", a.post("/api/auth/totp/verify", `{}`), http.StatusUnauthorized, invalidCode)
		want(t, "code with a space", a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)+" ")), http.StatusUnauthorized, invalidCode)
		want(t, "code as a number", a.post("/api/auth/totp/verify", `{"code":1`+currentCode(t, totpSecret)+`}`), http.StatusUnauthorized, invalidCode)
		if a.sessionID() != pending {
			t.Error("a refused code changed the session")
		}
		// Five wrong codes end a wait: the password starts a new one
		a.post("/api/auth/login", login("alice", password))
		want(t, "wrong recovery code", a.post("/api/auth/totp/verify", `{"recovery_code":"0000-0000"}`), http.StatusUnauthorized, invalidCode)
		// A recovery code that is not text is a wrong one (BUGS.md AR2)
		want(t, "recovery code as a number", a.post("/api/auth/totp/verify", `{"recovery_code":12345678}`), http.StatusUnauthorized, invalidCode)
		pending = a.sessionID()

		// The right code, sent from another client than the password
		res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q,"return":"/devices"}`, currentCode(t, totpSecret)),
			"User-Agent", "another-agent/2", "X-Client-Fingerprint", "fp-of-the-code-step")
		want(t, "right code", res, http.StatusOK, strings.Replace(signedInAlice, `"redirect":"/"`, `"redirect":"/devices"`, 1))
		if got := res.cookies(); len(got) != 2 || got[0] != clearedGuest || !strings.HasPrefix(got[1], "nd.sid=s%3A") {
			t.Errorf("cookies of the code step: %q", got)
		}
		if a.sessionID() == pending {
			t.Error("the code step kept the session id")
		}
		// The session carries the client of the password step and nothing of the wait
		wantStored := regexp.MustCompile(`^\{"cookie":\{[^}]+\},` +
			fmt.Sprintf(`"userId":%d,"user":\{"id":%d,"username":"alice","role":"operator","preferred_language":null\},`, alice, alice) +
			`"createdAt":\d{13},"lastActivityAt":\d{13},"loginIp":"127\.0\.0\.1","loginUserAgent":"auth-test/1","clientFingerprint":"fp-of-the-password-step"\}$`)
		if stored := w.stored(a); !wantStored.MatchString(stored) {
			t.Errorf("stored session:\n%s", stored)
		}
		if at := w.text(`SELECT CAST(last_login AS TEXT) FROM users WHERE id = ?`, alice); at == "" {
			t.Error("the sign-in is not noted on the account")
		}
		want(t, "a code after sign-in", a.post("/api/auth/totp/verify", `{"code":"123456"}`), http.StatusBadRequest, noPendingSignIn)
		step := fmt.Sprintf("login_second_factor|Password accepted, second factor due; ip=127.0.0.1; ua=auth-test/1|127.0.0.1|%d", alice)
		equal(t, "audit", w.audit(), []string{
			step,
			fmt.Sprintf("totp_failed|Method: totp|127.0.0.1|%d", alice),
			fmt.Sprintf("totp_failed|Method: totp|127.0.0.1|%d", alice),
			fmt.Sprintf("totp_failed|Method: totp|127.0.0.1|%d", alice),
			fmt.Sprintf("totp_failed|Method: totp|127.0.0.1|%d", alice),
			step,
			fmt.Sprintf("totp_failed|Method: recovery|127.0.0.1|%d", alice),
			fmt.Sprintf("totp_failed|Method: recovery|127.0.0.1|%d", alice),
			fmt.Sprintf("login|User logged in (2FA: totp (local)); ip=127.0.0.1; ua=auth-test/1|127.0.0.1|%d", alice),
		})
	})
}

// A wrong code is a failed attempt of the account at the address, and the
// password step of an account with a second factor counts as a success only
// once the code is right: with the password, codes cannot be guessed past
// the account's lockout (RV122, AR4).
func TestWrongCodesCountAgainstTheAccount(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret})
		a := w.agent()
		wrong := fmt.Sprintf(`{"code":%q}`, wrongCode(t, totpSecret))
		for round := 0; round < 2; round++ {
			if res := a.post("/api/auth/login", login("alice", password)); res.status != http.StatusOK {
				t.Fatalf("password step %d: %d %s", round+1, res.status, res.body)
			}
			for i := 0; i < 5; i++ {
				want(t, "wrong code", a.post("/api/auth/totp/verify", wrong), http.StatusUnauthorized, invalidCode)
			}
		}
		attempts := w.attempts()
		if len(attempts) != 10 {
			t.Fatalf("attempts after two password steps and ten wrong codes: %v", attempts)
		}
		for _, row := range attempts {
			if row != "alice|127.0.0.1|0" {
				t.Errorf("attempt %q, want only failures", row)
			}
		}
		// The account is locked at the address: no new password step, and no
		// code of a wait that is still open
		res := a.post("/api/auth/login", login("alice", password))
		if res.status != http.StatusTooManyRequests {
			t.Errorf("password step after ten wrong codes: %d %s", res.status, res.body)
		}
		b := w.agent()
		w.exec(`DELETE FROM login_attempts`)
		b.post("/api/auth/login", login("alice", password))
		for i := 0; i < 10; i++ {
			w.exec(`INSERT INTO login_attempts (username, ip_address, success) VALUES ('alice', '127.0.0.1', ` + w.db.Pick("0", "FALSE") + `)`)
		}
		res = b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)))
		if res.status != http.StatusTooManyRequests {
			t.Errorf("the right code while locked: %d %s", res.status, res.body)
		}
		want(t, "the wait ended", b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusBadRequest, noPendingSignIn)

		// A finished sign-in is the success. Another account: alice has
		// given as many wrong codes as an account may
		w.exec(`DELETE FROM login_attempts`)
		w.addUser(user{name: "carol", totpEnabled: true, totpSecret: totpSecret})
		c := w.agent()
		c.post("/api/auth/login", login("carol", password))
		if got := w.attempts(); len(got) != 0 {
			t.Errorf("attempts after the password step: %v", got)
		}
		if res := c.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))); res.status != http.StatusOK {
			t.Fatalf("right code: %d %s", res.status, res.body)
		}
		equal(t, "attempts after the code", w.attempts(), []string{"carol|127.0.0.1|1"})
	})
}

// The set-up's last step is for an account that is setting two-factor
// sign-in up. With it on, the step gives no new recovery codes and ends no
// other session.
func TestEnableWithTwoFactorOnChangesNothing(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, recoveryCodes: recoveryCodes})
		a := w.agent()
		a.signInWithRecoveryCode("AAAA-BBBB")
		codes := w.text(`SELECT totp_recovery_codes FROM users WHERE id = ?`, alice)
		for what, code := range map[string]string{"a wrong code": wrongCode(t, totpSecret), "the current code": currentCode(t, totpSecret)} {
			want(t, what, a.post("/api/auth/totp/enable", fmt.Sprintf(`{"code":%q}`, code)), http.StatusBadRequest,
				`{"success":false,"error":"Two-factor sign-in is already on"}`)
		}
		if now := w.text(`SELECT totp_recovery_codes FROM users WHERE id = ?`, alice); now != codes {
			t.Error("the recovery codes changed")
		}
	})
}

func TestRecoveryCodes(t *testing.T) {
	// One session per account, so the second sign-in ends the first
	eachWorld(t, setup{env: map[string]string{"SESSION_MAX_PER_USER": "1"}}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, recoveryCodes: recoveryCodes})
		first := w.agent()
		first.signInWithRecoveryCode(" aaaa-bbbb ")
		if left := w.text(`SELECT totp_recovery_codes FROM users WHERE id = ?`, alice); left != `["3FA9-0C7E","1234-5678"]` {
			t.Errorf("codes left after one was used: %s", left)
		}
		// A used code is gone; the sign-in from a second browser ends the first session
		second := w.agent()
		second.post("/api/auth/login", login("alice", password))
		want(t, "a used code", second.post("/api/auth/totp/verify", `{"recovery_code":"AAAA-BBBB"}`), http.StatusUnauthorized, invalidCode)
		// With both, the recovery code is the one that counts
		res := second.post("/api/auth/totp/verify", `{"code":"000000","recovery_code":"1234-5678"}`)
		if res.status != http.StatusOK || !strings.Contains(res.body, `"replaced_prior_sessions":1`) {
			t.Errorf("second sign-in: %d %s", res.status, res.body)
		}
		rows := w.audit()
		equal(t, "audit", rows[len(rows)-2:], []string{
			fmt.Sprintf("login|User logged in (2FA: recovery (local)); ip=127.0.0.1; ua=auth-test/1; replaced=1 prior session(s)|127.0.0.1|%d", alice),
			fmt.Sprintf("session_replaced|2FA login replaced 1 prior session(s); newIp=127.0.0.1|127.0.0.1|%d", alice),
		})
		want(t, "the first browser", first.get("/api/auth/verify"), http.StatusUnauthorized, signedOut("session_replaced", replacedElsewhere))
	})
}

// signInWithRecoveryCode signs alice in with her password and a recovery
// code.
func (a *agent) signInWithRecoveryCode(code string) {
	a.w.t.Helper()
	a.post("/api/auth/login", login("alice", password))
	if res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"recovery_code":%q}`, code)); res.status != http.StatusOK {
		a.w.t.Fatalf("sign in with the recovery code %q: %d %s", code, res.status, res.body)
	}
}

func TestSecondFactorOfASessionAnOlderConsoleLeft(t *testing.T) {
	// The id of the account is text where the users table has 64-bit ids,
	// and the pending client can be missing
	w := newWorld(t, nil, setup{})
	alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret, language: "de"})
	a := w.agent("X-Client-Fingerprint", "fp-of-the-code-step")
	a.setSession(fmt.Sprintf(`{"pendingTotpUserId":"%d","pendingTotpUser":{"id":"%d","username":"alice","role":null,"preferred_language":"de","totpRequired":true},%s}`, alice, alice, waitingSince(time.Now())))
	res := a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret)))
	want(t, "code step", res, http.StatusOK, strings.Replace(signedInAlice, `"role":"operator"`, `"role":null`, 1))
	stored := w.stored(a)
	if !strings.Contains(stored, fmt.Sprintf(`"userId":"%d","user":{"id":"%d","username":"alice","role":null,"preferred_language":"de"},`, alice, alice)) ||
		!strings.Contains(stored, `"clientFingerprint":"fp-of-the-code-step"`) {
		t.Errorf("stored session:\n%s", stored)
	}
	if got := w.int(`SELECT user_id FROM panel_sessions WHERE sid = ?`, a.sessionID()); got != alice {
		t.Errorf("the session row belongs to account %d, want %d", got, alice)
	}
	if res := a.get("/api/auth/totp/status"); res.status != http.StatusOK {
		t.Errorf("the session is not signed in: %d %s", res.status, res.body)
	}

	// Without a pending user, or with an id that counts as none, nothing waits
	for _, fields := range []string{
		`{"pendingTotpUserId":7}`,
		`{"pendingTotpUser":{"id":7}}`,
		`{"pendingTotpUserId":0,"pendingTotpUser":{"id":0}}`,
		`{"pendingTotpUserId":"","pendingTotpUser":{"id":7}}`,
		`{"pendingTotpUserId":7,"pendingTotpUser":null}`,
	} {
		b := w.agent()
		b.setSession(fields)
		want(t, fields, b.post("/api/auth/totp/verify", `{"code":"123456"}`), http.StatusBadRequest, noPendingSignIn)
	}
}

func TestSecondFactorCheckedByTheSignalServer(t *testing.T) {
	// One session per account, so the finished sign-in replaces the first
	w := newWorld(t, nil, setup{env: map[string]string{"SESSION_MAX_PER_USER": "1"}})
	alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret})
	pending := fmt.Sprintf(`{"pendingTotpUserId":%d,"pendingTotpUser":{"id":%d,"username":"alice","role":"operator","preferred_language":null},"goPartialToken":"partial-1",%s}`, alice, alice, waitingSince(time.Now()))

	// The signal server accepts
	w.api.json("POST /api/auth/login/2fa", 200, `{"token":"jwt"}`)
	a := w.agent()
	a.setSession(pending)
	res := a.post("/api/auth/totp/verify", `{"code":"654321"}`)
	want(t, "accepted", res, http.StatusOK, signedInAlice)
	if calls := w.api.seen("POST /api/auth/login/2fa"); len(calls) != 1 || calls[0].Body != `{"partial_token":"partial-1","code":"654321"}` {
		t.Errorf("call to the signal server: %+v", calls)
	}

	// It refuses
	w.api.json("POST /api/auth/login/2fa", 401, `{"error":"Invalid code"}`)
	b := w.agent()
	b.setSession(pending)
	want(t, "refused", b.post("/api/auth/totp/verify", `{"recovery_code":"AAAA-BBBB"}`), http.StatusUnauthorized, invalidCode)
	if calls := w.api.seen("POST /api/auth/login/2fa"); calls[len(calls)-1].Body != `{"partial_token":"partial-1","code":"AAAA-BBBB"}` {
		t.Errorf("the recovery code did not go to the signal server: %+v", calls)
	}

	// It has had enough
	w.api.json("POST /api/auth/login/2fa", 429, `{"error":"slow down"}`)
	want(t, "limited", b.post("/api/auth/totp/verify", `{"code":"654321"}`), http.StatusTooManyRequests, `{"success":false,"error":"Too many attempts. Please try again later."}`)

	// It does not answer: the console does not check the code itself, a
	// right code included, and the session keeps waiting
	w.api.json("POST /api/auth/login/2fa", 500, `{"error":"down"}`)
	const unavailable = `{"success":false,"error":"Two-factor verification is temporarily unavailable. Please try again shortly.","code":"totp_backend_unavailable"}`
	want(t, "no answer, wrong code", b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, wrongCode(t, totpSecret))), http.StatusServiceUnavailable, unavailable)
	want(t, "no answer, right code", b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusServiceUnavailable, unavailable)
	want(t, "no answer, recovery code", b.post("/api/auth/totp/verify", `{"recovery_code":"AAAA-BBBB"}`), http.StatusServiceUnavailable, unavailable)
	want(t, "still waiting", b.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
	if calls := w.api.seen("POST /api/auth/login/2fa"); len(calls) != 6 {
		t.Errorf("%d calls to the signal server, want 6", len(calls))
	}
	// Once it answers again, the waiting session finishes there
	w.api.json("POST /api/auth/login/2fa", 200, `{"token":"jwt"}`)
	want(t, "back again", b.post("/api/auth/totp/verify", `{"code":"654321"}`), http.StatusOK, strings.Replace(signedInAlice, `"replaced_prior_sessions":0`, `"replaced_prior_sessions":1`, 1))

	unavailableEntry := fmt.Sprintf("totp_unavailable|Delegated 2FA unavailable (Go unreachable)|127.0.0.1|%d", alice)
	equal(t, "audit", w.audit(), []string{
		fmt.Sprintf("login|User logged in (2FA: totp (Go delegated)); ip=127.0.0.1; ua=auth-test/1|127.0.0.1|%d", alice),
		fmt.Sprintf("totp_failed|Go server rejected TOTP|127.0.0.1|%d", alice),
		unavailableEntry, unavailableEntry, unavailableEntry,
		fmt.Sprintf("login|User logged in (2FA: totp (Go delegated)); ip=127.0.0.1; ua=auth-test/1; replaced=1 prior session(s)|127.0.0.1|%d", alice),
		fmt.Sprintf("session_replaced|2FA login replaced 1 prior session(s); newIp=127.0.0.1|127.0.0.1|%d", alice),
	})
}

func TestSecondFactorUnavailableWhenTheAuditLogFails(t *testing.T) {
	w := newWorld(t, nil, setup{})
	alice := w.addUser(user{name: "alice", totpEnabled: true, totpSecret: totpSecret})
	a := w.agent()
	a.setSession(fmt.Sprintf(`{"pendingTotpUserId":%d,"pendingTotpUser":{"id":%d,"username":"alice"},"goPartialToken":"partial-1",%s}`, alice, alice, waitingSince(time.Now())))
	w.exec(`ALTER TABLE audit_log RENAME TO audit_log_away`)
	res := a.post("/api/auth/totp/verify", `{"code":"654321"}`)
	w.exec(`ALTER TABLE audit_log_away RENAME TO audit_log`)
	if res.status != http.StatusServiceUnavailable {
		t.Errorf("without an audit log: %d %s", res.status, res.body)
	}
}

func TestTwoFactorEnrolment(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice"})
		a := w.agent()
		for _, target := range []string{"/api/auth/totp/setup", "/api/auth/totp/enable", "/api/auth/totp/disable"} {
			want(t, target+" signed out", a.post(target, `{}`), http.StatusUnauthorized, notSignedIn)
		}
		want(t, "status signed out", a.get("/api/auth/totp/status"), http.StatusUnauthorized, notSignedIn)
		a.signIn("alice")
		const off, on = `{"success":true,"enabled":false,"disable_with":"password"}`, `{"success":true,"enabled":true,"disable_with":"password"}`
		want(t, "status before", a.get("/api/auth/totp/status"), http.StatusOK, off)
		want(t, "enable before set-up", a.post("/api/auth/totp/enable", `{"code":"123456"}`), http.StatusBadRequest, `{"success":false,"error":"Two-factor sign-in is not set up"}`)

		res := a.post("/api/auth/totp/setup", `{}`)
		setup := regexp.MustCompile(`^\{"success":true,"qr_code":"(data:image/png;base64,[A-Za-z0-9+/=]+)","secret":"([A-Z2-7]{32})","otpauth_url":"otpauth://totp/NeoDesk:alice\?secret=([A-Z2-7]{32})&issuer=NeoDesk&digits=6&period=30"\}$`).FindStringSubmatch(res.body)
		if res.status != http.StatusOK || setup == nil || setup[2] != setup[3] {
			t.Fatalf("set-up: %d %s", res.status, res.body)
		}
		secret := setup[2]
		// The picture is the address as a QR code, 256 pixels wide with a margin of 2
		if picture, err := qr.PNGDataURL("otpauth://totp/NeoDesk:alice?secret="+secret+"&issuer=NeoDesk&digits=6&period=30", qr.Options{Width: 256, Margin: 2}); err != nil || picture != setup[1] {
			t.Errorf("the QR code is not the one of the address (%v)", err)
		}
		if stored := w.text(`SELECT totp_secret FROM users WHERE id = ?`, alice); stored != secret {
			t.Error("the secret of the set-up is not the stored one")
		}
		want(t, "status while pending", a.get("/api/auth/totp/status"), http.StatusOK, off)

		for name, body := range map[string]string{
			"no code": `{}`, "empty": `{"code":""}`, "five digits": `{"code":"12345"}`, "seven digits": `{"code":"1234567"}`,
			"a number": `{"code":123456}`, "a list of five": `{"code":[1,2,3,4,5]}`, "a length as text": `{"code":{"length":"6"}}`,
		} {
			want(t, "enable with "+name, a.post("/api/auth/totp/enable", body), http.StatusBadRequest, invalidCode)
		}
		const refused = `{"success":false,"error":"Invalid verification code"}`
		want(t, "wrong code", a.post("/api/auth/totp/enable", fmt.Sprintf(`{"code":%q}`, wrongCode(t, secret))), http.StatusBadRequest, refused)
		// A list of six items has the length of a code and is never one
		want(t, "a list of six", a.post("/api/auth/totp/enable", `{"code":[1,2,3,4,5,6]}`), http.StatusBadRequest, refused)
		want(t, "an object of length six", a.post("/api/auth/totp/enable", `{"code":{"length":6}}`), http.StatusBadRequest, refused)
		want(t, "status after refusals", a.get("/api/auth/totp/status"), http.StatusOK, off)

		res = a.post("/api/auth/totp/enable", fmt.Sprintf(`{"code":%q}`, currentCode(t, secret)))
		if res.status != http.StatusOK || !regexp.MustCompile(`^\{"success":true,"recovery_codes":\["[0-9A-F]{4}-[0-9A-F]{4}"(,"[0-9A-F]{4}-[0-9A-F]{4}"){7}\]\}$`).MatchString(res.body) {
			t.Fatalf("enable: %d %s", res.status, res.body)
		}
		// Only hashes of the codes are stored, which the API server's check
		// takes (BUGS S12)
		stored := w.text(`SELECT totp_recovery_codes FROM users WHERE id = ?`, alice)
		var answer struct {
			RecoveryCodes []string `json:"recovery_codes"`
		}
		if err := json.Unmarshal([]byte(res.body), &answer); err != nil {
			t.Fatal(err)
		}
		for _, code := range answer.RecoveryCodes {
			if strings.Contains(stored, code) {
				t.Errorf("the recovery code %s is stored as it is", code)
			}
		}
		if _, matched, err := auth.ConsumeRecoveryCode(stored, answer.RecoveryCodes[7]); err != nil || !matched {
			t.Errorf("the stored codes do not hold the answer's last code: %v, %v", matched, err)
		}
		want(t, "status enabled", a.get("/api/auth/totp/status"), http.StatusOK, on)
		want(t, "set-up when enabled", a.post("/api/auth/totp/setup", `{}`), http.StatusBadRequest, `{"success":false,"error":"Two-factor sign-in is already on"}`)
		if stored := w.text(`SELECT totp_secret FROM users WHERE id = ?`, alice); stored != secret {
			t.Error("a refused set-up replaced the secret")
		}

		// Off again, with the password
		want(t, "disable without password", a.post("/api/auth/totp/disable", `{}`), http.StatusBadRequest, `{"success":false,"error":"Password is required"}`)
		want(t, "disable with an empty password", a.post("/api/auth/totp/disable", `{"password":""}`), http.StatusBadRequest, `{"success":false,"error":"Password is required"}`)
		want(t, "disable with a wrong password", a.post("/api/auth/totp/disable", `{"password":"wrong"}`), http.StatusBadRequest, wrongPassword)
		want(t, "disable with a number", a.post("/api/auth/totp/disable", `{"password":12345}`), http.StatusBadRequest, wrongPassword)
		want(t, "status still enabled", a.get("/api/auth/totp/status"), http.StatusOK, on)
		want(t, "disable", a.post("/api/auth/totp/disable", fmt.Sprintf(`{"password":%q}`, password)), http.StatusOK, `{"success":true}`)
		want(t, "status disabled", a.get("/api/auth/totp/status"), http.StatusOK, off)
		if left := w.text(`SELECT COALESCE(totp_secret, '') || '|' || COALESCE(totp_recovery_codes, '') FROM users WHERE id = ?`, alice); left != "|" {
			t.Errorf("secret and codes after disable: %q", left)
		}
		rows := w.audit()
		equal(t, "audit", rows[1:], []string{
			fmt.Sprintf("totp_enabled|2FA enabled|127.0.0.1|%d", alice),
			fmt.Sprintf("totp_disabled|2FA disabled|127.0.0.1|%d", alice),
		})

		// An account that is gone
		w.exec(`DELETE FROM audit_log`)
		w.exec(`DELETE FROM users WHERE id = ?`, alice)
		want(t, "set-up, account gone", a.post("/api/auth/totp/setup", `{}`), http.StatusBadRequest, `{"success":false,"error":"User not found"}`)
		want(t, "disable, account gone", a.post("/api/auth/totp/disable", `{"password":"x"}`), http.StatusNotFound, `{"success":false,"error":"User not found"}`)
		want(t, "status, account gone", a.get("/api/auth/totp/status"), http.StatusOK, off)
	})
}

// A wrong password to turn the second factor off is a failed sign-in
// attempt of the account at the address, and the account's lockout there
// refuses further tries (RV121).
func TestTOTPDisableCountsWrongPasswords(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		bob := w.addUser(user{name: "bob", totpSecret: totpSecret})
		a := w.agent()
		a.signIn("bob")
		w.exec(`UPDATE users SET totp_enabled = `+w.db.Pick("1", "TRUE")+` WHERE id = ?`, bob)
		w.exec(`DELETE FROM login_attempts`)
		want(t, "a number", a.post("/api/auth/totp/disable", `{"password":12345}`), http.StatusBadRequest, wrongPassword)
		for i := 0; i < 9; i++ {
			want(t, "a wrong password", a.post("/api/auth/totp/disable", `{"password":"wrong"}`), http.StatusBadRequest, wrongPassword)
		}
		if got := w.attempts(); len(got) != 10 || got[0] != "bob|127.0.0.1|0" || got[9] != "bob|127.0.0.1|0" {
			t.Errorf("attempts: %v", got)
		}
		res := a.post("/api/auth/totp/disable", fmt.Sprintf(`{"password":%q}`, password))
		if res.status != http.StatusTooManyRequests || !strings.Contains(res.body, `"code":"account_locked"`) || res.header.Get("Retry-After") == "" {
			t.Errorf("the right password after ten wrong ones: %d %s", res.status, res.body)
		}
		if on := w.text(`SELECT CASE WHEN `+w.db.Pick("totp_enabled = 1", "totp_enabled")+` THEN 'on' ELSE 'off' END FROM users WHERE id = ?`, bob); on != "on" {
			t.Errorf("the second factor after a refused request: %s", on)
		}
		// The sign-in of the account from that address is locked too
		res = w.agent().post("/api/auth/login", fmt.Sprintf(`{"username":"bob","password":%q}`, password))
		if res.status != http.StatusTooManyRequests {
			t.Errorf("sign-in after the wrong passwords: %d %s", res.status, res.body)
		}
	})
}

func TestTwoFactorRoutesWhenTheAuditLogFails(t *testing.T) {
	w := newWorld(t, nil, setup{})
	alice := w.addUser(user{name: "alice", totpSecret: totpSecret})
	a := w.agent()
	a.signIn("alice")
	w.exec(`DROP TABLE audit_log`)
	want(t, "enable", a.post("/api/auth/totp/enable", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusInternalServerError, serverErrorBody)
	want(t, "disable", a.post("/api/auth/totp/disable", fmt.Sprintf(`{"password":%q}`, password)), http.StatusInternalServerError, serverErrorBody)
	// Both had done their work before the entry failed
	if left := w.text(`SELECT COALESCE(totp_secret, '') FROM users WHERE id = ?`, alice); left != "" {
		t.Errorf("secret after disable: %q", left)
	}
}
