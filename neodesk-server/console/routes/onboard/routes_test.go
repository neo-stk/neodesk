package onboard_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
)

var roleIDs = map[string]int64{
	"admin": 1, "super_admin": 2, "server_admin": 3, "global_admin": 4,
	"operator": 5, "viewer": 6, "guest_issuer": 7,
}

// serverKeys are the key pair of a server, and serverKey is the public one,
// which the key file of every world has. A world's running server has none
// until a test sets it.
var (
	serverKeys = func() *crypto.KeyPair {
		private := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
		return &crypto.KeyPair{PrivateKey: private, PublicKey: private.Public().(ed25519.PublicKey)}
	}()
	serverKey = serverKeys.PublicKeyBase64()
)

// world is a console with its API server on one database, the client
// packages in a folder, and a browser per role.
type world struct {
	t     *testing.T
	db    *store.DB
	gdb   db.Database
	deps  *kit.Deps
	front *httptest.Server
	// blocklist is the API server's
	blocklist *security.Blocklist
	// api is the API server's listener, where devices register
	api http.Handler
	// apiSrv is the API server itself, for its clock
	apiSrv *api.Server
}

// newWorld starts a console on sdb. more is environment of the console, name
// and value in turn.
func newWorld(t *testing.T, sdb *store.DB, more ...string) *world {
	t.Helper()
	ctx := context.Background()
	for role, id := range roleIDs {
		if _, err := sdb.Exec(ctx, "INSERT INTO users (id, username, password_hash, role) VALUES (?, ?, 'x', ?)", id, "e2e_"+role, role); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	if _, err := sdb.Exec(ctx, "UPDATE users SET first_name = 'Olga', last_name = 'Operator' WHERE id = 5"); err != nil {
		t.Fatal(err)
	}
	gdb := storetest.GoServer(t, sdb)
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	// The relay's live sessions are the shared registry's, which a test
	// fills with relay.AuthorizeRelayPairForSession and two claims
	apiSrv := api.New(cfg, gdb, peer.NewMap(), relay.New(cfg), "test")
	bl := security.NewBlocklist()
	apiSrv.SetBlocklist(bl)

	packages := t.TempDir()
	for name, data := range map[string]string{
		"neodesk-1.4.6-windows-x86_64.exe":           "windows exe",
		"neodesk-1.4.6-linux-x86_64.deb":             "debian package",
		"neodesk-1.4.6-linux-x86_64-portable.tar.gz": "portable tar",
	} {
		if err := os.WriteFile(filepath.Join(packages, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "id_ed25519.pub"), []byte(serverKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"SESSION_SECRET":             "onboard-secret-0123456789abcdef0123456789abcdef",
		"NEODESK_CLIENT_RELEASE_DIR": packages,
	}
	for i := 0; i+1 < len(more); i += 2 {
		env[more[i]] = more[i+1]
	}
	// The app's requests come through a proxy on loopback, which names the
	// scheme (X-Forwarded-Proto), as on a console behind a reverse proxy
	trust, err := httpx.ParseTrustProxy("loopback")
	if err != nil {
		t.Fatal(err)
	}
	ccfg := &consoleconfig.Config{
		Host: "127.0.0.1", NodeEnv: "development", DataDir: data,
		UploadsDir: filepath.Join(data, "uploads"), LangDir: filepath.Join("..", "..", "static", "files", "lang"),
		WebUIDir: filepath.Join(data, "no-build"), DefaultLanguage: "en",
		PubKeyPath: filepath.Join(data, "id_ed25519.pub"),
		Getenv:     func(key string) string { return env[key] },
		TrustProxy: trust,
	}
	s, err := console.New(ctx, console.Options{Config: ccfg, Store: sdb, API: apiSrv.InternalHandler(), Roles: gdb})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	d := s.Deps()
	s.Router().Get("/__test/signin/{role}", func(rw http.ResponseWriter, r *http.Request) {
		role := r.PathValue("role")
		sess := kit.Session(r)
		_ = sess.Regenerate()
		if _, err := sess.Establish(session.User{ID: roleIDs[role], Username: "e2e_" + role, Role: role}, d.Sessions.ClientMeta(r, "")); err != nil {
			t.Errorf("establish: %v", err)
		}
		kit.OK(rw, r, nil)
	})
	s.Router().Get("/__test/token", func(rw http.ResponseWriter, r *http.Request) {
		kit.JSON(rw, r, http.StatusOK, map[string]string{"token": kit.CSRFToken(r)})
	})
	w := &world{t: t, db: sdb, gdb: gdb, deps: d, front: httptest.NewServer(s), blocklist: bl, api: apiSrv.ListenerHandler(), apiSrv: apiSrv}
	t.Cleanup(w.front.Close)
	return w
}

type answer struct {
	status int
	header http.Header
	body   string
}

func (a answer) json(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(a.body), &out); err != nil {
		t.Fatalf("not JSON: %v: %s", err, a.body)
	}
	return out
}

// browser keeps one role's cookies and CSRF token.
type browser struct {
	w       *world
	cookies map[string]string
	token   string
	// ip is the client address the requests come from (X-Forwarded-For
	// is not trusted, so each browser here is the test's loopback).
	headers map[string]string
}

func (w *world) browser(role string) *browser {
	b := &browser{w: w, cookies: map[string]string{}, headers: map[string]string{}}
	if role != "" {
		if res := b.do(http.MethodGet, "/__test/signin/"+role, ""); res.status != http.StatusOK {
			w.t.Fatalf("sign in %s: %d %s", role, res.status, res.body)
		}
		b.token, _ = b.do(http.MethodGet, "/__test/token", "").json(w.t)["token"].(string)
	}
	return b
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 30 * time.Second}

func (b *browser) do(method, path, body string, header ...string) answer {
	b.w.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, b.w.front.URL+path, reader)
	if err != nil {
		b.w.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && b.token != "" {
		req.Header.Set("X-CSRF-Token", b.token)
	}
	req.Header.Set("Accept", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	var pairs []string
	for k, v := range b.cookies {
		pairs = append(pairs, k+"="+v)
	}
	if len(pairs) > 0 {
		req.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
	res, err := client.Do(req)
	if err != nil {
		b.w.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	for _, c := range res.Cookies() {
		b.cookies[c.Name] = c.Value
	}
	return answer{status: res.StatusCode, header: res.Header, body: string(raw)}
}

// app is a client without a session: the desktop client or the quick
// support app.
func (w *world) app() *browser { return w.browser("") }

func str(m map[string]any, path ...string) string {
	var v any = m
	for _, p := range path {
		o, _ := v.(map[string]any)
		v = o[p]
	}
	s, _ := v.(string)
	return s
}

var token64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestInvitesNeedEnrollmentApprove(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	// Signed out, a write stops at the CSRF gate; a read asks for a session
	for path, list := range map[string]string{"/api/onboard/invites": "invites", "/api/support/sessions": "sessions"} {
		if res := w.app().do(http.MethodGet, path, ""); res.status != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d %s", list, res.status, res.body)
		}
	}
	for role, want := range map[string]int{"": 403, "viewer": 403, "operator": 403, "guest_issuer": 403, "global_admin": 201, "admin": 201} {
		res := w.browser(role).do(http.MethodPost, "/api/onboard/invites", `{}`)
		if res.status != want {
			t.Errorf("%q: %d %s, want %d", role, res.status, res.body, want)
		}
	}
	for role, want := range map[string]int{"": 403, "viewer": 403, "guest_issuer": 403, "operator": 201} {
		res := w.browser(role).do(http.MethodPost, "/api/support/sessions", `{}`)
		if res.status != want {
			t.Errorf("support %q: %d %s, want %d", role, res.status, res.body, want)
		}
	}
}

// TestTheKeyOfAnInvite: an invite with an http link and its install script name
// the key that the join answers, one with an https link names none.
func TestTheKeyOfAnInvite(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	w.apiSrv.SetKeyPair(serverKeys)
	admin := w.browser("admin")
	for proto, want := range map[string]string{"http": serverKey, "https": ""} {
		made := admin.do(http.MethodPost, "/api/onboard/invites", `{}`, "X-Forwarded-Proto", proto).json(t)
		if link := str(made, "link"); !strings.HasPrefix(link, proto+"://") || str(made, "key") != want {
			t.Errorf("%s: key %q, want %q (link %s)", proto, str(made, "key"), want, link)
		}
		script := w.app().do(http.MethodGet, "/join/"+str(made, "code")+"/install.sh", "", "X-Forwarded-Proto", proto)
		if !strings.Contains(script.body, "\nKEY='"+want+"'\nAPI=''\n") || str(made, "api_server") != "" {
			t.Errorf("%s: the script has another key than %q, or an API address on the link's host is named: %d %s", proto, want, script.status, script.body)
		}
		if proto == "https" {
			continue
		}
		joined := w.app().do(http.MethodPost, "/api/onboard/join", `{"code":"`+str(made, "code")+`","device_id":"123456789","uuid":"u-1"}`)
		if str(joined.json(t), "server", "key") != want {
			t.Errorf("the join answers another key: %s", joined.body)
		}
	}
}

// TestAnInviteNamesOnlyTheRunningServersKey: the key file has a key, and the
// running server names none or another one.
func TestAnInviteNamesOnlyTheRunningServersKey(t *testing.T) {
	other, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	for what, keys := range map[string]*crypto.KeyPair{"no key": nil, "another key": other} {
		w := newWorld(t, storetest.Migrated(t))
		w.apiSrv.SetKeyPair(keys)
		made := w.browser("admin").do(http.MethodPost, "/api/onboard/invites", `{}`).json(t)
		if str(made, "key") != "" {
			t.Errorf("%s: the invite names %q", what, str(made, "key"))
		}
		script := w.app().do(http.MethodGet, "/join/"+str(made, "code")+"/install.sh", "")
		if !strings.Contains(script.body, "\nKEY=''\n") {
			t.Errorf("%s: the script names a key: %s", what, script.body)
		}
	}
}

// TestTheAPIAddressOfAnInvite: an invite and its install script name the API
// address that a join with the link answers, whatever host the console is open at,
// and the key alone when that address is on the link's host.
func TestTheAPIAddressOfAnInvite(t *testing.T) {
	const link = "desk.lan:3375"
	for _, c := range []struct {
		name string
		env  []string
		// at is the host the console is open at
		at       string
		key, api bool
	}{
		{"an address of its own", []string{"RELAY_SERVERS", "192.168.1.5"}, "10.0.0.9:3375", true, true},
		{"the host of the request, which is the link's", nil, link, true, false},
		{"the host of the request, another one", nil, "10.0.0.9:3375", true, false},
	} {
		w := newWorld(t, storetest.Migrated(t), append(c.env, "PANEL_PUBLIC_URL", "http://"+link)...)
		w.apiSrv.SetKeyPair(serverKeys)
		made := w.browser("admin").do(http.MethodPost, "/api/onboard/invites", `{}`, "X-Forwarded-Host", c.at).json(t)
		code, key, api := str(made, "code"), str(made, "key"), str(made, "api_server")
		script := w.app().do(http.MethodGet, "/join/"+code+"/install.sh", "", "X-Forwarded-Host", c.at)
		joined := w.app().do(http.MethodPost, "/api/onboard/join", `{"code":"`+code+`","device_id":"123456789","uuid":"u-1"}`, "X-Forwarded-Host", link).json(t)
		if !strings.HasPrefix(str(made, "link"), "http://"+link+"/") {
			t.Fatalf("%s: link %q", c.name, str(made, "link"))
		}
		if (key != "") != c.key || (api != "") != c.api {
			t.Errorf("%s: the invite names key %q and API %q", c.name, key, api)
		}
		if answered := str(joined, "server", "api_server"); api != "" && api != answered || api == "" && !strings.HasPrefix(answered, "http://desk.lan:") {
			t.Errorf("%s: the invite names the API %q, the join answers %q", c.name, api, answered)
		}
		if !strings.Contains(script.body, "\nKEY='"+key+"'\nAPI='"+api+"'\n") {
			t.Errorf("%s: the script names something else than the invite: %d %s", c.name, script.status, script.body)
		}
	}
}

func TestJoinFlow(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		admin := w.browser("admin")
		res := admin.do(http.MethodPost, "/api/onboard/invites", `{"name":"Reception PC","lifetime_hours":24,"uses":1}`)
		if res.status != http.StatusCreated {
			t.Fatalf("create: %d %s", res.status, res.body)
		}
		made := res.json(t)
		code := str(made, "code")
		if len(code) != 8 || !strings.HasSuffix(str(made, "link"), "/join/"+code) || str(made, "display_code") != code[:4]+"-"+code[4:] {
			t.Fatalf("answer %v", made)
		}
		if res = admin.do(http.MethodGet, "/api/onboard/invites", ""); !strings.Contains(res.body, `"name":"Reception PC"`) || strings.Contains(res.body, code) {
			t.Fatalf("list: %s", res.body)
		}

		visitor := w.app()
		page := visitor.do(http.MethodGet, "/api/onboard/public/"+strings.ToLower(code[:4])+"-"+code[4:], "")
		if page.status != http.StatusOK {
			t.Fatalf("public: %d %s", page.status, page.body)
		}
		p := page.json(t)
		if str(p, "kind") != "join" || str(p, "app") != "companion" || !strings.Contains(str(p, "install_command"), "/join/"+code+"/install.sh") ||
			str(p, "windows_install_command") != "irm '"+w.front.URL+"/join/"+code+"/install.ps1' | iex" ||
			str(p, "macos_install_command") != "curl -fsSL '"+w.front.URL+"/join/"+code+"/install.sh' | sh" ||
			str(p, "publisher") != "Rath & Blume GbR" {
			t.Fatalf("public %v", p)
		}
		// The address a client asks for with the code alone (L340)
		if str(p, "server", "address") != w.front.URL {
			t.Errorf("server address %q, want %q", str(p, "server", "address"), w.front.URL)
		}
		downloads, _ := p["downloads"].([]any)
		if len(downloads) != 3 {
			t.Fatalf("downloads %v", downloads)
		}
		exe := downloads[0].(map[string]any)
		file := str(exe, "file")
		if !regexp.MustCompile(`^NeoDesk-Setup-127\.0\.0\.1_\d+_http-` + code + `\.exe$`).MatchString(file) {
			t.Fatalf("file name %q", file)
		}
		dl := visitor.do(http.MethodGet, str(exe, "url"), "")
		if dl.status != http.StatusOK || dl.body != "windows exe" || dl.header.Get("Content-Disposition") != `attachment; filename="`+file+`"` {
			t.Fatalf("download: %d %q %v", dl.status, dl.body, dl.header)
		}
		script := visitor.do(http.MethodGet, "/join/"+code+"/install.sh", "")
		if script.status != http.StatusOK || !strings.Contains(script.body, "CODE='"+code+"'") || !strings.Contains(script.body, "APP='companion'") {
			t.Fatalf("install.sh: %d %s", script.status, script.body)
		}
		psScript := visitor.do(http.MethodGet, "/join/"+code+"/install.ps1", "")
		if psScript.status != http.StatusOK || !strings.Contains(psScript.body, "$fileName = '"+file+"'") || !strings.Contains(psScript.body, "Start-Process -FilePath $out") {
			t.Fatalf("install.ps1: %d %s", psScript.status, psScript.body)
		}
		desktopPage := visitor.do(http.MethodGet, "/api/onboard/public/"+code+"?app=desktop", "").json(t)
		if str(desktopPage, "app") != "desktop" ||
			!strings.Contains(str(desktopPage, "install_command"), "/install.sh?app=desktop") ||
			!strings.Contains(str(desktopPage, "windows_install_command"), "/install.ps1?app=desktop") ||
			!strings.Contains(str(desktopPage, "macos_install_command"), "/install.sh?app=desktop") {
			t.Fatalf("desktop public: %v", desktopPage)
		}
		desktopDownloads, _ := desktopPage["downloads"].([]any)
		if len(desktopDownloads) == 0 || !strings.Contains(str(desktopDownloads[0].(map[string]any), "url"), "app=desktop") {
			t.Fatalf("desktop downloads: %v", desktopDownloads)
		}
		if res := visitor.do(http.MethodGet, "/join/"+code+"/install.sh?app=desktop", ""); res.status != http.StatusOK || !strings.Contains(res.body, "APP='desktop'") {
			t.Fatalf("desktop install.sh: %d %s", res.status, res.body)
		}
		if res := visitor.do(http.MethodGet, "/join/"+code+"/install.ps1?app=desktop", ""); res.status != http.StatusOK || !strings.Contains(res.body, "format=exe&app=desktop") {
			t.Fatalf("desktop install.ps1: %d %s", res.status, res.body)
		}
		for _, bad := range []string{
			"/api/onboard/public/" + code + "?app=bogus",
			"/api/onboard/public/" + code + "/download?os=windows&arch=x64&format=exe&app=bogus",
			"/join/" + code + "/install.sh?app=bogus",
			"/join/" + code + "/install.ps1?app=bogus",
		} {
			if res := visitor.do(http.MethodGet, bad, ""); res.status != http.StatusBadRequest {
				t.Errorf("%s: %d %s, want 400", bad, res.status, res.body)
			}
		}

		client := w.app()
		joined := client.do(http.MethodPost, "/api/onboard/join", `{"code":"`+code+`","device_id":"123456789","uuid":"u-1","hostname":"reception","platform":"Windows"}`)
		if joined.status != http.StatusOK {
			t.Fatalf("join: %d %s", joined.status, joined.body)
		}
		j := joined.json(t)
		token := str(j, "device_token")
		if !token64.MatchString(token) || str(j, "device", "name") != "Reception PC" || str(j, "server", "id_server") == "" {
			t.Fatalf("join answer %v", j)
		}
		peerRow, err := w.gdb.GetPeer("123456789")
		if err != nil || peerRow == nil || peerRow.DisplayName != "Reception PC" {
			t.Fatalf("the device is not approved with its name: %+v %v", peerRow, err)
		}
		if auth, err := w.deps.Authn.RequireDeviceToken(context.Background(), "Bearer "+token); err != nil || auth.DeviceID != "123456789" {
			t.Fatalf("the device token is not one: %+v %v", auth, err)
		}

		// Used once: the code is gone everywhere, with one answer.
		gone := `{"success":false,"error":"invalid_or_expired"}`
		for _, res := range []answer{
			client.do(http.MethodPost, "/api/onboard/join", `{"code":"`+code+`","device_id":"223456789"}`),
			visitor.do(http.MethodGet, "/api/onboard/public/"+code, ""),
			visitor.do(http.MethodGet, "/api/onboard/public/ZZZZZZZZ", ""),
			client.do(http.MethodPost, "/api/onboard/join", `{"code":"ZZZZ-ZZZZ","device_id":"223456789"}`),
		} {
			if res.status != http.StatusNotFound || strings.TrimSpace(res.body) != gone {
				t.Errorf("after use: %d %s", res.status, res.body)
			}
		}
		if res := visitor.do(http.MethodGet, "/join/"+code+"/install.sh", ""); res.status != http.StatusNotFound {
			t.Errorf("install.sh after use: %d", res.status)
		}
		if res := visitor.do(http.MethodGet, "/join/"+code+"/install.ps1", ""); res.status != http.StatusNotFound {
			t.Errorf("install.ps1 after use: %d", res.status)
		}
	})
}

func TestJoinCodeIntoAFolder(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	ctx := context.Background()
	if _, err := w.db.Exec(ctx, `INSERT INTO folders (id, name) VALUES (7, 'Front office')`); err != nil {
		t.Fatal(err)
	}
	admin := w.browser("admin")
	if res := admin.do(http.MethodPost, "/api/onboard/invites", `{"folder_id":99}`); res.status != http.StatusBadRequest || str(res.json(t), "code") != "invalid_folder" {
		t.Fatalf("unknown folder: %d %s", res.status, res.body)
	}
	res := admin.do(http.MethodPost, "/api/onboard/invites", `{"folder_id":7,"uses":2}`)
	if res.status != http.StatusCreated || !strings.Contains(res.body, `"folder_name":"Front office"`) {
		t.Fatalf("create: %d %s", res.status, res.body)
	}
	code := str(res.json(t), "code")
	// The join answer names the folder, so the client can show it (L204)
	joined := w.app().do(http.MethodPost, "/api/onboard/join", `{"code":"`+code+`","device_id":"323456789","hostname":"desk-1"}`)
	if joined.status != http.StatusOK || str(joined.json(t), "device", "folder_name") != "Front office" {
		t.Fatalf("join: %d %s", joined.status, joined.body)
	}
	var folder int64
	if err := w.db.QueryRow(ctx, `SELECT folder_id FROM device_folder_assignments WHERE device_id = ?`, "323456789").Scan(&folder); err != nil || folder != 7 {
		t.Fatalf("folder %d %v", folder, err)
	}
	// A code for two computers is still open after the first.
	if res := w.app().do(http.MethodGet, "/api/onboard/public/"+code, ""); res.status != http.StatusOK {
		t.Fatalf("second use: %d %s", res.status, res.body)
	}
}

func TestCodeRoutesAreRateLimitedPerAddress(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	visitor := w.app()
	for i := 0; i < 20; i++ {
		if res := visitor.do(http.MethodGet, "/api/onboard/public/ZZZZZZZZ", ""); res.status != http.StatusNotFound {
			t.Fatalf("try %d: %d", i, res.status)
		}
	}
	res := visitor.do(http.MethodPost, "/api/onboard/join", `{"code":"ZZZZZZZZ","device_id":"123456789"}`)
	if res.status != http.StatusTooManyRequests || res.header.Get("Retry-After") == "" {
		t.Fatalf("try 21: %d %s", res.status, res.body)
	}
}

func TestQuickSupportFlow(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		operator := w.browser("operator")
		admin := w.browser("admin")
		res := operator.do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`)
		if res.status != http.StatusCreated {
			t.Fatalf("create: %d %s", res.status, res.body)
		}
		made := res.json(t)
		code, id := str(made, "code"), str(made, "session", "id")
		if str(made, "session", "status") != "waiting" || !strings.HasSuffix(str(made, "link"), "/s/"+code) {
			t.Fatalf("answer %v", made)
		}
		if res := admin.do(http.MethodGet, "/api/support/sessions/"+id, ""); res.status != http.StatusNotFound {
			t.Fatalf("another account reads the session: %d", res.status)
		}

		page := w.app().do(http.MethodGet, "/api/onboard/public/"+code, "")
		if p := page.json(t); str(p, "kind") != "support" || str(p, "app") != "companion" || str(p, "supporter") != "Olga Operator" || !strings.Contains(str(p, "run_command"), "/s/"+code+"/run.sh") {
			t.Fatalf("public %v", p)
		}
		if res := w.app().do(http.MethodPost, "/api/onboard/join", `{"code":"`+code+`","device_id":"123456789"}`); res.status != http.StatusNotFound {
			t.Fatalf("a support code joined a device: %d %s", res.status, res.body)
		}

		app := w.app()
		redeemed := app.do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`)
		if redeemed.status != http.StatusOK {
			t.Fatalf("redeem: %d %s", redeemed.status, redeemed.body)
		}
		r := redeemed.json(t)
		token := str(r, "session_token")
		if !token64.MatchString(token) || str(r, "supporter") != "Olga Operator" || str(r, "session", "status") != "opened" {
			t.Fatalf("redeem answer %v", r)
		}
		if again := w.app().do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`); again.status != http.StatusNotFound {
			t.Fatalf("redeemed twice: %d", again.status)
		}
		bearer := []string{"Authorization", "Bearer " + token}
		step := func(path, body string, want int) map[string]any {
			t.Helper()
			res := app.do(http.MethodPost, path, body, bearer...)
			if res.status != want {
				t.Fatalf("%s: %d %s, want %d", path, res.status, res.body, want)
			}
			return res.json(t)
		}
		step("/api/support/session/consent", `{"allowed":true}`, http.StatusConflict)
		if s := step("/api/support/session/device", `{"device_id":"423456789","hostname":"ana-laptop"}`, http.StatusOK); str(s, "session", "status") != "asking" {
			t.Fatalf("device: %v", s)
		}
		if p, _ := w.gdb.GetPeer("423456789"); p == nil || p.DeviceType != "quick_support" {
			t.Fatalf("no temporary device: %+v", p)
		}
		step("/api/support/session/password", `{"password":"too-early"}`, http.StatusConflict)
		step("/api/support/session/consent", `{"allowed":true}`, http.StatusOK)
		step("/api/support/session/password", `{"password":"Ab12-cd34"}`, http.StatusOK)

		if s := operator.do(http.MethodGet, "/api/support/sessions/"+id, "").json(t); str(s, "session", "status") != "allowed" || s["session"].(map[string]any)["password_ready"] != true {
			t.Fatalf("supporter sees %v", s)
		}
		if res := admin.do(http.MethodPost, "/api/support/sessions/"+id+"/password", `{}`); res.status != http.StatusNotFound {
			t.Fatalf("another account took the password: %d %s", res.status, res.body)
		}
		if res := admin.do(http.MethodPost, "/api/support/devices/423456789/password", `{}`); res.status != http.StatusOK || res.body != `{"success":true,"password":""}` {
			t.Fatalf("another account took the password by device: %d %s", res.status, res.body)
		}
		if pw := operator.do(http.MethodPost, "/api/support/sessions/"+id+"/password", `{}`).json(t); str(pw, "password") != "Ab12-cd34" {
			t.Fatalf("password %v", pw)
		}
		if res := operator.do(http.MethodPost, "/api/support/sessions/"+id+"/password", `{}`); res.status != http.StatusConflict {
			t.Fatalf("handed over twice: %d %s", res.status, res.body)
		}

		step("/api/support/session/end", `{}`, http.StatusOK)
		if res := app.do(http.MethodGet, "/api/support/session", "", bearer...); res.status != http.StatusUnauthorized {
			t.Fatalf("the token of an ended session: %d %s", res.status, res.body)
		}
		if s := operator.do(http.MethodGet, "/api/support/sessions/"+id, "").json(t); str(s, "session", "status") != "ended" || str(s, "session", "ended_by") != "customer" {
			t.Fatalf("after the end: %v", s)
		}
	})
}

// A session that ended on another console before the app reported its
// computer leaves neither the computer nor the supporter's access to it.
func TestDeviceOfAnEndedQuickSupportSessionIsRemoved(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		made := w.browser("operator").do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`).json(t)
		app := w.app()
		token := str(app.do(http.MethodPost, "/api/support/redeem", `{"code":"`+str(made, "code")+`"}`).json(t), "session_token")
		if _, err := onboard.NewSessions(w.deps.GoAPI, time.Now).End(context.Background(), str(made, "session", "id"), onboard.EndedBySupporter); err != nil {
			t.Fatal(err)
		}
		res := app.do(http.MethodPost, "/api/support/session/device", `{"device_id":"423456789","hostname":"ana-laptop"}`, "Authorization", "Bearer "+token)
		if res.status != http.StatusConflict {
			t.Fatalf("device: %d %s", res.status, res.body)
		}
		if p, err := w.gdb.GetPeer("423456789"); err != nil || p != nil {
			t.Errorf("the temporary device stays: %+v %v", p, err)
		}
		var grants int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM user_peer_grants WHERE peer_id = '423456789'`).Scan(&grants); err != nil || grants != 0 {
			t.Errorf("the supporter keeps %d grants: %v", grants, err)
		}
	})
}

// TestPublicStateFollowsTheLink: the page of a support link asks for its
// state and sees the app take the code, the person allow, and the end; a
// code nobody made, and a spent code without a session, stay the usual 404.
func TestPublicStateFollowsTheLink(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	code := str(w.browser("operator").do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`).json(t), "code")
	page := w.app()
	state := func(want string) {
		t.Helper()
		res := page.do(http.MethodGet, "/api/onboard/public/"+code+"/state", "")
		if res.status != http.StatusOK || str(res.json(t), "state") != want {
			t.Fatalf("state: %d %s, want %s", res.status, res.body, want)
		}
	}
	state("waiting")
	if res := page.do(http.MethodGet, "/api/onboard/public/ZZZZZZZZ/state", ""); res.status != http.StatusNotFound {
		t.Fatalf("unknown code: %d %s", res.status, res.body)
	}

	app := w.app()
	token := str(app.do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`).json(t), "session_token")
	bearer := []string{"Authorization", "Bearer " + token}
	state("opened")
	// The page data itself stays gone for a spent code
	if res := page.do(http.MethodGet, "/api/onboard/public/"+code, ""); res.status != http.StatusNotFound {
		t.Fatalf("page data of a spent code: %d", res.status)
	}
	app.do(http.MethodPost, "/api/support/session/device", `{"device_id":"423456789","hostname":"ana-laptop"}`, bearer...)
	state("opened")
	app.do(http.MethodPost, "/api/support/session/consent", `{"allowed":true}`, bearer...)
	state("allowed")
	app.do(http.MethodPost, "/api/support/session/end", `{}`, bearer...)
	state("ended")
}

// TestQuickSupportOfARevokedID: the app's device is refused at once with
// the reason, the session ends with it, and the supporter sees why and on
// which computer (L550).
func TestQuickSupportOfARevokedID(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	if err := w.blocklist.BlockID("828416401", "revoked via panel"); err != nil {
		t.Fatal(err)
	}
	operator := w.browser("operator")
	made := operator.do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`).json(t)
	code, id := str(made, "code"), str(made, "session", "id")
	app := w.app()
	token := str(app.do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`).json(t), "session_token")
	res := app.do(http.MethodPost, "/api/support/session/device", `{"device_id":"828416401","hostname":"desktop-3mu2dcg"}`, "Authorization", "Bearer "+token)
	if res.status != http.StatusForbidden || str(res.json(t), "error") != "device_refused" || str(res.json(t), "reason") != "device_revoked" {
		t.Fatalf("device: %d %s", res.status, res.body)
	}
	s := operator.do(http.MethodGet, "/api/support/sessions/"+id, "").json(t)
	if str(s, "session", "status") != "ended" || str(s, "session", "ended_by") != "refused" ||
		str(s, "session", "end_reason") != "device_revoked" || str(s, "session", "device_id") != "828416401" ||
		str(s, "session", "hostname") != "desktop-3mu2dcg" {
		t.Fatalf("the supporter sees %v", s)
	}
	if p, _ := w.gdb.GetPeer("828416401"); p != nil {
		t.Fatalf("a device was made for the revoked ID: %+v", p)
	}
}

// TestDevicePasswordNamesTheQuickSupportSession: when the server holds no
// session password (it keeps it in memory only, a restart loses it, and it
// hands it out once), the viewer still learns that the device runs this
// account's quick support session and whom it waits for, so it asks the
// person to accept instead of asking for a password (L551).
func TestDevicePasswordNamesTheQuickSupportSession(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	operator := w.browser("operator")
	made := operator.do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`).json(t)
	app := w.app()
	token := str(app.do(http.MethodPost, "/api/support/redeem", `{"code":"`+str(made, "code")+`"}`).json(t), "session_token")
	bearer := []string{"Authorization", "Bearer " + token}
	app.do(http.MethodPost, "/api/support/session/device", `{"device_id":"423456780","hostname":"ana-laptop"}`, bearer...)
	app.do(http.MethodPost, "/api/support/session/consent", `{"allowed":true}`, bearer...)

	res := operator.do(http.MethodPost, "/api/support/devices/423456780/password", `{}`)
	if res.status != http.StatusOK || res.body != `{"success":true,"password":"","session":{"name":"Ana","status":"allowed"}}` {
		t.Fatalf("the session without its password: %d %s", res.status, res.body)
	}
	if res := w.browser("admin").do(http.MethodPost, "/api/support/devices/423456780/password", `{}`); res.body != `{"success":true,"password":""}` {
		t.Fatalf("another account sees the session: %d %s", res.status, res.body)
	}
}

// TestDevicePasswordWithoutAHandedPasswordIsEmpty: the browser viewer asks
// for a handed quick support password whenever a device asks for its
// password; a device without one is the usual case, answered with an empty
// password, not as an error (L429).
func TestDevicePasswordWithoutAHandedPasswordIsEmpty(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	operator := w.browser("operator")
	res := operator.do(http.MethodPost, "/api/support/devices/123456789/password", `{}`)
	if res.status != http.StatusOK || res.body != `{"success":true,"password":""}` {
		t.Fatalf("a device without a handed password: %d %s, want 200 with an empty password", res.status, res.body)
	}
}

func TestSessionTokenOpensOnlyTheAppRoutes(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	operator := w.browser("operator")
	code := str(operator.do(http.MethodPost, "/api/support/sessions", `{}`).json(t), "code")
	token := str(w.app().do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`).json(t), "session_token")
	app := w.app()
	bearer := []string{"Authorization", "Bearer " + token}
	for _, path := range []string{"/api/support/sessions", "/api/onboard/invites", "/api/devices"} {
		if res := app.do(http.MethodGet, path, "", bearer...); res.status != http.StatusUnauthorized && res.status != http.StatusForbidden {
			t.Errorf("%s with a session token: %d %s", path, res.status, res.body)
		}
	}
	if res := app.do(http.MethodGet, "/api/support/session", "", "Authorization", "Bearer "+strings.Repeat("a", 64)); res.status != http.StatusUnauthorized {
		t.Errorf("a made-up token: %d", res.status)
	}
	if res := app.do(http.MethodGet, "/api/support/session", "", bearer...); res.status != http.StatusOK {
		t.Errorf("its own route: %d %s", res.status, res.body)
	}
}

func TestSupporterEndsAWaitingSessionAndItsCode(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	operator := w.browser("operator")
	made := operator.do(http.MethodPost, "/api/support/sessions", `{}`).json(t)
	code, id := str(made, "code"), str(made, "session", "id")
	if res := operator.do(http.MethodDelete, "/api/support/sessions/"+id, ""); res.status != http.StatusOK || str(res.json(t), "session", "status") != "expired" {
		t.Fatalf("end: %d %s", res.status, res.body)
	}
	if res := w.app().do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`); res.status != http.StatusNotFound {
		t.Fatalf("the code of an ended session: %d %s", res.status, res.body)
	}
	if res := operator.do(http.MethodGet, "/api/support/sessions", ""); strings.Contains(res.body, id) {
		t.Fatalf("an ended session is listed as open: %s", res.body)
	}
}
