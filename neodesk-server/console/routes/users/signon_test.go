package users_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cli"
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

// signOnServer is an API server whose people sign in at an identityProvider.
type signOnServer struct {
	t   *testing.T
	srv *api.Server
	log *audit.Logger
	idp *identityProvider
	// account is the one signsIn and refused expect
	account string
	// person is the provider's id of who signs in, "" for a provider that
	// gives none
	person string
}

func newSignOnServer(t *testing.T, database db.Database) *signOnServer {
	t.Helper()
	idp := newIdentityProvider(t)
	for key, value := range map[string]string{
		"oidc.enabled": "true", "oidc.auto_discovery": "false", "oidc.allow_signup": "false", "oidc.client_id": "console",
		"oidc.issuer_url": idp.base, "oidc.authorization_url": idp.base + "/authorize", "oidc.token_url": idp.base + "/token",
		"oidc.redirect_url": "https://desk.example/api/auth/oidc/callback", "oidc.allowed_private_cidrs": strings.Split(strings.TrimPrefix(idp.base, "http://"), ":")[0],
	} {
		if err := database.SetConfig(key, value); err != nil {
			t.Fatal(err)
		}
	}
	s := &signOnServer{t: t, srv: api.New(serverconfig.DefaultConfig(), database, peer.NewMap(), nil, "test"), log: audit.NewLogger(""), idp: idp, account: "anna"}
	s.srv.SetAuditLogger(s.log)
	s.srv.SetJWTManager(auth.NewJWTManager("0123456789abcdef0123456789abcdef", time.Hour))
	s.srv.InitOIDC()
	return s
}

func (s *signOnServer) get(target string) *url.URL {
	s.t.Helper()
	rec := httptest.NewRecorder()
	s.srv.ListenerHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	to, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound {
		s.t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body)
	}
	return to
}

// signOn signs in with the address and answers the error code and the
// account the audit log names.
func (s *signOnServer) signOn(address string) (errCode, account string) {
	s.t.Helper()
	start := s.get("/api/auth/oidc/authorize").Query()
	s.idp.next = map[string]any{"iss": s.idp.base, "aud": "console", "nonce": start.Get("nonce"), "email": address, "email_verified": true}
	if s.person != "" {
		s.idp.next["sub"] = s.person
	}
	end := s.get("/api/auth/oidc/callback?code=x&state=" + url.QueryEscape(start.Get("state")))
	errCode = end.Query().Get("error")
	action := audit.ActionAuthLogin
	if errCode != "" {
		action = audit.ActionAuthLoginFailed
	}
	entries := s.log.RecentByAction(action, 1)
	if len(entries) != 1 || entries[0].Details["method"] != "oidc" || entries[0].Details["reason"] != errCode {
		s.t.Fatalf("%s: audit entries %+v", address, entries)
	}
	return errCode, entries[0].Target
}

func (s *signOnServer) refused(when, address string) {
	s.t.Helper()
	if errCode, account := s.signOn(address); errCode != "oidc_address" || account != s.account {
		s.t.Errorf("%s: %q, account %q", when, errCode, account)
	}
}

func (s *signOnServer) signsIn(when, address string) {
	s.t.Helper()
	if errCode, account := s.signOn(address); errCode != "" || account != s.account {
		s.t.Errorf("%s: %q, account %q", when, errCode, account)
	}
}

// A server that never had its console: the address entered with the server's
// command lets the person in.
func TestSignOnAfterTheServersCommand(t *testing.T) {
	check := func(t *testing.T, dsn string, env map[string]string) {
		database, err := db.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close() })
		if err := database.Migrate(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"anna", "bert", "cora"} {
			if err := database.CreateUser(&db.User{Username: name, PasswordHash: "x", Role: auth.RoleViewer, AuthProvider: db.AuthProviderOIDC}); err != nil {
				t.Fatal(err)
			}
		}
		s := newSignOnServer(t, database)
		s.person = "a"
		s.refused("before the command", "anna@one.example")
		command := func(args ...string) {
			t.Helper()
			var out bytes.Buffer
			if status := cli.SignOnAddress(args, cli.Env{Stdout: &out, Stderr: &out, Getenv: func(k string) string { return env[k] }}); status != 0 {
				t.Fatalf("%q: %d %q", args, status, out.String())
			}
		}
		command("anna", "Anna@one.example")
		s.signsIn("after the command", "anna@one.example")
		s.signsIn("once more", "anna@one.example")
		s.person = "x"
		s.refused("somebody with another address", "anna@two.example")

		s.account, s.person = "bert", "b"
		s.refused("before the command for a domain", "bert@one.example")
		command("cora", "cora@two.example")
		command("--domain", "one.example", "--dry-run")
		command("--domain", "one.example")
		s.signsIn("after the command for a domain", "bert@one.example")
		s.signsIn("after the address changed at the provider", "berg@two.example")
		command("bert", "owner@one.example")
		if errCode, _ := s.signOn("berg@two.example"); errCode == "" {
			t.Error("the person before signs in after the address of another was entered")
		}
		s.person = "o"
		s.signsIn("the one whose address was entered", "owner@one.example")
		s.person = "x"
		s.refused("somebody with an address of another domain", "bert@two.example")
		s.account, s.person = "cora", "c"
		s.signsIn("the account of another domain", "cora@two.example")
		s.person = "x"
		s.refused("somebody with an address of this domain", "cora@one.example")
	}
	t.Run("SQLite", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "db_v2.sqlite3")
		check(t, file, map[string]string{"DB_PATH": file, "CONSOLE_DIR": t.TempDir()})
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		var schema string
		if err := storetest.Postgres(t).QueryRow(context.Background(), `SELECT current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
		dsn, err := url.Parse(os.Getenv(storetest.PostgresEnv))
		if err != nil {
			t.Fatal(err)
		}
		q := dsn.Query()
		q.Set("search_path", schema)
		dsn.RawQuery = q.Encode()
		check(t, dsn.String(), map[string]string{"DATABASE_URL": dsn.String(), "CONSOLE_DIR": t.TempDir()})
	})
}

// An account of single sign-on without a confirmed address is refused, and
// the refusal is in the audit log. Once an admin gave the address on the
// Users page, the person is back in the same account. The provider gives no
// id of the person here, so every sign-on goes by the address.
func TestSignOnAfterAnAdminGaveTheAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		gdb := storetest.GoServer(t, sdb)
		s := newSignOnServer(t, gdb)
		lang, err := filepath.Abs(filepath.Join("..", "..", "static", "files", "lang"))
		if err != nil {
			t.Fatal(err)
		}
		w := routetest.New(t, routetest.Options{DB: sdb, API: s.srv.InternalHandler(), Config: func(cfg *config.Config) { cfg.LangDir = lang }})
		admin := w.As("admin")
		viewer := routetest.RoleIDs["viewer"]
		setColumn(t, w, viewer, "username", "anna")
		setColumn(t, w, viewer, "auth_provider", "oidc")

		give := func(address string) {
			t.Helper()
			if got := admin.Do("PATCH", "/api/users/6", `{"email":"`+address+`"}`); got.Status != http.StatusOK {
				t.Fatalf("giving %s: %d %s", address, got.Status, got.Body)
			}
		}

		s.refused("without an address", "anna@one.example")
		give("anna@one.example")
		s.signsIn("with the address given", "anna@one.example")

		s.refused("after a change at the provider", "anna@two.example")
		give("berg@three.example")
		s.signsIn("with another name and domain", "berg@three.example")

		if err := gdb.StoreSignOn(viewer, "anna@four.example", false, ""); err != nil {
			t.Fatal(err)
		}
		s.refused("with an unverified address", "anna@four.example")
		if got := admin.Do("PATCH", "/api/users/6", `{"role":"viewer"}`); got.Status != http.StatusOK {
			t.Fatalf("another change: %d %s", got.Status, got.Body)
		}
		s.refused("after a change of something else", "anna@four.example")
		give("anna@four.example")
		s.signsIn("with the same address given again", "anna@four.example")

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
