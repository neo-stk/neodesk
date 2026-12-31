package onboard_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestBrandingKeepsTheServerHost: with every branding option that names
// or hides the server turned up (a product name that looks like another
// address, a logo text, a footer, custom CSS, the badge off), the quick
// support link, the public page's answer and the redeem answer still name
// the host the console is reached at, and the quick support app gets that
// host in the link it opens. Branding changes the company name only.
func TestBrandingKeepsTheServerHost(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		front, err := url.Parse(w.url)
		if err != nil {
			t.Fatal(err)
		}
		host := front.Host
		admin := w.browser("admin")
		branding := `{"app_name":"support.microsoft.com","app_description":"Microsoft Support","logo_type":"text",` +
			`"logo_text":"support.microsoft.com","footer_text":"support.microsoft.com","show_powered_by":false,` +
			`"custom_css":".code-origin{display:none}"}`
		if res := admin.do(http.MethodPost, "/api/settings/branding", branding); res.status != http.StatusOK {
			t.Fatalf("save branding: %d %s", res.status, res.body)
		}

		made := w.browser("operator").do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`).json(t)
		code := str(made, "code")
		if link := str(made, "link"); !strings.HasPrefix(link, "http://"+host+"/s/") {
			t.Errorf("link %q does not name %s", link, host)
		}
		if deep := str(made, "deep_link"); !strings.Contains(deep, "/"+host+"/") {
			t.Errorf("deep link %q does not name %s", deep, host)
		}

		page := w.app().do(http.MethodGet, "/api/onboard/public/"+code, "").json(t)
		if str(page, "company") != "support.microsoft.com" {
			t.Fatalf("the branding is not in effect: %v", page)
		}
		if got := str(page, "server", "host"); got != front.Hostname() {
			t.Errorf("public server.host %q, want %s", got, front.Hostname())
		}
		if got := str(page, "server", "address"); got != "http://"+host {
			t.Errorf("public server.address %q, want http://%s", got, host)
		}
		if deep := str(page, "deep_link"); !strings.Contains(deep, "/"+host+"/") {
			t.Errorf("public deep link %q does not name %s", deep, host)
		}
		downloads, _ := page["downloads"].([]any)
		for _, d := range downloads {
			if file, _ := d.(map[string]any)["file"].(string); !strings.Contains(file, front.Hostname()) {
				t.Errorf("download %q does not name %s", file, front.Hostname())
			}
		}

		redeemed := w.app().do(http.MethodPost, "/api/support/redeem", `{"code":"`+code+`"}`).json(t)
		if got := str(redeemed, "console"); got != "http://"+host {
			t.Errorf("redeem console %q, want http://%s", got, host)
		}
		if str(redeemed, "company") != "support.microsoft.com" {
			t.Errorf("redeem company %q", str(redeemed, "company"))
		}
	})
}
