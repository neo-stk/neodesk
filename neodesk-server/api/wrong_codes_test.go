package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// callFrom sends a request to the listener from an address of its own per
// number, so no limit per address is reached.
func callFrom(srv *Server, n int, path string, body map[string]string) (int, map[string]any) {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("203.0.113.%d:40000", n)
	rec := httptest.NewRecorder()
	srv.ListenerHandler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func codeOf(t *testing.T, database db.Database, name string) string {
	t.Helper()
	user, err := database.GetUser(name)
	if err != nil || user == nil {
		t.Fatalf("account %s: %v", name, err)
	}
	code, err := auth.ComputeTOTP(user.TOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// The wrong two-factor codes of an account count together over all
// addresses and both sign-ins of the API port. After auth.MaxWrongCodes no
// further code of it is checked; other accounts sign in as before.
func TestWrongCodesCountPerAccountOverAllAddresses(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("wrong-codes-test-secret-0123456789", time.Hour))
	createClientLoginTestUser(t, database, "anna", "correct-password", true)
	createClientLoginTestUser(t, database, "bert", "correct-password", true)
	from := 0
	pending := func(name string) string {
		from++
		status, out := callFrom(srv, from, "/api/login", map[string]string{"username": name, "password": "correct-password", "id": "test", "uuid": "test"})
		secret, _ := out["secret"].(string)
		if status != http.StatusOK || secret == "" {
			t.Fatalf("password of %s: %d %v", name, status, out)
		}
		return secret
	}
	code := func(name, code, secret string) int {
		from++
		status, _ := callFrom(srv, from, "/api/login", map[string]string{"username": name, "verificationCode": code, "secret": secret, "id": "test", "uuid": "test"})
		return status
	}
	wrong := "000000"
	if codeOf(t, database, "anna") == wrong {
		wrong = "000001"
	}
	secret := ""
	for i := range auth.MaxWrongCodes {
		if i%4 == 0 {
			secret = pending("anna")
		}
		if status := code("anna", wrong, secret); status != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d, want 401", i+1, status)
		}
	}
	if status := code("anna", codeOf(t, database, "anna"), secret); status != http.StatusTooManyRequests {
		t.Errorf("a code after %d wrong ones: %d, want 429", auth.MaxWrongCodes, status)
	}
	from++
	_, out := callFrom(srv, from, "/api/auth/login", map[string]string{"username": "anna", "password": "correct-password"})
	partial, _ := out["partial_token"].(string)
	from++
	if status, out := callFrom(srv, from, "/api/auth/login/2fa", map[string]string{"partial_token": partial, "code": codeOf(t, database, "anna")}); partial == "" || status != http.StatusTooManyRequests ||
		!strings.HasPrefix(fmt.Sprint(out["error"]), "Too many wrong two-factor codes, no more until ") {
		t.Errorf("a code at the other sign-in: %d %v, want 429 and the time", status, out)
	}
	if status := code("bert", codeOf(t, database, "bert"), pending("bert")); status != http.StatusOK {
		t.Errorf("another account's right code: %d, want 200", status)
	}
}

// The wrong codes of seven days are in the database. With
// auth.MaxWrongCodesWeek of them no code is checked, the audit log says
// until when, and a new password starts the count anew.
func TestWrongCodesOfAWeekAreKeptInTheDatabase(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("wrong-codes-test-secret-0123456789", time.Hour))
	createClientLoginTestUser(t, database, "anna", "correct-password", true)
	anna, err := database.GetUser("anna")
	if err != nil {
		t.Fatal(err)
	}
	signIn := func(n int, password string) (int, string) {
		_, out := callFrom(srv, n, "/api/login", map[string]string{"username": "anna", "password": password, "id": "test", "uuid": "test"})
		secret, _ := out["secret"].(string)
		status, _ := callFrom(srv, n, "/api/login", map[string]string{"username": "anna", "verificationCode": codeOf(t, database, "anna"), "secret": secret, "id": "test", "uuid": "test"})
		return status, secret
	}
	kept := func() string {
		value, err := database.GetConfig(db.WrongCodesKey(anna.ID))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if status, _ := signIn(1, "correct-password"); status != http.StatusOK || kept() != "" {
		t.Fatalf("a right code: %d, kept %q, want 200 and nothing kept", status, kept())
	}
	var times []string
	oldest := time.Now().Add(-6 * 24 * time.Hour)
	for i := range auth.MaxWrongCodesWeek {
		times = append(times, fmt.Sprint(oldest.Add(time.Duration(i)*time.Hour).Unix()))
	}
	if err := database.SetConfig(db.WrongCodesKey(anna.ID), strings.Join(times, ",")); err != nil {
		t.Fatal(err)
	}
	if status, secret := signIn(2, "correct-password"); secret == "" || status != http.StatusTooManyRequests {
		t.Errorf("the right code after %d wrong ones in six days: %d, want 429", auth.MaxWrongCodesWeek, status)
	}
	until := httpx.ISOTime(time.Unix(oldest.Unix(), 0).Add(auth.WrongCodeWeek))
	found := false
	for _, e := range srv.auditLog.RecentByAction(audit.ActionAuthLoginFailed, 10) {
		found = found || strings.Contains(fmt.Sprint(e), until)
	}
	if !found {
		t.Errorf("no audit entry says that codes are checked again at %s", until)
	}
	hash, err := auth.HashPassword("another-password")
	if err != nil {
		t.Fatal(err)
	}
	if anna, err = database.GetUser("anna"); err != nil {
		t.Fatal(err)
	}
	anna.PasswordHash = hash
	if err := database.UpdateUser(anna); err != nil {
		t.Fatal(err)
	}
	if status, _ := signIn(3, "another-password"); status != http.StatusOK {
		t.Errorf("the right code after a new password: %d, want 200", status)
	}
}

// Wrong passwords for a name, from other addresses, don't keep its owner
// from giving the code once the password was right.
func TestWrongPasswordsLeaveTheCodeStepOpen(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("wrong-codes-test-secret-0123456789", time.Hour))
	createClientLoginTestUser(t, database, "anna", "correct-password", true)
	_, out := callFrom(srv, 1, "/api/auth/login", map[string]string{"username": "anna", "password": "correct-password"})
	for i := range 30 {
		callFrom(srv, 10+i, "/api/auth/login", map[string]string{"username": "anna", "password": "wrong-password"})
	}
	partial, _ := out["partial_token"].(string)
	if status, out := callFrom(srv, 1, "/api/auth/login/2fa", map[string]string{"partial_token": partial, "code": codeOf(t, database, "anna")}); status != http.StatusOK {
		t.Errorf("the owner's code: %d %v, want 200", status, out)
	}
}

// Failed organization sign-ins count for the name in its organization,
// whatever address they come from.
func TestOrganizationSignInCountsPerAccount(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("wrong-codes-test-secret-0123456789", time.Hour))
	now := httpx.TimeOf(time.Now().UTC())
	for _, id := range []string{"org-a", "org-b"} {
		if err := database.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateOrgUser(&db.OrgUser{ID: "ou-" + id, OrgID: id, Username: "anna", Role: db.OrgRoleUser, PasswordHash: mustHash(t, "correct-password"), CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(n int, org, password string) int {
		status, _ := callFrom(srv, n, "/api/org/login", map[string]string{"org_id": org, "username": "anna", "password": password})
		return status
	}
	for n := 1; n <= 5; n++ {
		if status := signIn(n, "org-a", "wrong-password"); status != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d, want 401", n, status)
		}
	}
	if status := signIn(6, "org-a", "wrong-password"); status != http.StatusTooManyRequests {
		t.Errorf("wrong password 6 from another address: %d, want 429", status)
	}
	if status := signIn(7, "org-b", "correct-password"); status != http.StatusOK {
		t.Errorf("the same name in another organization: %d, want 200", status)
	}
}
