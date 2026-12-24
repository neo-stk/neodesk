package contract

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shellPage is the web app's page as a build writes it: the policy in a
// <meta> tag with the hash of the start script, the build's hashed files
// and the start script that names them.
func shellPage(build, version, injected string) (page, hash string) {
	script := `
				{
					__sveltekit_` + build + ` = {
						base: "",
						version: "` + version + `"
					};
					import("/_ui/immutable/entry/start.` + build + `.js").then(async (kit) => {
						kit.init(__sveltekit_` + build + `);
					});
				}
			`
	sum := sha256.Sum256([]byte(script))
	hash = base64.StdEncoding.EncodeToString(sum[:])
	page = `<!doctype html>
<html lang="en">
	<head>` + injected + `
		<meta charset="utf-8" />
		<meta http-equiv="content-security-policy" content="default-src 'self'; script-src 'self' 'sha256-` + hash + `'">
		<link href="/_ui/immutable/entry/start.` + build + `.js" rel="modulepreload">
		<link href="/_ui/immutable/chunks/` + build + `x.js" rel="modulepreload">
		<link href="/_ui/immutable/assets/0.` + build + `.css" rel="stylesheet">
		<script src="/console-boot.js"></script>
	</head>
	<body>
		<div id="bd-root">
			<script>` + script + `</script>
		</div>
	</body>
</html>
`
	return page, hash
}

func pageAnswer(page, policy string) Answer {
	header := http.Header{}
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", policy)
	return NewAnswer(404, header, []byte(page), false, NewNormalizer("http://bdgo-c1:5000", ""))
}

// The policy's hash of the page's own inline script is a word, in the
// header and in the page; a hash of no script on the page stays as sent.
func TestPolicyHashOfThePagesOwnScriptIsAWord(t *testing.T) {
	page, hash := shellPage("U1O-cXFv", "1794272287207", "")
	other := strings.Repeat("A", 43) + "="
	a := pageAnswer(page, "script-src 'self' 'sha256-"+hash+"' 'sha256-"+other+"'; frame-ancestors 'none'")
	if got, want := a.Headers["content-security-policy"][0], "script-src 'self' 'sha256-<inline-script>' 'sha256-"+other+"'; frame-ancestors 'none'"; got != want {
		t.Errorf("policy\n got %s\nwant %s", got, want)
	}
	if strings.Contains(a.Body.Head, hash) {
		t.Errorf("the page's own policy still holds the hash: %s", a.Body.Head)
	}

	// Without the script in the body the hash is not the page's own.
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Content-Security-Policy", "script-src 'sha256-"+hash+"'")
	j := NewAnswer(200, header, []byte(`{}`), false, nil)
	if got := j.Headers["content-security-policy"][0]; got != "script-src 'sha256-"+hash+"'" {
		t.Errorf("policy of a JSON answer = %s, want the hash as sent", got)
	}
}

// A golden holds none of the web app's page but what the server puts into
// it, so a change of its template, fonts or files touches no golden. The
// server's own tags and a policy that does not allow the page's script
// still show.
func TestStablePageKeepsOnlyWhatTheServerPutsIn(t *testing.T) {
	const errorTag = `<meta name="bd-error" content="404" data-message="Gone">`
	first, firstHash := shellPage("U1O-cXFv", "1794272287207", errorTag)
	second, secondHash := shellPage("Bq7-2kLm", "1795000000000", errorTag)
	plain, plainHash := shellPage("Bq7-2kLm", "1795000000000", "")
	policy := func(hash string) string { return "script-src 'self' 'sha256-" + hash + "'" }
	golden := newGoldenAnswer(pageAnswer(first, policy(firstHash)), nil, nil)
	if golden.Body.Head != webAppPage+errorTag {
		t.Errorf("golden holds %q, want the page's word and the server's tag", golden.Body.Head)
	}

	font := `<link rel="preload" href="/fonts/Symbols.woff2?v=41b3c8c5b1f6" as="font">`
	cases := []struct {
		name, page, hash string
		where            string // the one place that differs, "" for none
	}{
		{"another build", second, secondHash, ""},
		{"another template", strings.Replace(second, `<meta charset="utf-8" />`, font, 1), secondHash, ""},
		{"without the server's error tag", plain, plainHash, "body"},
		{"a text for browsers without JavaScript", strings.Replace(second, "<body>", "<body><noscript>Open the app</noscript>", 1), secondHash, "body"},
		{"a hash of another script", second, firstHash, "header content-security-policy"},
	}
	for _, c := range cases {
		diffs := CompareAnswers(golden, pageAnswer(c.page, policy(c.hash)))
		if c.where == "" && len(diffs) == 0 {
			continue
		}
		if len(diffs) != 1 || diffs[0].Where != c.where {
			t.Errorf("%s: diffs %q, want them in %q only", c.name, diffStrings(diffs), c.where)
		}
	}
}

// A page that is not the web app's is compared as it is.
func TestStablePageKeepsOtherPages(t *testing.T) {
	page := `<html><head><script>window.x = 1</script></head><body><script src="/a.js"></script></body></html>`
	if got := stablePage(page); got != page {
		t.Errorf("stable page = %s, want it unchanged", got)
	}
}

// A HEAD answer has no page, so its policy's hashes are checked against
// the page a GET of the same path gets: the hash of that page's script is
// a word, a hash of no script on it stays as sent.
func TestHeadPolicyHashOfThePagesScriptIsAWord(t *testing.T) {
	page, hash := shellPage("U1O-cXFv", "1794272287207", "")
	other := strings.Repeat("A", 43) + "="
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "script-src 'self' 'sha256-"+hash+"' 'sha256-"+other+"'")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, page)
	}))
	t.Cleanup(srv.Close)
	passwordFile := filepath.Join(t.TempDir(), "e2e_password")
	if err := os.WriteFile(passwordFile, []byte("the-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(srv.URL)
	client, err := NewClient(&Settings{BaseURL: base, PasswordFile: passwordFile, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	a := client.NewSession("signed-out").Do(Request{Method: http.MethodHead, Path: "/_ui/immutable/contract-missing"})
	if a.Body.Kind != BodyEmpty {
		t.Fatalf("HEAD answer has a body: %+v", a.Body)
	}
	want := "script-src 'self' 'sha256-<inline-script>' 'sha256-" + other + "'"
	if got := a.Headers["content-security-policy"][0]; got != want {
		t.Errorf("policy\n got %s\nwant %s", got, want)
	}
	if got := client.remask(a).Headers["content-security-policy"][0]; got != want {
		t.Errorf("policy after remask\n got %s\nwant %s", got, want)
	}
}
