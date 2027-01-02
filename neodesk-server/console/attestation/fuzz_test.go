package attestation

import (
	"context"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
)

// FuzzSignInBadge feeds stored settings of any text to the sign-in badge.
// Whatever the settings hold, the badge is null or has a tier, a brand
// and a title, and the brand and title are clean text within their
// limits.
func FuzzSignInBadge(f *testing.F) {
	f.Add(`{"tier":"iron","valid":true}`, `{"badge_title":"x","tier_labels":{"iron":"y"}}`, "NeoDesk")
	f.Add(`{"tier":["iron"]}`, `[]`, "")
	f.Add(`{"tier":{"toString":1}}`, `{"badge_title":{"toString":1}}`, "  \x01  ")
	f.Add(`{"tier":"__proto__"}`, `null`, "Brand")
	f.Add(`{"tier":"constructor"}`, `{"badge_title":"\ud83d"}`, "\xed\xa0\xbd")
	f.Fuzz(func(t *testing.T, result, config, brand string) {
		settings := newMapSettings()
		settings.rows[ResultKey] = &result
		settings.rows[BadgeConfigKey] = &config
		badge := SignInBadge(context.Background(), settings, brand, func(key string) string { return key })
		if badge == nil {
			return
		}
		if got := strings.Join(badge.Keys(), ","); got != "tier,brand,badge_title,tier_label" {
			t.Fatalf("keys %s", got)
		}
		for _, key := range []string{"brand", "badge_title"} {
			text := badge.Text(key)
			if text == "" || strings.ContainsAny(text, "\x00\x1f\x7f") {
				t.Fatalf("%s = %q", key, text)
			}
		}
		if n := jsjson.Length(badge.Text("brand")); n > BadgeTitleMax {
			t.Fatalf("brand of %d units", n)
		}
		_ = branding.Stringify(badge)
	})
}

// FuzzNormalizeBadgeConfig feeds any request body to the badge texts.
// They either fail with JavaScript's TypeError or come out clean: no
// control characters, no white space at the start, within the limits.
// White space at the end is left only by a cut at the limit, and reading
// the stored texts again removes just that.
func FuzzNormalizeBadgeConfig(f *testing.F) {
	f.Add(`{"badge_title":"  Custom\u0000 title  ","tier_labels":{"bronze":"Starter","iron":7}}`)
	f.Add(`{"badge_title":{"toString":1}}`)
	f.Add(`{"tier_labels":["a"],"badge_title":[1,[2,null]]}`)
	f.Add(`{"badge_title":"😀\ud83d"}`)
	f.Add(`[]`)
	f.Add(`not json`)
	f.Fuzz(func(t *testing.T, body string) {
		c, err := NormalizeBadgeConfig(body)
		if err != nil {
			if branding.Message(err) != "Cannot convert object to primitive value" {
				t.Fatalf("error %v", err)
			}
			return
		}
		again, err := NormalizeBadgeConfig(branding.Stringify(c.Object()))
		if err != nil {
			t.Fatalf("stored texts fail: %v", err)
		}
		texts := append([]string{c.BadgeTitle}, c.TierLabels[:]...)
		reread := append([]string{again.BadgeTitle}, again.TierLabels[:]...)
		for i, text := range texts {
			limit := BadgeLabelMax
			if i == 0 {
				limit = BadgeTitleMax
			}
			n := jsjson.Length(text)
			trimmed := branding.Trim(text)
			if n > limit || strings.ContainsAny(text, "\x00\x01\x1f\x7f") || !strings.HasPrefix(text, trimmed) ||
				(trimmed != text && n != limit) {
				t.Fatalf("text %d = %q", i, text)
			}
			if reread[i] != trimmed {
				t.Fatalf("text %d %q reads back as %q", i, text, reread[i])
			}
		}
	})
}
