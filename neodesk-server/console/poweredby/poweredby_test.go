package poweredby

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The artwork: both files have the decided viewBox, the logo's own colours
// and both texts as outlines; the PNGs are the badge at twice its smallest
// size.
func TestArtwork(t *testing.T) {
	for name, file := range map[string][]byte{"light": LightSVG, "dark": DarkSVG} {
		svg := string(file)
		if !strings.Contains(svg, `viewBox="0 4.2 136.4 34.8"`) || !strings.Contains(svg, `aria-label="Powered by NeoDesk"`) {
			t.Errorf("%s SVG: viewBox or label differ from the decided badge", name)
		}
		if strings.Contains(svg, "<text") || strings.Contains(svg, "font-family") || strings.Contains(svg, "<style") {
			t.Errorf("%s SVG sets live text or styles; both texts must be outlines", name)
		}
	}
	for name, file := range map[string][]byte{"light": LightPNG, "dark": DarkPNG} {
		cfg, err := png.DecodeConfig(bytes.NewReader(file))
		if err != nil || cfg.Width != 2*Width || cfg.Height != 2*Height {
			t.Errorf("%s PNG: %dx%d (%v), want %dx%d", name, cfg.Width, cfg.Height, err, 2*Width, 2*Height)
		}
	}
	if Height < 48 {
		t.Errorf("the badge is %d px high; its smallest size is 48", Height)
	}
}

func TestText(t *testing.T) {
	if got := Text(""); got != "Powered by NeoDesk, https://neode.sk" {
		t.Errorf("Text(\"\") = %q", got)
	}
	if got := Text("Betrieben mit NeoDesk"); got != "Betrieben mit NeoDesk, https://neode.sk" {
		t.Errorf("Text in German = %q", got)
	}
}

// HTML is the image form for a page the server writes: the file for the
// page's background, linked to neode.sk, 48 px high. Nothing when the
// server's answer is no.
func TestHTML(t *testing.T) {
	light := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(LightSVG)
	dark := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(DarkSVG)
	for _, scheme := range []Scheme{Auto, Light, Dark} {
		if got := HTML(false, "", scheme); got != "" {
			t.Errorf("scheme %d, not shown: %q", scheme, got)
		}
		got := HTML(true, "", scheme)
		if !strings.Contains(got, `<a href="https://neode.sk"`) || !strings.Contains(got, `alt="Powered by NeoDesk"`) ||
			!strings.Contains(got, `width="188" height="48"`) {
			t.Errorf("scheme %d: %s", scheme, got[:200])
		}
		hasLight, hasDark := strings.Contains(got, light), strings.Contains(got, dark)
		want := map[Scheme][2]bool{Auto: {true, true}, Light: {true, false}, Dark: {false, true}}[scheme]
		if [2]bool{hasLight, hasDark} != want {
			t.Errorf("scheme %d carries light %v, dark %v; want %v", scheme, hasLight, hasDark, want)
		}
		// nothing drawn around it, and nothing loaded from elsewhere
		for _, bad := range []string{"border-radius", "background", "box-shadow", `src="http`, "<script"} {
			if strings.Contains(got, bad) {
				t.Errorf("scheme %d has %q", scheme, bad)
			}
		}
	}
	// the dark file only for readers whose system is dark
	if got := HTML(true, "", Auto); !strings.Contains(got, `<source srcset="`+dark+`" media="(prefers-color-scheme: dark)">`) {
		t.Error("the page that follows the reader's scheme does not offer the dark file by media query")
	}
	if got := HTML(true, `Betrieben mit "NeoDesk" <b>`, Light); !strings.Contains(got, `alt="Betrieben mit &#34;NeoDesk&#34; &lt;b&gt;"`) {
		t.Errorf("the alternative text is not escaped: %s", got[len(got)-200:])
	}
}

func TestTextHTML(t *testing.T) {
	if got := TextHTML(false, ""); got != "" {
		t.Errorf("not shown: %q", got)
	}
	if got, want := TextHTML(true, ""), `<p class="nd-powered-by"><a href="https://neode.sk" rel="noopener noreferrer">Powered by NeoDesk</a>, https://neode.sk</p>`; got != want {
		t.Errorf("TextHTML = %q", got)
	}
	if got := TextHTML(true, "<i>"); strings.Contains(got, "<i>") {
		t.Errorf("the label is not escaped: %q", got)
	}
}

// Shown is what the console registered, and unknown without a console.
func TestDecide(t *testing.T) {
	t.Cleanup(func() { Decide(nil) })
	Decide(nil)
	if shown, known := Shown(); shown || known {
		t.Errorf("nothing registered: shown %v, known %v", shown, known)
	}
	answer := true
	Decide(func() bool { return answer })
	if shown, known := Shown(); !shown || !known {
		t.Errorf("registered yes: shown %v, known %v", shown, known)
	}
	answer = false
	if shown, known := Shown(); shown || !known {
		t.Errorf("registered no: shown %v, known %v", shown, known)
	}
}

// pagesWithBadge are the Go files that write a whole HTML page, with what
// the page is. Each must build its badge with this package.
var pagesWithBadge = map[string]string{
	"console/brandmail/render.go":      "every mail (the badge is an inline image, see brandmail)",
	"console/routes/settings/mails.go": "the page of a mail's unsubscribe link",
	"console/listen/redirect.go":       `the "use HTTPS" page of the plain port`,
	"console/httpx/static.go":          "the page of a folder's redirect",
	"api/client_oidc_confirm.go":       "the question and the answers of a desktop client's sign-in",
	"api/client_oidc_handlers.go":      "the result page of a desktop client's sign-in",
}

var (
	writesPage = regexp.MustCompile(`(?i)<!doctype html|<html[ >]`)
	usesBadge  = regexp.MustCompile(`\bpoweredby\.(HTML|TextHTML|Text|LightPNG|DarkPNG)\b`)
)

// Every page the server writes itself carries the badge in custom mode. A
// Go file that writes an HTML document must be listed above and build the
// badge with this package, so a page added later cannot go without one:
// the test fails for it until it does.
func TestEveryServerPageHasTheBadge(t *testing.T) {
	root := filepath.Join("..", "..") // neodesk-server
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") && name != ".." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// comments may name <html>; only code counts
		var code []string
		for _, line := range strings.Split(string(source), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "//") {
				code = append(code, line)
			}
		}
		if !writesPage.MatchString(strings.Join(code, "\n")) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == "console/poweredby/poweredby.go" || rel == "console/poweredby/html.go" {
			return nil
		}
		found[rel] = true
		what, listed := pagesWithBadge[rel]
		switch {
		case !listed:
			t.Errorf("%s writes an HTML page and is not in pagesWithBadge: give the page the badge with poweredby.HTML or poweredby.TextHTML and list it", rel)
		case !usesBadge.Match(source):
			t.Errorf("%s (%s) writes an HTML page without the badge of package poweredby", rel, what)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for rel := range pagesWithBadge {
		if !found[rel] {
			t.Errorf("%s is listed but writes no HTML page any more: take it off the list", rel)
		}
	}
	if len(found) < len(pagesWithBadge) {
		t.Errorf("the walk found %d files, fewer than the %d known pages: it looks in the wrong place", len(found), len(pagesWithBadge))
	}
}
