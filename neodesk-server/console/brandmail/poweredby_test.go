package brandmail

import (
	"bytes"
	"image/png"
	"regexp"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/poweredby"
)

func custom() Branding {
	return Branding{Server: "Acme IT", Host: "desk.acme.example", Accent: "#c2410c", PoweredBy: true}
}

var badgeLink = regexp.MustCompile(`<a class="nd-badge[^"]*" href="([^"]+)"[^>]*>(.*?)</a>`)

// With PoweredBy a mail carries the badge under its footer: in the HTML
// part as a link to neode.sk around the light and the dark image, in the
// text part as the last line. Without it there is no trace of it.
func TestPoweredByBadge(t *testing.T) {
	for _, unsubscribe := range []string{"", "https://desk.acme.example/mail/unsubscribe?t=a"} {
		m := sample()
		if unsubscribe != "" {
			m.Unsubscribe, m.TurnOff = "chat", "Turn these off in your profile."
		}
		built := Render(m, custom(), unsubscribe)
		found := badgeLink.FindAllStringSubmatch(built.HTML, -1)
		if len(found) != 1 || found[0][1] != "https://neode.sk" {
			t.Fatalf("badge links in the HTML: %v", found)
		}
		inner := found[0][2]
		if !strings.Contains(inner, `src="cid:`+cidBadgeLight+`"`) || !strings.Contains(inner, `src="cid:`+cidBadgeDark+`"`) {
			t.Errorf("the badge link lacks the light or the dark image: %s", inner)
		}
		// It comes after the footer's last line, inside the footer's cell
		foot := strings.LastIndex(built.HTML, "You get this because Jana invited you.")
		if at := strings.Index(built.HTML, `class="nd-badge`); foot < 0 || at < foot {
			t.Errorf("the badge is not under the footer (footer at %d, badge at %d)", foot, at)
		}
		if unsubscribe != "" {
			if at, off := strings.Index(built.HTML, `class="nd-badge`), strings.Index(built.HTML, "mail.unsubscribe"); off < 0 || at < off {
				t.Errorf("the badge is above the unsubscribe link")
			}
		}
		carried(t, built)
		// The text part ends with the one line (tr answers the key, which
		// counts as no translation, so the words are English)
		if !strings.HasSuffix(built.Text, "\n\nPowered by NeoDesk, https://neode.sk\n") {
			t.Errorf("the text part does not end with the badge's line:\n%s", built.Text)
		}

		plain := Render(m, Branding{Server: "Acme IT", Host: "desk.acme.example", Accent: "#c2410c"}, unsubscribe)
		for part, body := range map[string]string{"html": plain.HTML, "text": plain.Text} {
			for _, trace := range []string{"neode.sk", "powered", "Powered", cidBadgeLight, cidBadgeDark, "nd-badge\""} {
				if strings.Contains(body, trace) {
					t.Errorf("without PoweredBy the %s part has %q", part, trace)
				}
			}
		}
		for _, img := range plain.Inline {
			if img.ID == cidBadgeLight || img.ID == cidBadgeDark {
				t.Errorf("without PoweredBy the mail carries %s", img.ID)
			}
		}
	}
}

// The badge's words are the image's alternative text and the text line,
// in the mail's language; without a translation they are English. The
// image itself is not translated.
func TestPoweredByLabel(t *testing.T) {
	german := func(key string, vars map[string]any) string {
		if key == poweredby.LabelKey {
			return "Betrieben mit NeoDesk"
		}
		return tr(key, vars)
	}
	m := sample()
	m.T, m.Lang = german, "de"
	built := Render(m, custom(), "")
	if got := strings.Count(built.HTML, `alt="Betrieben mit NeoDesk"`); got != 2 {
		t.Errorf("%d images with the German alternative text, want the light and the dark one", got)
	}
	if !strings.HasSuffix(built.Text, "\nBetrieben mit NeoDesk, https://neode.sk\n") {
		t.Errorf("text part:\n%s", built.Text)
	}
	// no translation at hand: a Translate that answers the key, or none
	for _, translate := range []Translate{nil, func(key string, _ map[string]any) string { return key }, func(string, map[string]any) string { return "" }} {
		m.T = translate
		built = Render(m, custom(), "")
		if strings.Count(built.HTML, `alt="Powered by NeoDesk"`) != 2 || !strings.HasSuffix(built.Text, "\nPowered by NeoDesk, https://neode.sk\n") {
			t.Errorf("without a translation the badge is not English:\n%s", built.Text)
		}
	}
	// a hostile translation cannot break out of the attribute
	m.T = func(key string, _ map[string]any) string { return `"><script>alert(1)</script>` }
	if html := Render(m, custom(), "").HTML; strings.Contains(html, "<script>") {
		t.Error("the alternative text is not escaped")
	}
}

// The badge is the brand's artwork as it is: the dark file as built, the
// light file pixel for pixel on the white plate that keeps it readable in
// clients that darken a mail without touching its images. It is shown at
// its smallest size, 48 pixels high, never smaller, with the clear space
// the brand asks for above it and the footer's own space below.
func TestPoweredByArtwork(t *testing.T) {
	built := Render(sample(), custom(), "")
	byID := map[string][]byte{}
	for _, img := range built.Inline {
		byID[img.ID] = img.Data
	}
	if !bytes.Equal(byID[cidBadgeDark], poweredby.DarkPNG) {
		t.Error("the dark badge is not the artwork's file")
	}
	art, err := png.Decode(bytes.NewReader(poweredby.LightPNG))
	if err != nil {
		t.Fatal(err)
	}
	plate, err := png.Decode(bytes.NewReader(byID[cidBadgeLight]))
	if err != nil {
		t.Fatal(err)
	}
	ab, pb := art.Bounds(), plate.Bounds()
	if ab.Dx() != 2*poweredby.Width || ab.Dy() != 2*poweredby.Height {
		t.Errorf("the artwork is %v, want twice %d by %d", ab, poweredby.Width, poweredby.Height)
	}
	if pb.Dx() != ab.Dx()+2*platePad || pb.Dy() != ab.Dy()+2*platePad {
		t.Fatalf("the plate is %v around artwork of %v", pb, ab)
	}
	if r, g, b, a := plate.At(pb.Dx()/2, 2).RGBA(); a != 0xffff || r != 0xffff || g != 0xffff || b != 0xffff {
		t.Error("the plate is not opaque white")
	}
	same := 0
	for y := ab.Min.Y; y < ab.Max.Y; y++ {
		for x := ab.Min.X; x < ab.Max.X; x++ {
			ar, ag, abl, aa := art.At(x, y).RGBA()
			if aa != 0xffff {
				continue
			}
			pr, pg, pbl, _ := plate.At(x+platePad, y+platePad).RGBA()
			if pr != ar || pg != ag || pbl != abl {
				t.Fatalf("pixel %d,%d of the badge changed on the plate", x, y)
			}
			same++
		}
	}
	if same == 0 {
		t.Fatal("no opaque pixel of the badge found")
	}

	// The size in the mail: the plate is 8 pixels larger on each side and
	// pulled out by that, so the artwork is 188 by 48; the dark image
	// gets the same size from the dark style sheet
	for _, want := range []string{
		`src="cid:` + cidBadgeLight + `" alt="Powered by NeoDesk" width="204" height="64" style="display: block; width: 204px; height: 64px; margin: 16px -8px -8px -8px;`,
		`.nd-dark-badge { width: 188px !important; height: 48px !important; margin-top: 24px !important; }`,
	} {
		if !strings.Contains(built.HTML, want) {
			t.Errorf("the HTML lacks %q", want)
		}
	}
	if poweredby.Height < 48 || badgeGap < poweredby.ClearSpace {
		t.Errorf("badge %d high with %d above it: under the brand's minimum of 48 and its clear space of %d", poweredby.Height, badgeGap, poweredby.ClearSpace)
	}
	// Nothing is drawn around it: no border, background or radius on the link
	link := regexp.MustCompile(`<a class="nd-badge[^>]*>`).FindString(built.HTML)
	for _, drawn := range []string{"border", "background", "radius", "box-shadow"} {
		if strings.Contains(link, drawn) {
			t.Errorf("the badge's link draws a %s: %s", drawn, link)
		}
	}
}
