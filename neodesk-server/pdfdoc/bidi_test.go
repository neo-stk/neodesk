package pdfdoc

import (
	"fmt"
	"strings"

	"github.com/go-text/typesetting/di"
	"testing"
)

// visual is a laid-out line as the reader sees it, left to right: the
// runs in their drawn order, the text of a right-to-left run reversed.
// Bidi marks and isolates, which draw nothing, are left out.
func visual(l line) string {
	var b strings.Builder
	for _, run := range l.runs {
		text := []rune(string(l.text[run.Runes.Offset : run.Runes.Offset+run.Runes.Count]))
		if run.Direction.Progression() == di.TowardTopLeft { // right to left
			for i, j := 0, len(text)-1; i < j; i, j = i+1, j-1 {
				text[i], text[j] = text[j], text[i]
			}
		}
		for _, r := range text {
			if r != '‎' && r != '‏' && (r < '⁦' || r > '⁩') {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// TestCellsTakeTheirOwnDirection: every cell is a paragraph of its own
// whose direction its first strong character decides, a left-to-right
// one when it has none (what dir="auto" does in a browser). The expected
// orders are the ones the Unicode bidi algorithm gives, and the ones
// Chromium draws for the same text in a dir="auto" element of a
// right-to-left page.
func TestCellsTakeTheirOwnDirection(t *testing.T) {
	for _, c := range []struct {
		rtl         bool
		text, shown string
	}{
		// an ID or a number has no strong character: left to right
		{true, "123 456 789", "123 456 789"},
		{true, "T-1042", "T-1042"},
		{true, "bs-7f3a91", "bs-7f3a91"},
		// a Latin sentence keeps its full stop at its end
		{true, "VPN profile renewed.", "VPN profile renewed."},
		{true, "Mailbox quota raised.", "Mailbox quota raised."},
		// an Arabic sentence with a Latin product name and a number
		{true, "تم تحديث Windows 11 على الجهاز 3 مرات.", ".تارم 3 زاهجلا ىلع Windows 11 ثيدحت مت"},
		{false, "تم تحديث Windows 11 على الجهاز 3 مرات.", ".تارم 3 زاهجلا ىلع Windows 11 ثيدحت مت"},
		// formatter output that starts with a right-to-left mark keeps it:
		// Intl's ar-EG amount, as Chromium draws it
		{true, "‏١٬٥٠٠ JP¥", "¥JP ١٬٥٠٠"},
		// the same amount with its Latin symbol isolated
		{true, "‏١٬٥٠٠ ⁦JP¥⁩", "JP¥ ١٬٥٠٠"},
		{false, "Fixed it, 2 Dec 2026", "Fixed it, 2 Dec 2026"},
	} {
		d, err := New(Options{Paper: "A4", Language: "ar", RTL: c.rtl})
		if err != nil {
			t.Fatal(err)
		}
		lines := d.lines(c.text, 10, 400)
		if len(lines) != 1 {
			t.Fatalf("%q: %d lines", c.text, len(lines))
		}
		if got := visual(lines[0]); got != c.shown {
			t.Errorf("rtl page %v, %q is shown as %q, want %q", c.rtl, c.text, got, c.shown)
		}
	}
}

// TestCellsStartAtThePagesStartSide: a left-to-right value in a
// right-to-left page still ends at the column's right edge, and a
// right-to-left value in a left-to-right page starts at its left edge.
func TestCellsStartAtThePagesStartSide(t *testing.T) {
	for _, c := range []struct {
		rtl  bool
		text string
	}{{true, "VPN profile renewed."}, {false, "تقرير العمل"}} {
		d, err := New(Options{Paper: "A4", Language: "ar", RTL: c.rtl})
		if err != nil {
			t.Fatal(err)
		}
		d.Row("label", c.text, 130, 10)
		content := d.pages[0].String()
		x := firstGlyphX(t, content, c.text)
		valueWidth := d.TextWidth() - 130 - 12
		l := d.lines(c.text, 10, valueWidth)[0]
		// the value column is right of the labels, left of them in a
		// right-to-left page
		want := d.margin + 130 + 12
		if c.rtl {
			want = d.margin + valueWidth - l.advance
		}
		if x < want-0.01 || x > want+0.01 {
			t.Errorf("rtl page %v: %q starts at x %.2f, want %.2f", c.rtl, c.text, x, want)
		}
	}
}

// firstGlyphX is the x of the first glyph drawn in the line whose
// ActualText is text.
func firstGlyphX(t *testing.T, content, text string) float64 {
	t.Helper()
	at := strings.Index(content, "/ActualText "+textString(text))
	if at < 0 {
		t.Fatalf("no line %q in %s", text, content)
	}
	var x, y float64
	rest := content[at:]
	i := strings.Index(rest, " Tm ")
	fields := strings.Fields(rest[:i])
	if _, err := fmt.Sscanf(fields[len(fields)-2]+" "+fields[len(fields)-1], "%f %f", &x, &y); err != nil {
		t.Fatal(err)
	}
	return x
}
