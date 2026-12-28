package billing

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/money"
	"github.com/neodeskapp/neodesk/neodesk-server/pdfdoc"
)

// ReportExportRow is a flattened work report for export.
type ReportExportRow struct {
	SessionID  string
	DeviceID   string
	OrgID      string
	OperatorID string
	// DeviceName and OrgName are the names the PDF shows for its reader;
	// the CSV holds the IDs only. Empty: the PDF shows the ID.
	DeviceName string
	OrgName    string
	Summary    string
	Category   string
	TicketRef  string
	BilledMin  int
	// AmountMinor is the session's amount in minor units of Currency
	AmountMinor int64
	Currency    string
	CreatedAt   time.Time
}

// SessionExportRow is a flattened billing session for export.
type SessionExportRow struct {
	ID            string
	OrgID         string
	DeviceID      string
	OperatorID    string
	Status        string
	BillingPhase  string
	BilledMinutes int
	// AmountOverageMinor is in minor units of Currency
	AmountOverageMinor int64
	Currency           string
	StartedAt          time.Time
	EndedAt            *time.Time
}

// ReportsCSVHeader are the columns of the work reports CSV.
var ReportsCSVHeader = []string{"session_id", "device_id", "org_id", "operator_id", "summary", "category", "ticket_ref", "billed_minutes", "amount", "currency", "created_at"}

// cutLine starts the last line of an export that leaves out older rows.
const cutLine = "Only the newest rows are in this file: "

// cut adds the last line of an export that leaves out older rows.
func cut(lines [][]string, columns int, more bool) [][]string {
	if !more {
		return lines
	}
	last := make([]string, columns)
	last[0] = exportfile.Text(cutLine + exportfile.Int(int64(len(lines))))
	return append(lines, last)
}

// WriteReportsCSV writes work reports as a CSV file (package exportfile).
// more says that there are older ones, which the last line says then.
func WriteReportsCSV(rows []ReportExportRow, more bool) ([]byte, error) {
	lines := make([][]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, []string{
			exportfile.Text(r.SessionID), exportfile.Text(r.DeviceID), exportfile.Text(r.OrgID), exportfile.Text(r.OperatorID),
			exportfile.Text(r.Summary), exportfile.Text(r.Category), exportfile.Text(r.TicketRef),
			exportfile.Int(int64(r.BilledMin)), exportfile.Amount(r.AmountMinor, r.Currency), exportfile.Text(r.Currency), exportfile.Time(r.CreatedAt),
		})
	}
	return exportfile.CSV(ReportsCSVHeader, cut(lines, len(ReportsCSVHeader), more))
}

// WriteSessionsCSV writes billing sessions as a CSV file (package
// exportfile). more says that there are older ones, which the last line
// says then.
func WriteSessionsCSV(rows []SessionExportRow, more bool) ([]byte, error) {
	lines := make([][]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, []string{
			exportfile.Text(r.ID), exportfile.Text(r.OrgID), exportfile.Text(r.DeviceID), exportfile.Text(r.OperatorID), exportfile.Text(r.Status), exportfile.Text(r.BillingPhase),
			exportfile.Int(int64(r.BilledMinutes)), exportfile.Amount(r.AmountOverageMinor, r.Currency), exportfile.Text(r.Currency),
			exportfile.Time(r.StartedAt), exportfile.TimeOf(r.EndedAt),
		})
	}
	header := []string{"id", "org_id", "device_id", "operator_id", "status", "billing_phase", "billed_minutes", "amount_overage", "currency", "started_at", "ended_at"}
	return exportfile.CSV(header, cut(lines, len(header), more))
}

// ReadReportsCSV reads a work reports CSV as WriteReportsCSV writes it.
// more says that the file leaves out older ones.
func ReadReportsCSV(data []byte) (rows []ReportExportRow, more bool, err error) {
	records, err := exportfile.Read(data, ',')
	if err != nil {
		return nil, false, err
	}
	if len(records) == 0 {
		return nil, false, errors.New("work reports CSV without a header")
	}
	if last := len(records) - 1; last > 0 && strings.HasPrefix(exportfile.UnText(records[last][0]), cutLine) {
		records, more = records[:last], true
	}
	col := map[string]int{}
	for i, name := range records[0] {
		col[name] = i
	}
	for _, name := range ReportsCSVHeader {
		if _, ok := col[name]; !ok {
			return nil, false, fmt.Errorf("work reports CSV without the column %s", name)
		}
	}
	rows = make([]ReportExportRow, 0, len(records)-1)
	for n, rec := range records[1:] {
		cell := func(name string) string {
			if i := col[name]; i < len(rec) {
				return rec[i]
			}
			return ""
		}
		row := ReportExportRow{
			SessionID: exportfile.UnText(cell("session_id")), DeviceID: exportfile.UnText(cell("device_id")),
			OrgID: exportfile.UnText(cell("org_id")), OperatorID: exportfile.UnText(cell("operator_id")),
			Summary: exportfile.UnText(cell("summary")), Category: exportfile.UnText(cell("category")),
			TicketRef: exportfile.UnText(cell("ticket_ref")), Currency: exportfile.UnText(cell("currency")),
		}
		if row.BilledMin, err = strconv.Atoi(cell("billed_minutes")); err != nil {
			return nil, false, fmt.Errorf("line %d: billed_minutes: %w", n+2, err)
		}
		if row.Currency != "" {
			if row.AmountMinor, err = money.Parse(cell("amount"), row.Currency); err != nil {
				return nil, false, fmt.Errorf("line %d: amount: %w", n+2, err)
			}
		}
		if row.CreatedAt, err = exportfile.ParseTime(cell("created_at")); err != nil {
			return nil, false, fmt.Errorf("line %d: created_at: %w", n+2, err)
		}
		rows = append(rows, row)
	}
	return rows, more, nil
}

// PDFLabels are the texts of the work reports PDF in the reader's
// language.
type PDFLabels struct {
	// Language is the text's language ("de", "ar").
	Language string
	// RTL lays the document out right to left.
	RTL bool
	Title, Created, TimeZone, Session, Device, Organization, Operator, Time,
	Billed, Amount, Category, Ticket, Summary, None string
	// Cut is the last line of a document that leaves out older reports.
	Cut string
	// CategoryName is the name of a report category ("software"); nil or
	// "" keeps the category as it is.
	CategoryName func(category string) string
}

// pdfLabelWidth is the width of the label column of the PDF, in points.
const pdfLabelWidth = 130

// WriteReportsPDF writes work reports as a PDF for reader: labels from
// labels, dates, durations and amounts in the reader's formats, on the
// reader's paper (A4, or US Letter in the US and Canada). now is when it
// is made; more says that there are older reports than these.
func WriteReportsPDF(rows []ReportExportRow, more bool, labels PDFLabels, reader humanize.Reader, now time.Time) ([]byte, error) {
	doc, err := pdfdoc.New(pdfdoc.Options{Paper: reader.PaperSize(), Language: labels.Language, RTL: labels.RTL, Title: labels.Title})
	if err != nil {
		return nil, err
	}
	doc.Paragraph(labels.Title, 18, pdfdoc.Black, 8)
	doc.Row(labels.Created, reader.DateTime(now), pdfLabelWidth, 10)
	doc.Row(labels.TimeZone, reader.Zone().String(), pdfLabelWidth, 10)
	if len(rows) == 0 {
		doc.Rule(8)
		doc.Paragraph(labels.None, 10, pdfdoc.Black, 0)
	}
	for _, r := range rows {
		doc.Rule(8)
		row := func(label, value string) {
			if value = strings.TrimSpace(value); value != "" {
				doc.Row(label, value, pdfLabelWidth, 10)
			}
		}
		row(labels.Session, r.SessionID)
		row(labels.Time, reader.DateTime(r.CreatedAt))
		row(labels.Device, nameAndID(r.DeviceName, r.DeviceID))
		row(labels.Organization, firstNonEmpty(r.OrgName, r.OrgID))
		row(labels.Operator, r.OperatorID)
		if r.Currency != "" {
			row(labels.Billed, reader.Duration(time.Duration(r.BilledMin)*time.Minute))
			digits, ok := money.Digits(r.Currency)
			if !ok {
				digits = 2
			}
			amount := reader.Money(r.AmountMinor, r.Currency, digits)
			if labels.RTL {
				amount = isolateLatin(amount)
			}
			row(labels.Amount, amount)
		}
		category := r.Category
		if labels.CategoryName != nil && category != "" {
			if name := labels.CategoryName(category); name != "" {
				category = name
			}
		}
		row(labels.Category, category)
		row(labels.Ticket, r.TicketRef)
		row(labels.Summary, r.Summary)
	}
	if more {
		doc.Rule(8)
		doc.Paragraph(labels.Cut, 10, pdfdoc.Black, 0)
	}
	return doc.Bytes()
}

// nameAndID is "name (id)", or the one of the two there is.
func nameAndID(name, id string) string {
	name, id = strings.TrimSpace(name), strings.TrimSpace(id)
	switch {
	case name == "" || name == id:
		return id
	case id == "":
		return name
	}
	return name + " (" + id + ")"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// isolateLatin puts every word of s that holds a Latin letter in a
// left-to-right isolate (LRI ... PDI): in a right-to-left line Intl's
// "JP¥" or "US$" would otherwise show as "¥JP" or "$US", the currency
// sign drawn on the far side of its letters. Words are split at spaces,
// no-break spaces included.
func isolateLatin(s string) string {
	var b strings.Builder
	word := func(w string) {
		for _, r := range w {
			if unicode.Is(unicode.Latin, r) {
				b.WriteString("\u2066" + w + "\u2069")
				return
			}
		}
		b.WriteString(w)
	}
	start := 0
	for i, r := range s {
		if unicode.IsSpace(r) {
			word(s[start:i])
			b.WriteRune(r)
			start = i + utf8.RuneLen(r)
		}
	}
	word(s[start:])
	return b.String()
}

// BuildReportExportRows joins reports with session billing data.
func BuildReportExportRows(reports []*db.BillingWorkReport, sessions map[string]*db.BillingSession) []ReportExportRow {
	out := make([]ReportExportRow, 0, len(reports))
	for _, r := range reports {
		row := ReportExportRow{
			SessionID:  r.SessionID,
			OperatorID: r.OperatorID,
			Summary:    r.Summary,
			Category:   r.Category,
			TicketRef:  r.TicketRef,
			CreatedAt:  r.CreatedAt.Time,
		}
		if sess, ok := sessions[r.SessionID]; ok && sess != nil {
			row.DeviceID = sess.DeviceID
			row.OrgID = sess.OrgID
			row.BilledMin = sess.BilledMinutes
			row.AmountMinor = sess.AmountIncludedMinor + sess.AmountOverageMinor
			row.Currency = sess.Currency
		}
		out = append(out, row)
	}
	return out
}
