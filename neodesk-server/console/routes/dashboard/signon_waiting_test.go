package dashboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The server status counts the accounts that need an email address before
// they can sign in with single sign-on: for each caller those they may
// change, until the address is entered or the provider sends user names.
func TestServerStatusCountsAccountsWaitingForAnAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		gdb := storetest.GoServer(t, sdb)
		w := routetest.New(t, routetest.Options{DB: sdb, Data: gdb,
			API: http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				rw.Header().Set("Content-Type", "application/json")
				_, _ = rw.Write([]byte(`{"status":"ok"}`))
			}),
			Config: func(cfg *config.Config) { cfg.APIURL = "http://127.0.0.1:21114/api" },
		})
		for id, account := range map[int64][3]string{
			21: {"anna", "viewer", db.AuthProviderOIDC},
			22: {"bert", "super_admin", db.AuthProviderSCIM},
		} {
			if _, err := sdb.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role, auth_provider) VALUES (?, ?, 'x', ?, ?)`,
				id, account[0], account[1], account[2]); err != nil {
				t.Fatal(err)
			}
		}
		if err := gdb.SetConfig("oidc.enabled", "true"); err != nil {
			t.Fatal(err)
		}
		browsers := map[string]*routetest.Agent{}
		waiting := func(when, role string, want int) {
			t.Helper()
			if browsers[role] == nil {
				browsers[role] = w.As(role)
			}
			res := browsers[role].Do(http.MethodGet, "/api/server/status", "")
			var out struct {
				Data struct {
					Waiting int `json:"signon_accounts_waiting_count"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(res.Body), &out); err != nil || res.Status != http.StatusOK {
				t.Fatalf("%s: %d %s", when, res.Status, res.Body)
			}
			if out.Data.Waiting != want || want == 0 && strings.Contains(res.Body, "signon_accounts_waiting_count") {
				t.Errorf("%s, %s: %s, want %d", when, role, res.Body, want)
			}
		}

		waiting("a provider that sends user names", "super_admin", 0)
		if err := db.NoteSignOnByAddress(gdb, true); err != nil {
			t.Fatal(err)
		}
		waiting("no user names", "super_admin", 2)
		waiting("no user names", "global_admin", 1)
		waiting("no user names", "operator", 0)
		if res := browsers["super_admin"].Do(http.MethodPatch, "/api/users/21", `{"email":"anna@one.example"}`); res.Status != http.StatusOK {
			t.Fatalf("enter the address: %d %s", res.Status, res.Body)
		}
		waiting("an address entered", "super_admin", 1)
		waiting("an address entered", "global_admin", 0)
		if err := db.NoteSignOnByAddress(gdb, false); err != nil {
			t.Fatal(err)
		}
		waiting("user names again", "super_admin", 0)
	})
}
