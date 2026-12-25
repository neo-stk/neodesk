package users_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	serverconfig "github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// identityProvider is an OpenID Connect provider that signs in whom next
// names. The server never fetches from a loopback address, so it listens on
// a private one of this machine.
type identityProvider struct {
	base string
	next map[string]any
}

func newIdentityProvider(t *testing.T) *identityProvider {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.To4() == nil || !ipNet.IP.IsPrivate() {
			continue
		}
		listener, err := net.Listen("tcp", net.JoinHostPort(ipNet.IP.String(), "0"))
		if err != nil {
			continue
		}
		p := &identityProvider{base: "http://" + listener.Addr().String()}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			payload, _ := json.Marshal(p.next)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "access", "id_token": "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig",
			})
		}))
		_ = srv.Listener.Close()
		srv.Listener = listener
		srv.Start()
		t.Cleanup(srv.Close)
		return p
	}
	t.Skip("this machine has no private address for the identity provider")
	return nil
}

// An account of single sign-on without a confirmed address is refused, and
// the refusal is in the audit log. Once an admin gave the address on the
// Users page, the person is back in the same account.
func TestSignOnAfterAnAdminGaveTheAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		idp := newIdentityProvider(t)
		gdb := storetest.GoServer(t, sdb)
		for key, value := range map[string]string{
			"oidc.enabled": "true", "oidc.auto_discovery": "false", "oidc.allow_signup": "false", "oidc.client_id": "console",
			"oidc.issuer_url": idp.base, "oidc.authorization_url": idp.base + "/authorize", "oidc.token_url": idp.base + "/token",
			"oidc.redirect_url": "https://desk.example/api/auth/oidc/callback", "oidc.allowed_private_cidrs": strings.Split(strings.TrimPrefix(idp.base, "http://"), ":")[0],
		} {
			if err := gdb.SetConfig(key, value); err != nil {
				t.Fatal(err)
			}
		}
		log := audit.NewLogger("")
		srv := api.New(serverconfig.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
		srv.SetAuditLogger(log)
		srv.SetJWTManager(auth.NewJWTManager("0123456789abcdef0123456789abcdef", time.Hour))
		srv.InitOIDC()
		lang, err := filepath.Abs(filepath.Join("..", "..", "static", "files", "lang"))
		if err != nil {
			t.Fatal(err)
		}
		w := routetest.New(t, routetest.Options{DB: sdb, API: srv.InternalHandler(), Config: func(cfg *config.Config) { cfg.LangDir = lang }})
		admin := w.As("admin")
		viewer := routetest.RoleIDs["viewer"]
		setColumn(t, w, viewer, "username", "anna")
		setColumn(t, w, viewer, "auth_provider", "oidc")

		get := func(target string) *url.URL {
			t.Helper()
			rec := httptest.NewRecorder()
			srv.ListenerHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
			to, err := url.Parse(rec.Header().Get("Location"))
			if err != nil || rec.Code != http.StatusFound {
				t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body)
			}
			return to
		}
		signOn := func(address string) (errCode, account string) {
			t.Helper()
			start := get("/api/auth/oidc/authorize").Query()
			idp.next = map[string]any{"iss": idp.base, "aud": "console", "sub": "7", "nonce": start.Get("nonce"), "email": address, "email_verified": true}
			end := get("/api/auth/oidc/callback?code=x&state=" + url.QueryEscape(start.Get("state")))
			errCode = end.Query().Get("error")
			action := audit.ActionAuthLogin
			if errCode != "" {
				action = audit.ActionAuthLoginFailed
			}
			entries := log.RecentByAction(action, 1)
			if len(entries) != 1 || entries[0].Details["method"] != "oidc" || entries[0].Details["reason"] != errCode {
				t.Fatalf("%s: audit entries %+v", address, entries)
			}
			return errCode, entries[0].Target
		}
		refused := func(when, address string) {
			t.Helper()
			if errCode, account := signOn(address); errCode != "oidc_address" || account != "anna" {
				t.Errorf("%s: %q, account %q", when, errCode, account)
			}
		}
		signsIn := func(when, address string) {
			t.Helper()
			if errCode, account := signOn(address); errCode != "" || account != "anna" {
				t.Errorf("%s: %q, account %q", when, errCode, account)
			}
		}
		give := func(address string) {
			t.Helper()
			if got := admin.Do("PATCH", "/api/users/6", `{"email":"`+address+`"}`); got.Status != http.StatusOK {
				t.Fatalf("giving %s: %d %s", address, got.Status, got.Body)
			}
		}

		refused("without an address", "anna@one.example")
		give("anna@one.example")
		signsIn("with the address given", "anna@one.example")

		refused("after a change at the provider", "anna@two.example")
		give("berg@three.example")
		signsIn("with another name and domain", "berg@three.example")

		if err := gdb.StoreSignOn(viewer, "anna@four.example", false, ""); err != nil {
			t.Fatal(err)
		}
		refused("with an unverified address", "anna@four.example")
		if got := admin.Do("PATCH", "/api/users/6", `{"role":"viewer"}`); got.Status != http.StatusOK {
			t.Fatalf("another change: %d %s", got.Status, got.Body)
		}
		refused("after a change of something else", "anna@four.example")
		give("anna@four.example")
		signsIn("with the same address given again", "anna@four.example")

		// The note on the address ends with the account
		if err := gdb.StoreSignOn(viewer, "anna@five.example", false, ""); err != nil {
			t.Fatal(err)
		}
		if got := admin.Do("DELETE", "/api/users/6", ""); got.Status != http.StatusOK {
			t.Fatalf("delete: %d %s", got.Status, got.Body)
		}
		var notes int
		if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM server_config WHERE key = ?`, db.SignOnAddressKey(viewer)).Scan(&notes); err != nil || notes != 0 {
			t.Errorf("notes of the deleted account: %d, %v", notes, err)
		}
	})
}
