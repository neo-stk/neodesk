package commercialization_test

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/pdfdoc/pdftest"
)

// TestReportsPDFIsTheReaders: the console writes the work reports PDF
// from the API server's CSV for the account that asks: the amount, dates
// and durations in the formats of its browser, on US Letter for a reader
// in the US and A4 otherwise, named after the day. (The test console's
// language files lack the PDF's texts, so the labels show as their keys;
// TestPDFLabelsInEveryLanguage covers them.)
func TestReportsPDFIsTheReaders(t *testing.T) {
	api := routetest.NewAPI()
	api.On("GET /api/billing/reports/export?format=csv", 200, "\xef\xbb\xbfsession_id,device_id,org_id,operator_id,summary,category,ticket_ref,billed_minutes,amount,currency,created_at\r\n"+
		"s2,123456789,,e2e_operator,Drucker eingerichtet,hardware,,75,1234.50,EUR,2026-12-02T10:00:00.000Z\r\n")
	w := routetest.New(t, routetest.Options{API: api})
	admin := w.As("admin")
	for _, c := range []struct {
		accept string
		want   []string
		box    string
	}{
		{"de-DE,de;q=0.9", []string{"commercialization.pdf.title", "1.234,50\u00a0€", "02.12.2026, 10:00", "1 Std. 15 Min."}, "/MediaBox [0 0 595.28 841.89]"},
		{"en-US,en;q=0.9", []string{"commercialization.pdf.title", "€1,234.50", "Dec 2, 2026, 10:00\u202fAM", "1 hr 15 min"}, "/MediaBox [0 0 612.00 792.00]"},
		{"en-GB", []string{"€1,234.50", "2 Dec 2026, 10:00"}, "/MediaBox [0 0 595.28 841.89]"},
	} {
		got := admin.Do("GET", "/api/panel/billing/reports/export?format=pdf", "", "Accept-Language", c.accept)
		if got.Status != 200 || got.Header.Get("Content-Type") != "application/pdf" {
			t.Fatalf("%s: %d %s %.200s", c.accept, got.Status, got.Header.Get("Content-Type"), got.Body)
		}
		if name := got.Header.Get("Content-Disposition"); !regexp.MustCompile(`^attachment; filename="billing-reports-\d{4}-\d{2}-\d{2}\.pdf"$`).MatchString(name) {
			t.Errorf("%s: Content-Disposition %q", c.accept, name)
		}
		texts, err := pdftest.Texts([]byte(got.Body))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(texts, "\n")
		for _, want := range c.want {
			if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, want) }) {
				t.Errorf("%s: the PDF lacks %q:\n%s", c.accept, want, all)
			}
		}
		if !strings.Contains(got.Body, c.box) {
			t.Errorf("%s: not on %s", c.accept, c.box)
		}
	}
}

// TestReportsPDFFollowsTheAccountsFormats: Formats and Clock set on the
// account win over the browser's region: en-US on a 24-hour clock reads
// "Dec 2, 2026, 10:00" on US Letter, whatever the browser asks for.
func TestReportsPDFFollowsTheAccountsFormats(t *testing.T) {
	api := routetest.NewAPI()
	api.On("GET /api/billing/reports/export?format=csv", 200, "\xef\xbb\xbfsession_id,device_id,org_id,operator_id,summary,category,ticket_ref,billed_minutes,amount,currency,created_at\r\n"+
		"s2,123456789,,e2e_operator,Drucker eingerichtet,hardware,,75,1234.50,EUR,2026-12-02T10:00:00.000Z\r\n")
	w := routetest.New(t, routetest.Options{API: api})
	admin := w.As("admin")
	if res := admin.Do("PUT", "/api/users/me/profile", `{"formats":"en-US","clock":"24h"}`); res.Status != 200 {
		t.Fatalf("save: %d %s", res.Status, res.Body)
	}
	got := admin.Do("GET", "/api/panel/billing/reports/export?format=pdf", "", "Accept-Language", "de-DE,de;q=0.9")
	if got.Status != 200 {
		t.Fatalf("%d %.200s", got.Status, got.Body)
	}
	texts, err := pdftest.Texts([]byte(got.Body))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"€1,234.50", "Dec 2, 2026, 10:00"} {
		if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, want) }) {
			t.Errorf("the PDF lacks %q:\n%s", want, strings.Join(texts, "\n"))
		}
	}
	if strings.Contains(strings.Join(texts, "\n"), "AM") || !strings.Contains(got.Body, "/MediaBox [0 0 612.00 792.00]") {
		t.Errorf("not 24-hour en-US on Letter:\n%s", strings.Join(texts, "\n"))
	}
}

// The PDF names the device and the organization of each report as its
// reader knows them: the device's name with its ID, the organization's
// name instead of its ID. An ID the console doesn't know stays as it is.
func TestReportsPDFNamesDevicesAndOrganizations(t *testing.T) {
	api := routetest.NewAPI()
	api.On("GET /api/billing/reports/export?format=csv", 200, "\xef\xbb\xbfsession_id,device_id,org_id,operator_id,summary,category,ticket_ref,billed_minutes,amount,currency,created_at\r\n"+
		"s1,123456789,6d2828a2-3e3a-4ff2-9fcd-70ed7d29f63b,e2e_operator,Printer set up,hardware,,30,0.00,EUR,2026-12-02T10:00:00.000Z\r\n"+
		"s2,987654321,0b0b0b0b-0000-4000-8000-000000000000,e2e_operator,VPN fixed,network,,15,0.00,EUR,2026-12-02T11:00:00.000Z\r\n")
	w := routetest.New(t, routetest.Options{API: api})
	ctx := context.Background()
	// The server API's tables, which the console reads in one database
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS peers (id TEXT PRIMARY KEY, hostname TEXT)`,
		`CREATE TABLE IF NOT EXISTS organizations (id TEXT PRIMARY KEY, name TEXT NOT NULL, slug TEXT NOT NULL)`,
		`INSERT INTO peers (id, hostname) VALUES ('123456789', 'front-desk-pc')`,
		`INSERT INTO organizations (id, name, slug) VALUES ('6d2828a2-3e3a-4ff2-9fcd-70ed7d29f63b', 'Northwind Clinic', 'northwind')`,
	} {
		if _, err := w.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got := w.As("admin").Do("GET", "/api/panel/billing/reports/export?format=pdf", "", "Accept-Language", "en-US")
	if got.Status != 200 {
		t.Fatalf("%d %.200s", got.Status, got.Body)
	}
	texts, err := pdftest.Texts([]byte(got.Body))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(texts, "\n")
	for _, want := range []string{"front-desk-pc (123456789)", "Northwind Clinic", "987654321", "0b0b0b0b-0000-4000-8000-000000000000"} {
		if !strings.Contains(all, want) {
			t.Errorf("the PDF lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "6d2828a2") {
		t.Errorf("the PDF shows the ID of an organization it knows by name:\n%s", all)
	}
}
