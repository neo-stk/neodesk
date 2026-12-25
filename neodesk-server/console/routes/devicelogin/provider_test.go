package devicelogin_test

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A sign-in through the outside identity provider that comes back to the
// console's address asks there too, in the console's language, and takes
// the answer of a browser without a console session.
func TestProviderSignInAsksAtTheConsolesAddress(t *testing.T) {
	// The server never fetches from loopback, so the token endpoint
	// listens on a private address of this machine
	var ip string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			ip = n.IP.String()
			break
		}
	}
	if ip == "" {
		t.Skip("no private IPv4 address on this machine for a fake identity provider")
	}
	ln, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Fatal(err)
	}
	var idToken string
	tokenSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]string{"access_token": "access-token", "id_token": idToken})
	}))
	tokenSrv.Listener.Close()
	tokenSrv.Listener = ln
	tokenSrv.Start()
	t.Cleanup(tokenSrv.Close)

	w := newWorld(t, storetest.Migrated(t))
	for k, v := range map[string]string{
		"oidc.enabled": "true", "oidc.client_id": "console", "oidc.issuer_url": "https://idp.example.com",
		"oidc.redirect_url": "https://desk.example/api/auth/oidc/callback", "oidc.authorization_url": "https://idp.example.com/authorize",
		"oidc.token_url": tokenSrv.URL + "/token", "oidc.auto_discovery": "false", "oidc.allowed_private_cidrs": ip + "/32",
	} {
		if err := w.gdb.SetConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}
	w.api.InitOIDC()

	started := w.app(http.MethodPost, "/api/oidc/auth", `{"op":"SSO","id":"555","uuid":"u-5","deviceInfo":{"name":"Front desk","os":"Linux","type":"client"}}`).json(t)
	code, _ := started["code"].(string)
	link, _ := started["url"].(string)
	authURL, err := url.Parse(link)
	if err != nil || code == "" {
		t.Fatalf("start: %v", started)
	}
	payload, _ := json.Marshal(map[string]any{"nonce": authURL.Query().Get("nonce"), "iss": "https://idp.example.com", "aud": "console", "preferred_username": "sso-gina"})
	idToken = "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"

	b := w.browser("")
	b.cookies["neodesk_lang"] = "de"
	page := b.do(http.MethodGet, "/api/auth/oidc/callback?code=idp-code&state="+url.QueryEscape(code), "")
	secret := regexp.MustCompile(`name="confirm" value="([^"]+)"`).FindStringSubmatch(page.body)
	if page.status != http.StatusOK || secret == nil || !strings.Contains(page.body, "Front desk") || !strings.Contains(page.body, "198.51.100.4") || !strings.Contains(page.body, ">Erlauben<") {
		t.Fatalf("the page: %d %s", page.status, page.body)
	}
	if res := w.poll(code, "555", "u-5"); !strings.Contains(res.body, "No authed oidc is found") {
		t.Fatalf("poll before the answer: %d %s", res.status, res.body)
	}
	if res := b.do(http.MethodGet, "/api/auth/oidc/callback?confirm="+url.QueryEscape(secret[1])+"&answer=allow", ""); res.status != http.StatusOK || !strings.Contains(res.body, "Die App ist angemeldet") {
		t.Errorf("Allow: %d %s", res.status, res.body)
	}
	if res := w.poll(code, "555", "u-5"); res.status != http.StatusOK || res.json(t)["type"] != "access_token" {
		t.Errorf("poll after Allow: %d %s", res.status, res.body)
	}
}
