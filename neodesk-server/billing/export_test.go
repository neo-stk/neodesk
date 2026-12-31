package billing

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/pdfdoc/pdftest"
)

func TestWriteReportsCSV(t *testing.T) {
	data, err := WriteReportsCSV([]ReportExportRow{{
		SessionID: "s1", DeviceID: "dev", Summary: "Fixed issue", BilledMin: 75,
		AmountMinor: 123450, Currency: "EUR", CreatedAt: time.Date(2026, 12, 2, 14, 3, 5, 123456789, time.FixedZone("CET", 3600)),
	}, {
		SessionID: "s2", AmountMinor: 1235, Currency: "JPY", CreatedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "\xef\xbb\xbfsession_id,") || !strings.Contains(string(data), "\r\n") {
		t.Fatalf("not a CSV with a byte order mark and CRLF: %q", data)
	}
	rows := readCSV(t, data)
	if len(rows) != 3 {
		t.Fatalf("%d lines, want 3: %q", len(rows), rows)
	}
	col := map[string]int{}
	for i, name := range rows[0] {
		col[name] = i
	}
	for i, want := range []struct{ minutes, amount, currency, at string }{
		{"75", "1234.50", "EUR", "2026-12-02T13:03:05.123Z"},
		{"0", "1235", "JPY", "2026-12-02T00:00:00.000Z"},
	} {
		row := rows[i+1]
		if row[col["billed_minutes"]] != want.minutes || row[col["amount"]] != want.amount || row[col["currency"]] != want.currency {
			t.Errorf("row %d = %q, want %s minutes, %s %s", i+1, row, want.minutes, want.amount, want.currency)
		}
		at, err := time.Parse(time.RFC3339Nano, row[col["created_at"]])
		if err != nil || row[col["created_at"]] != want.at || at.Location() != time.UTC {
			t.Errorf("row %d created_at = %q, want %q", i+1, row[col["created_at"]], want.at)
		}
	}
}

// readCSV parses an export as a spreadsheet would: the byte order mark
// stripped, then encoding/csv.
func readCSV(t *testing.T, data []byte) [][]string {
	t.Helper()
	text, ok := strings.CutPrefix(string(data), "\xef\xbb\xbf")
	if !ok {
		t.Fatalf("no byte order mark: %q", data)
	}
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	return records
}

func TestReportsCSVKeepsFormulasAsText(t *testing.T) {
	data, err := WriteReportsCSV([]ReportExportRow{{
		SessionID: "s1", DeviceID: "dev", OrgID: "org", OperatorID: "@op",
		Summary: `=HYPERLINK("http://x","y")`, Category: "+cmd", TicketRef: "-1+2",
		AmountMinor: -500, Currency: "EUR", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}, {
		SessionID: "s2", Summary: "\tcalc", Category: "\rx", TicketRef: "T-1 = done",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	rows := readCSV(t, data)
	want := [][]string{
		{"s1", "dev", "org", "'@op", `'=HYPERLINK("http://x","y")`, "'+cmd", "'-1+2", "0", "-5.00", "EUR", "2026-01-02T03:04:05.000Z"},
		{"s2", "", "", "", "'\tcalc", "'\rx", "T-1 = done", "0", "0.00", "", "2026-01-02T03:04:05.000Z"},
	}
	for i, w := range want {
		got := rows[i+1]
		if strings.Join(got, "|") != strings.Join(w, "|") {
			t.Errorf("row %d = %q, want %q", i+1, got, w)
		}
	}
}

func TestSessionsCSVKeepsFormulasAsText(t *testing.T) {
	ended := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	data, err := WriteSessionsCSV([]SessionExportRow{{
		ID: "=1+1", OrgID: "+org", DeviceID: "-dev", OperatorID: "@op", Status: "ended",
		BillingPhase: "overage", BilledMinutes: 3, AmountOverageMinor: -150, Currency: "EUR",
		StartedAt: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), EndedAt: &ended,
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	rows := readCSV(t, data)
	want := []string{"'=1+1", "'+org", "'-dev", "'@op", "ended", "overage", "3", "-1.50", "EUR", "2026-01-02T03:00:00.000Z", "2026-01-02T04:00:00.000Z"}
	if strings.Join(rows[1], "|") != strings.Join(want, "|") {
		t.Errorf("row = %q, want %q", rows[1], want)
	}
}

func TestReadReportsCSVReadsWhatWriteWrites(t *testing.T) {
	in := []ReportExportRow{{
		SessionID: "s1", DeviceID: "dev", OrgID: "=org", OperatorID: "'=op", Summary: "two\nlines, \"quoted\"", Category: "software",
		TicketRef: "T-1", BilledMin: 75, AmountMinor: 123450, Currency: "EUR", CreatedAt: time.Date(2026, 12, 2, 14, 3, 5, 123e6, time.UTC),
	}, {SessionID: "s2", AmountMinor: 1235, Currency: "JPY", CreatedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}}
	data, err := WriteReportsCSV(in, false)
	if err != nil {
		t.Fatal(err)
	}
	out, more, err := ReadReportsCSV(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(in) {
		t.Fatalf("%d rows back, want %d", len(out), len(in))
	}
	for i := range in {
		if fmt.Sprint(out[i]) != fmt.Sprint(in[i]) {
			t.Errorf("row %d back as %+v, want %+v", i, out[i], in[i])
		}
	}
	if more {
		t.Error("a file with every report says that it leaves some out")
	}
}

// An export without the older rows says so in its last line, the CSV and
// the PDF made from it.
func TestAnExportSaysWhenOlderRowsAreMissing(t *testing.T) {
	in := []ReportExportRow{{SessionID: "s1", Currency: "EUR", CreatedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}}
	data, err := WriteReportsCSV(in, true)
	if err != nil {
		t.Fatal(err)
	}
	if lines := readCSV(t, data); len(lines) != 3 || lines[2][0] != "Only the newest rows are in this file: 1" {
		t.Errorf("the reports' CSV: %q", lines)
	}
	rows, more, err := ReadReportsCSV(data)
	if err != nil || !more || len(rows) != 1 {
		t.Fatalf("read back: %d rows, more %v, %v", len(rows), more, err)
	}
	labels := germanLabels()
	labels.Cut = "Aufgeführt ist nur der neueste."
	pdf, err := WriteReportsPDF(rows, more, labels, humanize.New(humanize.Prefs{Language: "de"}), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if texts, _ := pdfTexts(t, pdf); !strings.Contains(strings.Join(texts, "\n"), labels.Cut) {
		t.Errorf("the PDF: %q", texts)
	}
	data, err = WriteSessionsCSV([]SessionExportRow{{ID: "s1", Currency: "EUR"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if lines := readCSV(t, data); len(lines) != 3 || lines[2][0] != "Only the newest rows are in this file: 1" {
		t.Errorf("the sessions' CSV: %q", lines)
	}
}

// pdfTexts are the texts a PDF holds for search and copy and its
// content streams, unpacked.
func pdfTexts(t *testing.T, pdf []byte) (texts []string, content string) {
	t.Helper()
	content, err := pdftest.Content(pdf)
	if err != nil {
		t.Fatal(err)
	}
	if texts, err = pdftest.Texts(pdf); err != nil {
		t.Fatal(err)
	}
	return texts, content
}

func germanLabels() PDFLabels {
	return PDFLabels{Language: "de", Title: "Arbeitsberichte", Created: "Erstellt", TimeZone: "Zeitzone", Session: "Sitzung",
		Device: "Gerät", Organization: "Organisation", Operator: "Techniker", Time: "Zeit", Billed: "Abgerechnet",
		Amount: "Betrag", Category: "Kategorie", Ticket: "Ticket", Summary: "Durchgeführte Arbeiten", None: "Keine Arbeitsberichte"}
}

func japaneseLabels() PDFLabels {
	return PDFLabels{Language: "ja", Title: "作業レポート", Created: "作成日時", TimeZone: "タイムゾーン", Session: "セッション",
		Device: "デバイス", Organization: "組織", Operator: "オペレーター", Time: "日時", Billed: "請求時間",
		Amount: "金額", Category: "カテゴリ", Ticket: "チケット", Summary: "作業内容", None: "作業レポートはありません"}
}

func TestReportsPDFEmbedsItsFontAndShowsEveryLabel(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	rows := []ReportExportRow{{
		SessionID: "s1", DeviceID: "123456789", OperatorID: "anna", Summary: "Drucker neu eingerichtet", Category: "hardware",
		BilledMin: 75, AmountMinor: 123450, Currency: "EUR", CreatedAt: time.Date(2026, 12, 2, 13, 3, 0, 0, time.UTC),
	}}
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		labels PDFLabels
		reader humanize.Reader
		want   []string
	}{
		{germanLabels(), humanize.New(humanize.Prefs{Language: "de", Zone: berlin}),
			[]string{"Arbeitsberichte", "Gerät", "Durchgeführte Arbeiten", "02.12.2026, 14:03", "1 Std., 15 Min.", "1.234,50 €", "Europe/Berlin"}},
		{japaneseLabels(), humanize.New(humanize.Prefs{Language: "ja", Zone: berlin}),
			[]string{"作業レポート", "デバイス", "作業内容", "2026/12/02 14:03", "1.234,50 €"}},
	} {
		pdf, err := WriteReportsPDF(rows, false, c.labels, c.reader, now)
		if err != nil {
			t.Fatal(err)
		}
		texts, content := pdfTexts(t, pdf)
		all := strings.Join(texts, "\n")
		for _, w := range c.want {
			if w == "1 Std., 15 Min." {
				w = c.reader.Duration(75 * time.Minute)
			}
			if w == "1.234,50 €" {
				w = c.reader.Money(123450, "EUR", 2)
			}
			if !strings.Contains(all, w) {
				t.Errorf("%s: the PDF lacks %q:\n%s", c.labels.Language, w, all)
			}
		}
		if strings.ContainsAny(all, "?\uFFFD") {
			t.Errorf("%s: a text has a question mark or a replacement character:\n%s", c.labels.Language, all)
		}
		if strings.Contains(content, "<0000> Tj") {
			t.Errorf("%s: a character is drawn as the empty box of a font that lacks it", c.labels.Language)
		}
		if !bytes.Contains(pdf, []byte("/Subtype /CIDFontType2")) || !bytes.Contains(pdf, []byte("/FontFile2 ")) || bytes.Contains(pdf, []byte("/Helvetica")) {
			t.Errorf("%s: the PDF does not embed its font", c.labels.Language)
		}
		if strings.Contains(c.labels.Title, "—") || bytes.Contains(pdf, []byte("\xe2\x80\x94")) {
			t.Errorf("%s: an em dash in the PDF", c.labels.Language)
		}
	}
}

func TestReportsPDFPaper(t *testing.T) {
	for lang, box := range map[string]string{"en-US": "/MediaBox [0 0 612.00 792.00]", "en-GB": "/MediaBox [0 0 595.28 841.89]", "de": "/MediaBox [0 0 595.28 841.89]"} {
		reader := humanize.New(humanize.Prefs{Language: "en", AcceptLanguage: lang})
		if lang == "de" {
			reader = humanize.New(humanize.Prefs{Language: "de"})
		}
		pdf, err := WriteReportsPDF(nil, false, germanLabels(), reader, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(pdf, []byte(box)) {
			t.Errorf("%s: no %s", lang, box)
		}
		if texts, _ := pdfTexts(t, pdf); !slices.Contains(texts, "Keine Arbeitsberichte") {
			t.Errorf("%s: an empty export does not say so: %q", lang, texts)
		}
	}
}

func TestReportsPDFHoldsEveryReport(t *testing.T) {
	var rows []ReportExportRow
	for i := 1; i <= 40; i++ {
		rows = append(rows, ReportExportRow{
			SessionID: fmt.Sprintf("session-%02d", i), DeviceID: "dev", Summary: "Fixed it",
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		})
	}
	pdf, err := WriteReportsPDF(rows, false, germanLabels(), humanize.New(humanize.Prefs{Language: "de"}), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	texts, _ := pdfTexts(t, pdf)
	for _, r := range rows {
		if !slices.Contains(texts, r.SessionID) {
			t.Fatalf("%s is missing from the PDF", r.SessionID)
		}
	}
	pages := bytes.Count(pdf, []byte("/Type /Page "))
	if pages < 2 || !bytes.Contains(pdf, []byte(fmt.Sprintf("/Count %d", pages))) {
		t.Fatalf("%d page objects for 40 reports", pages)
	}
}

func TestReportsPDFRightToLeft(t *testing.T) {
	labels := germanLabels()
	labels.Language, labels.RTL, labels.Title = "ar", true, "تقارير العمل"
	pdf, err := WriteReportsPDF(nil, false, labels, humanize.New(humanize.Prefs{Language: "ar"}), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	texts, content := pdfTexts(t, pdf)
	if !slices.Contains(texts, "تقارير العمل") || strings.Contains(content, "<0000> Tj") {
		t.Fatalf("the Arabic title is not in the PDF: %q", texts)
	}
	// the title ends at the right margin: its last glyph sits far right
	first := regexp.MustCompile(`1 0 0 1 ([0-9.]+) [0-9.]+ Tm`).FindStringSubmatch(content)
	if x, _ := strconv.ParseFloat(first[1], 64); x < 300 {
		t.Errorf("the right-to-left title starts at x %.0f, on the left half of the page", x)
	}
}

// TestArabicAmountsKeepTheirSymbol: Intl writes 1500 yen for ar-EG as
// RLM "١٬٥٠٠" NBSP "JP¥"; drawn as it is, a right-to-left line shows
// "¥JP ١٬٥٠٠" (Chromium does the same). The PDF isolates the Latin symbol
// so it reads "JP¥", left of the number as Intl places it.
func TestArabicAmountsKeepTheirSymbol(t *testing.T) {
	labels := germanLabels()
	labels.Language, labels.RTL = "ar", true
	reader := humanize.New(humanize.Prefs{Language: "ar", AcceptLanguage: "ar-EG"})
	rows := []ReportExportRow{{SessionID: "s1", AmountMinor: 1500, Currency: "JPY", CreatedAt: time.Date(2026, 12, 2, 13, 3, 0, 0, time.UTC)}}
	pdf, err := WriteReportsPDF(rows, false, labels, reader, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	texts, _ := pdfTexts(t, pdf)
	want := strings.Replace(reader.Money(1500, "JPY", 0), "JP¥", "\u2066JP¥\u2069", 1)
	if !slices.Contains(texts, want) {
		t.Errorf("the amount is not %q:\n%q", want, texts)
	}
	if got := isolateLatin("\u200f١٬٢٣٤٫٥٠\u00a0US$ und €"); got != "\u200f١٬٢٣٤٫٥٠\u00a0\u2066US$\u2069 \u2066und\u2069 €" {
		t.Errorf("isolateLatin: %q", got)
	}
}
