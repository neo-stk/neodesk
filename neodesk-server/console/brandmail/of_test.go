package brandmail_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/brandmail"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/gate"
)

// The mails follow the branding mode: in custom mode they show the
// hoster's name and accent and carry the badge, in NeoDesk mode they are
// NeoDesk's own mails although the hoster's values are stored, and back in
// custom mode the hoster's values return.
func TestOfFollowsTheBrandingMode(t *testing.T) {
	ctx := context.Background()
	b, err := branding.New(branding.Options{DB: storetest.Migrated(t)})
	if err != nil {
		t.Fatal(err)
	}
	b.LoadBranding(ctx)
	mail := func() brandmail.Built {
		m := brandmail.Mail{Subject: "s", Heading: "h", Why: "w"}
		return brandmail.Render(m, brandmail.Of(b), "")
	}
	isNeoDesk := func(what string) {
		t.Helper()
		brand, built := brandmail.Of(b), mail()
		if brand.Server != "NeoDesk" || brand.OwnName() || brand.PoweredBy || brand.Accent != "" && brandmail.Accent(brand.Accent) == "#c2410c" {
			t.Errorf("%s: %+v, want NeoDesk's own branding", what, brand)
		}
		if strings.Contains(built.HTML, "nd-badge") || strings.Contains(built.Text, "neode.sk") || strings.Contains(built.HTML, "Nordlicht") {
			t.Errorf("%s: the mail carries the badge or the hoster's name", what)
		}
	}
	isNeoDesk("an untouched server")

	if err := b.SaveBranding(ctx, branding.NewObject()); err != nil {
		t.Fatal(err)
	}
	updates, err := branding.ParseJSON([]byte(`{"app_name":"Nordlicht IT","colors":{"accent_blue":"#c2410c"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SaveBranding(ctx, updates); err != nil {
		t.Fatal(err)
	}
	isNeoDesk("a saved branding before the switch to custom mode")
	if err := b.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	isCustom := func(what string) {
		t.Helper()
		brand, built := brandmail.Of(b), mail()
		if brand.Server != "Nordlicht IT" || !brand.PoweredBy {
			t.Errorf("%s: %+v, want the hoster's name and the badge", what, brand)
		}
		if !strings.Contains(built.HTML, `<a class="nd-badge`) || !strings.HasSuffix(built.Text, "Powered by NeoDesk, https://neode.sk\n") || !strings.Contains(built.HTML, "Nordlicht IT") {
			t.Errorf("%s: the mail lacks the badge or the hoster's name:\n%s", what, built.Text)
		}
	}
	isCustom("custom mode")

	if err := b.SetMode(ctx, brandmode.NeoDesk); err != nil {
		t.Fatal(err)
	}
	isNeoDesk("NeoDesk mode with a stored branding")
	if err := b.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	isCustom("back in custom mode")

	// The stored switch cannot take the badge off the mails, unless the
	// server may hide it
	if err := b.SaveBranding(ctx, branding.NewObject()); err != nil {
		t.Fatal(err)
	}
	t.Run("gate open", func(t *testing.T) {
		gate.OpenHidePoweredBy(t)
		off, _ := branding.ParseJSON([]byte(`{"show_powered_by":"false"}`))
		if err := b.SaveBranding(ctx, off); err != nil {
			t.Fatal(err)
		}
		if brand := brandmail.Of(b); brand.PoweredBy || strings.Contains(mail().HTML, "nd-badge") {
			t.Errorf("gate open and the switch off: the mail still carries the badge")
		}
	})
	isCustom("gate closed again, the switch stored off")
}
