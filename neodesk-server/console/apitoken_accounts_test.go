package console

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Revoking an API token leaves the accounts it created (#621): deleting
// them is the admin's call. The token list names them, so the revoke
// dialog can, and so do the revoke's answer and its audit entry. Accounts
// made in the browser, and accounts deleted since, are not named.
func TestRevokingATokenNamesTheAccountsItCreated(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) { testRevokingATokenNamesTheAccountsItCreated(t, madeWorld(t, db)) })
}

func testRevokingATokenNamesTheAccountsItCreated(t *testing.T, w *world) {
	ctx := context.Background()
	value, id := w.makeToken("super_admin", `{"name":"script","permissions":`+allAdmin+`,"read_only":false,"expires_in_days":1}`)
	tok, browser := w.bearer(value), w.agent().signIn("super_admin")
	for _, name := range []string{"zoe", "anna", "gone"} {
		if res := tok.postJSON("/api/users", `{"username":"`+name+`","password":"Long-enough-pw-42!","role":"viewer"}`); res.status != http.StatusOK && res.status != http.StatusCreated {
			t.Fatalf("create %s with the token: %d %s", name, res.status, res.body)
		}
	}
	if res := browser.post("/api/users", `{"username":"bert","password":"Long-enough-pw-42!","role":"viewer"}`); res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("create bert in the browser: %d %s", res.status, res.body)
	}
	if _, err := w.db.Exec(ctx, `DELETE FROM users WHERE username = 'gone'`); err != nil {
		t.Fatal(err)
	}

	type named struct {
		Username string `json:"username"`
	}
	names := func(list []named) string {
		var out []string
		for _, a := range list {
			out = append(out, a.Username)
		}
		return strings.Join(out, ",")
	}
	var list struct {
		Data struct {
			Tokens []struct {
				ID       string  `json:"id"`
				Accounts []named `json:"accounts"`
			} `json:"tokens"`
		} `json:"data"`
	}
	res := browser.get("/api/panel/api-tokens")
	if err := json.Unmarshal([]byte(res.body), &list); err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, tk := range list.Data.Tokens {
		if tk.ID == id {
			got = names(tk.Accounts)
		}
	}
	if got != "anna,zoe" {
		t.Errorf("the accounts the token created: %q, want anna,zoe\n%s", got, res.body)
	}

	res = browser.do("DELETE", "/api/panel/api-tokens/"+id, "", "X-CSRF-Token", browser.csrf())
	var revoked struct {
		Data struct {
			Accounts []named `json:"accounts"`
		} `json:"data"`
	}
	if res.status != http.StatusOK || json.Unmarshal([]byte(res.body), &revoked) != nil || names(revoked.Data.Accounts) != "anna,zoe" {
		t.Errorf("revoke: %d %s, want the accounts anna and zoe", res.status, res.body)
	}
	var details string
	if err := w.db.QueryRow(ctx, `SELECT details FROM audit_log WHERE action = 'api_token_revoked' ORDER BY id DESC LIMIT 1`).Scan(&details); err != nil ||
		!strings.HasSuffix(details, ". Accounts created with it stay: anna, zoe") {
		t.Errorf("audit: %q %v", details, err)
	}
	for _, name := range []string{"anna", "zoe", "bert"} {
		var n int
		if err := w.db.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Errorf("account %s left with the token: %d %v", name, n, err)
		}
	}
}

// The notes of the accounts a token created (#621): accounts created at
// the same time are all noted, each with the time in the API's shape, and
// deleting an account takes its note with it, so the notes don't pile up
// and an id handed out again doesn't inherit one.
func TestTokenAccountNotes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) { testTokenAccountNotes(t, madeWorld(t, db)) })
}

func testTokenAccountNotes(t *testing.T, w *world) {
	ctx := context.Background()
	value, id := w.makeToken("super_admin", `{"name":"provisioning","permissions":`+allAdmin+`,"read_only":false,"expires_in_days":1}`)
	browser := w.agent().signIn("super_admin")
	names := []string{"amy", "ben", "cid", "dot"}
	statuses := make([]int, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(tok *agent) {
			defer wg.Done()
			statuses[i] = tok.postJSON("/api/users", `{"username":"`+name+`","password":"Long-enough-pw-42!","role":"viewer"}`).status
		}(w.bearer(value))
	}
	wg.Wait()
	for i, status := range statuses {
		if status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("create %s with the token: %d", names[i], status)
		}
	}

	type account struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		At       string `json:"at"`
	}
	listed := func() []account {
		t.Helper()
		var list struct {
			Data struct {
				Tokens []struct {
					ID       string    `json:"id"`
					Accounts []account `json:"accounts"`
				} `json:"tokens"`
			} `json:"data"`
		}
		res := browser.get("/api/panel/api-tokens")
		if err := json.Unmarshal([]byte(res.body), &list); err != nil {
			t.Fatalf("%v: %s", err, res.body)
		}
		for _, tk := range list.Data.Tokens {
			if tk.ID == id {
				return tk.Accounts
			}
		}
		return nil
	}
	got := listed()
	var gotNames []string
	shape := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)
	for _, a := range got {
		gotNames = append(gotNames, a.Username)
		if !shape.MatchString(a.At) {
			t.Errorf("%s: at %q, want 2026-12-02T14:03:05.123Z's shape", a.Username, a.At)
		}
	}
	if strings.Join(gotNames, ",") != "amy,ben,cid,dot" {
		t.Fatalf("the accounts created at the same time: %q, want amy,ben,cid,dot", gotNames)
	}

	notes := func() int {
		t.Helper()
		var n int
		if err := w.db.QueryRow(ctx, `SELECT COUNT(*) FROM server_config WHERE key LIKE 'token\_account\_%' ESCAPE '\'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := notes(); n != 4 {
		t.Fatalf("%d notes, want 4", n)
	}
	gone := got[1]
	if res := browser.do("DELETE", "/api/users/"+strconv.FormatInt(gone.ID, 10), "", "X-CSRF-Token", browser.csrf()); res.status != http.StatusOK {
		t.Fatalf("delete %s: %d %s", gone.Username, res.status, res.body)
	}
	if n := notes(); n != 3 {
		t.Errorf("%d notes after deleting %s, want 3: its note stays", n, gone.Username)
	}
	// An account made later with the deleted one's id isn't the token's
	if _, err := w.db.Exec(ctx, `INSERT INTO users (id, username, password_hash) VALUES (?, 'later', 'x')`, gone.ID); err != nil {
		t.Fatal(err)
	}
	gotNames = nil
	for _, a := range listed() {
		gotNames = append(gotNames, a.Username)
	}
	if strings.Join(gotNames, ",") != "amy,cid,dot" {
		t.Errorf("after the delete: %q, want amy,cid,dot", gotNames)
	}
}

// An account's page names the API token that created it (#653): name,
// hint and state, while the note exists; the token's revoke and deletion
// show as its state. An account made in the browser names none.
func TestTheUserPageNamesTheTokenThatCreatedTheAccount(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) { testUserPageNamesTheToken(t, madeWorld(t, db)) })
}

func testUserPageNamesTheToken(t *testing.T, w *world) {
	ctx := context.Background()
	value, id := w.makeToken("super_admin", `{"name":"provisioning","permissions":`+allAdmin+`,"read_only":false,"expires_in_days":1}`)
	tok, browser := w.bearer(value), w.agent().signIn("super_admin")
	if res := tok.postJSON("/api/users", `{"username":"amy","password":"Long-enough-pw-42!","role":"viewer"}`); res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("create amy with the token: %d %s", res.status, res.body)
	}
	if res := browser.post("/api/users", `{"username":"bert","password":"Long-enough-pw-42!","role":"viewer"}`); res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("create bert in the browser: %d %s", res.status, res.body)
	}
	type creator struct {
		ID, Hint, Name, At, State string
	}
	page := func(username string) *creator {
		t.Helper()
		var uid int64
		if err := w.db.QueryRow(ctx, `SELECT id FROM users WHERE username = ?`, username).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		res := browser.get("/api/users/" + strconv.FormatInt(uid, 10))
		var out struct {
			Data struct {
				CreatedWithToken *creator `json:"created_with_token"`
			} `json:"data"`
		}
		if res.status != http.StatusOK || json.Unmarshal([]byte(res.body), &out) != nil {
			t.Fatalf("page of %s: %d %s", username, res.status, res.body)
		}
		return out.Data.CreatedWithToken
	}
	got := page("amy")
	if got == nil || got.ID != id || got.Name != "provisioning" || got.Hint != "ndt_"+id+"_…" || got.State != "active" ||
		!regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`).MatchString(got.At) {
		t.Fatalf("amy's page: %+v", got)
	}
	if got := page("bert"); got != nil {
		t.Fatalf("bert was made in the browser, the page names %+v", got)
	}
	if res := browser.do("DELETE", "/api/panel/api-tokens/"+id, "", "X-CSRF-Token", browser.csrf()); res.status != http.StatusOK {
		t.Fatalf("revoke: %d %s", res.status, res.body)
	}
	if got := page("amy"); got == nil || got.Name != "provisioning" || got.State != "revoked" {
		t.Fatalf("after the revoke: %+v", got)
	}
	if _, err := w.db.Exec(ctx, `DELETE FROM admin_tokens WHERE public_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if got := page("amy"); got == nil || got.Name != "" || got.Hint != "ndt_"+id+"_…" || got.State != "deleted" {
		t.Fatalf("after the token is gone: %+v", got)
	}
}
