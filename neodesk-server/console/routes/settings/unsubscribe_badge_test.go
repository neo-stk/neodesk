package settings_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The page of a mail's unsubscribe link, which the server writes itself,
// ends with the "Powered by NeoDesk" badge in custom branding mode and has
// no trace of it in NeoDesk mode. The page follows the reader's colour
// scheme, so it offers both files.
func TestUnsubscribePagePoweredBy(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	ctx := context.Background()
	page := func() string {
		// a link that names nothing: the same small page, with its text
		res := w.SignedOut().Do("GET", "/mail/unsubscribe?t=not-a-token", "")
		if !strings.Contains(res.Body, "<!DOCTYPE html>") {
			t.Fatalf("no page: %d %s", res.Status, res.Body)
		}
		return res.Body
	}
	if body := page(); strings.Contains(body, "neode.sk") || strings.Contains(body, "nd-powered-by") {
		t.Errorf("NeoDesk mode: the page carries the badge")
	}
	if err := w.Server.Deps().Branding.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	body := page()
	for _, want := range []string{
		`<footer class="nd-powered-by"`, `<a href="https://neode.sk"`, `alt="Powered by NeoDesk"`, `width="188" height="48"`,
		`media="(prefers-color-scheme: dark)"`, "data:image/svg+xml;base64,",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("custom mode: the page lacks %s", want)
		}
	}
	if at, end := strings.Index(body, `class="nd-powered-by"`), strings.Index(body, "</main>"); at < 0 || at > end || strings.Index(body, "</p>") > at {
		t.Errorf("the badge is not at the end of the page's content")
	}
	if err := w.Server.Deps().Branding.SetMode(ctx, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	if body := page(); strings.Contains(body, "neode.sk") {
		t.Errorf("back in NeoDesk mode: the page still carries the badge")
	}
}
