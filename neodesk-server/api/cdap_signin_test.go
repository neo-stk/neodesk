package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cdap"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// signInRules gives accounts the sign-in rules the web console keeps.
type signInRules struct {
	db.Database
	rules map[int64]db.AccountSignInRules
}

func (d signInRules) AccountSignInRules(userID int64) (db.AccountSignInRules, error) {
	return d.rules[userID], nil
}

// cdapPort starts a CDAP port beside srv and returns how a device talks to
// it.
func cdapPort(t *testing.T, srv *Server, database db.Database) (dial func() (send func(typ string, payload any) cdap.Message)) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.CDAPPort = freePort(t)
	gw := cdap.New(cfg, database, peer.NewMap(), eventsModule.NewBus())
	gw.SetJWTManager(srv.jwtManager)
	srv.SetCDAPGateway(gw)
	if err := gw.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	return func() func(string, any) cdap.Message {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		t.Cleanup(cancel)
		conn, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/cdap", cfg.CDAPPort), &websocket.DialOptions{Subprotocols: []string{"cdap-v1"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		return func(typ string, payload any) cdap.Message {
			t.Helper()
			raw, _ := json.Marshal(payload)
			msg, _ := json.Marshal(cdap.Message{Type: typ, Payload: raw})
			if err := conn.Write(ctx, websocket.MessageText, msg); err != nil {
				return cdap.Message{Type: "closed"}
			}
			_, answer, err := conn.Read(ctx)
			if err != nil {
				return cdap.Message{Type: "closed"}
			}
			var out cdap.Message
			if err := json.Unmarshal(answer, &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
}

// TestCDAPPasswordSignIn: a password signs an account in on the CDAP port
// by the rules of the API's own sign-in, and the token it gets there is no
// sign-in to the API.
func TestCDAPPasswordSignIn(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("cdap-signin-test-secret-0123456789", time.Hour))
	dial := cdapPort(t, srv, database)
	rules := map[int64]db.AccountSignInRules{}
	srv.db = signInRules{database, rules}
	secret := auth.GenerateTOTPSecret()
	for _, u := range []db.User{
		{Username: "plain"}, {Username: "sso", AuthProvider: db.AuthProviderOIDC}, {Username: "code", TOTPSecret: secret, TOTPEnabled: true},
		{Username: "gone"}, {Username: "fresh"}, {Username: "key"},
	} {
		u.Role, u.PasswordHash = auth.RoleGlobalAdmin, mustHash(t, "right-password-1")
		if err := database.CreateUser(&u); err != nil {
			t.Fatal(err)
		}
		if u.TOTPEnabled {
			if err := database.UpdateUser(&u); err != nil {
				t.Fatal(err)
			}
		}
		switch u.Username {
		case "gone":
			if err := database.SetUserDisabled(u.ID, true); err != nil {
				t.Fatal(err)
			}
		case "fresh":
			rules[u.ID] = db.AccountSignInRules{MustChangePassword: true}
		case "key":
			rules[u.ID] = db.AccountSignInRules{Passkeys: 1}
		}
	}
	signIn := func(name, code string) cdap.Message {
		t.Helper()
		return dial()("auth", cdap.AuthPayload{Method: "user_password", Username: name, Password: "right-password-1", TOTPCode: code, DeviceID: "plc-1"})
	}
	refused := func(name, code, why string) {
		t.Helper()
		if m := signIn(name, code); m.Type != "error" || !strings.Contains(string(m.Payload), why) {
			t.Errorf("%s: %s %s, want an error with %q", name, m.Type, m.Payload, why)
		}
	}
	refused("sso", "", "single sign-on")
	refused("gone", "", "disabled")
	refused("fresh", "", "new password")
	refused("key", "", "passkey")
	refused("code", "", "2fa_required")
	refused("code", "000000", "invalid 2FA code")

	now, err := auth.ComputeTOTP(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m := signIn("code", now); m.Type != "auth_result" {
		t.Errorf("with a code: %s %s", m.Type, m.Payload)
	}
	m := signIn("plain", "")
	var result cdap.AuthResult
	if err := json.Unmarshal(m.Payload, &result); err != nil || m.Type != "auth_result" || result.Token == "" {
		t.Fatalf("the right password: %s %s", m.Type, m.Payload)
	}
	if status, body := listenerCall(t, srv, http.MethodGet, "/api/auth/me", "", bearer(result.Token)); status != http.StatusUnauthorized {
		t.Errorf("the port's token at the API: %d %s, want 401", status, body)
	}

	for key, name := range map[string]string{configRequireTwoFactor: "two-factor", configPasswordSignInOff: "turned off"} {
		if err := database.SetConfig(key, "true"); err != nil {
			t.Fatal(err)
		}
		refused("plain", "", name)
		if err := database.SetConfig(key, ""); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCDAPCountsWrongCodesWithTheOtherSignIns: a wrong two-factor code on
// the CDAP port takes one of the account's auth.MaxWrongCodes, a right one
// none. With all of them taken no code is checked there; another account
// signs in as before.
func TestCDAPCountsWrongCodesWithTheOtherSignIns(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("cdap-codes-test-secret-0123456789", time.Hour))
	dial := cdapPort(t, srv, database)
	for _, name := range []string{"anna", "bert"} {
		u := &db.User{Username: name, Role: auth.RoleGlobalAdmin, PasswordHash: mustHash(t, "right-password-1"), TOTPSecret: auth.GenerateTOTPSecret(), TOTPEnabled: true}
		if err := database.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		if err := database.UpdateUser(u); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(name, code string) string {
		t.Helper()
		m := dial()("auth", cdap.AuthPayload{Method: "user_password", Username: name, Password: "right-password-1", TOTPCode: code, DeviceID: "plc-" + name})
		return m.Type + " " + string(m.Payload)
	}
	wrong := "000000"
	if codeOf(t, database, "anna") == wrong {
		wrong = "000001"
	}
	if got := signIn("anna", codeOf(t, database, "anna")); !strings.HasPrefix(got, "auth_result") {
		t.Fatalf("a right code: %s", got)
	}
	if got := signIn("anna", wrong); !strings.Contains(got, "invalid 2FA code") {
		t.Fatalf("a wrong code: %s", got)
	}
	anna, err := database.GetUser("anna")
	if err != nil {
		t.Fatal(err)
	}
	left := 0
	for ; left <= auth.MaxWrongCodes; left++ {
		if _, err := srv.WrongCodes().Try(context.Background(), anna.ID); err != nil {
			break
		}
	}
	if left != auth.MaxWrongCodes-1 {
		t.Errorf("%d wrong codes left after one on the CDAP port, want %d", left, auth.MaxWrongCodes-1)
	}
	if got := signIn("anna", codeOf(t, database, "anna")); !strings.Contains(got, "too many wrong two-factor codes") {
		t.Errorf("a code with none left: %s", got)
	}
	if got := signIn("bert", codeOf(t, database, "bert")); !strings.HasPrefix(got, "auth_result") {
		t.Errorf("another account's code: %s", got)
	}
}

// TestCDAPTokenRefreshChecksTheSignIn: a connection gets a new token while
// its credential is good, and ends once it isn't.
func TestCDAPTokenRefreshChecksTheSignIn(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("cdap-refresh-test-secret-0123456789", time.Hour))
	dial := cdapPort(t, srv, database)
	user := &db.User{Username: "anna", Role: auth.RoleGlobalAdmin, PasswordHash: mustHash(t, "right-password-1")}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermEnrollmentApprove, true); err != nil {
		t.Fatal(err)
	}
	end := map[string]func(){
		"user_password": func() {
			if err := database.SetUserDisabled(user.ID, true); err != nil {
				t.Fatal(err)
			}
		},
		"api_key": func() {
			keys, err := database.ListAPIKeys()
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				if err := database.DeleteAPIKey(k.ID); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
	for method, over := range end {
		send := dial()
		m := send("auth", cdap.AuthPayload{Method: method, Username: "anna", Password: "right-password-1", Key: testOperatorKey, DeviceID: "plc-" + method[:3]})
		if m.Type != "auth_result" {
			t.Fatalf("%s: %s %s", method, m.Type, m.Payload)
		}
		manifest := map[string]any{"manifest": map[string]any{"version": "1.0", "device": map[string]any{"name": "PLC", "type": "scada"}, "widgets": []any{}}}
		if m := send("register", manifest); m.Type != "registered" {
			t.Fatalf("%s: register: %s %s", method, m.Type, m.Payload)
		}
		if m := send("token_refresh", map[string]any{}); m.Type != "token_refreshed" {
			t.Errorf("%s: refresh: %s %s", method, m.Type, m.Payload)
		}
		over()
		if m := send("token_refresh", map[string]any{}); m.Type != "error" || !strings.Contains(string(m.Payload), "has ended") {
			t.Errorf("%s: refresh once it ended: %s %s", method, m.Type, m.Payload)
		}
		if m := send("token_refresh", map[string]any{}); m.Type != "closed" {
			t.Errorf("%s: the connection goes on: %s %s", method, m.Type, m.Payload)
		}
	}
}
