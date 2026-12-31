package mailintake

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
)

// crlf writes a mail as it comes off the wire.
func crlf(s string) []byte { return []byte(strings.ReplaceAll(s, "\n", "\r\n")) }

func TestParseReadsAPlainMail(t *testing.T) {
	p, err := Parse(crlf(`From: Anna Weber <Anna.Weber@Example.org>
To: support@fernhill-it.example
Subject: =?UTF-8?Q?Drucker_im_B=C3=BCro_druckt_nicht?=
Message-ID: <a1@example.org>
In-Reply-To: <x1@fernhill-it.example>
References: <x0@fernhill-it.example> <x1@fernhill-it.example>
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

Der Drucker im B=FCro druckt seit heute nicht mehr.
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.FromAddr != "anna.weber@example.org" || p.FromName != "Anna Weber" {
		t.Errorf("sender %q %q", p.FromAddr, p.FromName)
	}
	if p.Subject != "Drucker im Büro druckt nicht" {
		t.Errorf("subject %q", p.Subject)
	}
	if p.Text != "Der Drucker im Büro druckt seit heute nicht mehr." {
		t.Errorf("text %q", p.Text)
	}
	if p.MessageID != "<a1@example.org>" || strings.Join(p.InReplyTo, " ") != "<x1@fernhill-it.example>" ||
		strings.Join(p.References, " ") != "<x0@fernhill-it.example> <x1@fernhill-it.example>" {
		t.Errorf("ids %q %q %q", p.MessageID, p.InReplyTo, p.References)
	}
}

func TestParseTakesTheTextAndKeepsTheFiles(t *testing.T) {
	file := base64.StdEncoding.EncodeToString([]byte("PNG-bytes"))
	p, err := Parse(crlf(`From: anna@example.org
Subject: Screenshot
Content-Type: multipart/mixed; boundary="outer"

--outer
Content-Type: multipart/alternative; boundary="inner"

--inner
Content-Type: text/plain; charset=utf-8

The plain text.
--inner
Content-Type: text/html; charset=utf-8

<html><body><p>The <b>HTML</b> text.</p></body></html>
--inner--
--outer
Content-Type: image/png; name="screen shot.png"
Content-Disposition: attachment; filename="C:\Users\anna\screen shot.png"
Content-Transfer-Encoding: base64

` + file[:6] + "\n" + file[6:] + `
--outer--
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Text != "The plain text." {
		t.Errorf("text %q", p.Text)
	}
	if len(p.Files) != 1 || p.Files[0].Name != "screen shot.png" || p.Files[0].Type != "image/png" || string(p.Files[0].Data) != "PNG-bytes" {
		t.Errorf("files %+v", p.Files)
	}
	// a mail without a Message-ID gets the same made-up one each time
	again, _ := Parse(crlf("From: anna@example.org\nSubject: x\n\nbody\n"))
	twice, _ := Parse(crlf("From: anna@example.org\nSubject: x\n\nbody\n"))
	if again.MessageID == "" || again.MessageID != twice.MessageID || again.MessageID == p.MessageID {
		t.Errorf("made-up ids %q %q %q", again.MessageID, twice.MessageID, p.MessageID)
	}
}

func TestParseReadsAnHTMLOnlyMail(t *testing.T) {
	p, err := Parse(crlf(`From: anna@example.org
Subject: Hello
Content-Type: text/html; charset=utf-8

<html><head><style>p{color:red}</style></head><body><p>First &amp; second line<br>third</p><div>Thanks</div><script>alert(1)</script></body></html>
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Text != "First & second line\nthird\nThanks" {
		t.Errorf("text %q", p.Text)
	}
}

func TestParseDropsWhatIsTooMuch(t *testing.T) {
	var b strings.Builder
	b.WriteString("From: anna@example.org\nSubject: Many\nContent-Type: multipart/mixed; boundary=\"b\"\n\n--b\nContent-Type: text/plain\n\nText\x00 here\n")
	for i := 0; i < MaxFiles+2; i++ {
		b.WriteString("--b\nContent-Type: application/octet-stream\nContent-Disposition: attachment; filename=\"f" + strconv.Itoa(i) + ".bin\"\n\ndata\n")
	}
	b.WriteString("--b--\n")
	p, err := Parse(crlf(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != MaxFiles || strings.Join(p.Dropped, ",") != "f10.bin,f11.bin" {
		t.Errorf("%d files, dropped %v", len(p.Files), p.Dropped)
	}
	if strings.ContainsRune(p.Text, 0) || p.Text != "Text here" {
		t.Errorf("text %q", p.Text)
	}
	if _, err := Parse([]byte("no header at all")); err == nil {
		t.Error("a text without a header was read as a mail")
	}
}

func TestWithoutQuote(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"quoted lines and who wrote them": {
			"It works again, thanks.\n\nOn Mon, 3 May 2027 at 10:12, Support <support@fernhill-it.example> wrote:\n> Is it fixed?\n> \n> Mara", "It works again, thanks."},
		"german, the line broken in two": {
			"Danke!\n\nAm 03.05.2027 um 10:12 schrieb Fernhill IT\n<support@fernhill-it.example>:\n> Geht es wieder?", "Danke!"},
		"outlook's original message": {
			"Still broken.\n\n-----Original Message-----\nFrom: Support\nSent: Monday\n\nIs it fixed?", "Still broken."},
		"outlook's line of underscores": {
			"Still broken.\n\n________________________________\nVon: Support <support@fernhill-it.example>\nGesendet: Montag\n\nGeht es wieder?", "Still broken."},
		"nothing quoted":         {"Line one\nline two: with a colon:\n\nBye", "Line one\nline two: with a colon:\n\nBye"},
		"a quote in the middle":  {"> you asked\nYes it does.\n", "> you asked\nYes it does."},
		"only the quote is left": {"> everything is quoted", "> everything is quoted"},
	} {
		if got := WithoutQuote(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestSubjectAndTitle(t *testing.T) {
	for subject, want := range map[string]int64{
		"Re: [#12] Printer broken": 12, "[#7]": 7, "AW: [#0031] x": 31, "Printer #12": 0, "[12] Printer": 0, "[#x]": 0, "": 0,
		"[#12345678901] too long": 0,
	} {
		if got := SubjectTicket(subject); got != want {
			t.Errorf("SubjectTicket(%q) = %d, want %d", subject, got, want)
		}
	}
	if SubjectTicket(SubjectTag(4711)+" Printer") != 4711 {
		t.Error("a subject tag is not read back")
	}
	for _, c := range []struct{ subject, text, want string }{
		{"Printer broken", "x", "Printer broken"},
		{"Re: AW: [#12] Printer broken", "x", "Printer broken"},
		{"", "\n  The first line  \nsecond", "The first line"},
		{"  ", "", ""},
		{strings.Repeat("a", 300), "", strings.Repeat("a", MaxTitle-1) + "…"},
	} {
		if got := Title(c.subject, c.text); got != c.want {
			t.Errorf("Title(%q) = %q, want %q", c.subject, got, c.want)
		}
	}
}

func TestAutomatic(t *testing.T) {
	mail := func(headers string) *Parsed {
		p, err := Parse(crlf("Subject: x\n" + headers + "\n\nbody\n"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for headers, want := range map[string]string{
		"From: anna@example.org":                                                                            "",
		"From: anna@example.org\nAuto-Submitted: no":                                                        "",
		"From: anna@example.org\nPrecedence: first-class":                                                   "",
		"From: anna@example.org\nReturn-Path: <anna@example.org>":                                           "",
		"From: anna@example.org\nAuto-Submitted: auto-replied; owner-email=x":                               ReasonAutoReply,
		"From: anna@example.org\nAuto-Submitted: auto-notified":                                             ReasonAutoSubmitted,
		"From: anna@example.org\nAuto-Submitted: Auto-Replied":                                              ReasonAutoReply,
		"From: anna@example.org\nAuto-Submitted: auto-generated":                                            ReasonAutoSubmitted,
		"From: anna@example.org\nX-Autoreply: yes":                                                          ReasonAutoReply,
		"From: anna@example.org\nX-Autorespond: Out of office":                                              ReasonAutoReply,
		"From: anna@example.org\nX-Auto-Response-Suppress: All":                                             ReasonAutoReply,
		"From: anna@example.org\nPrecedence: bulk":                                                          ReasonBulk,
		"From: anna@example.org\nPrecedence: Junk":                                                          ReasonBulk,
		"From: news@example.org\nPrecedence: list":                                                          ReasonBulk,
		"From: anna@example.org\nPrecedence: auto_reply":                                                    ReasonAutoReply,
		"From: anna@example.org\nReturn-Path: <>":                                                           ReasonBounce,
		"From: MAILER-DAEMON@mx.example.org":                                                                ReasonBounce,
		"From: Mail Delivery <postmaster@example.org>":                                                      ReasonBounce,
		"From: anna@example.org\nX-Failed-Recipients: b@example.org":                                        ReasonBounce,
		"From: mx@example.org\nContent-Type: multipart/report; report-type=delivery-status; boundary=\"r\"": ReasonBounce,
		"From: anna@example.org\n" + TicketHeader + ": 12":                                                  ReasonOwnMail,
	} {
		if got := Automatic(mail(headers)); got != want {
			t.Errorf("%q: got %q, want %q", headers, got, want)
		}
	}
}
