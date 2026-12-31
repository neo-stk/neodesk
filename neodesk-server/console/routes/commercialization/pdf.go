package commercialization

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/billing"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// reportsExport answers GET /api/panel/billing/reports/export. The CSV
// is the API server's (csv). The PDF (format=pdf) is the console's: it
// asks the API server for the same reports as CSV, cut to the account's
// devices as the CSV is, and writes them for the reader: labels in the
// request's language, dates, durations and amounts in the account's
// formats and time zone, on the paper of its region.
func (h *handlers) reportsExport(csv http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if formats := query["format"]; len(formats) != 1 || !strings.EqualFold(formats[0], "pdf") {
			csv(w, r)
			return
		}
		query.Set("format", "csv")
		inner := r.Clone(r.Context())
		inner.URL.RawQuery = query.Encode()
		got := &captured{header: http.Header{}}
		csv(got, inner)
		if got.status != http.StatusOK {
			got.send(w)
			return
		}
		rows, more, err := billing.ReadReportsCSV(got.body.Bytes())
		if err == nil {
			h.nameRows(r.Context(), rows)
			var pdf []byte
			now := time.Now()
			lang := kit.Lang(r)
			labels := pdfLabels(lang, func(key string) string { return kit.T(r, key, nil) })
			labels.Cut = kit.T(r, "commercialization.pdf.newest_only", kit.Vars("count", len(rows)))
			if pdf, err = billing.WriteReportsPDF(rows, more, labels, h.reader(r), now); err == nil {
				w.Header().Set("Content-Disposition", `attachment; filename="`+exportfile.Name("billing-reports", "pdf", now)+`"`)
				httpx.WriteBody(w, r, http.StatusOK, "application/pdf", pdf)
				return
			}
		}
		h.log.Error("Billing reports PDF error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
	}
}

// nameRows gives the PDF's rows the names of their devices and
// organizations, which its reader knows them by. A name it can't read
// leaves the ID.
func (h *handlers) nameRows(ctx context.Context, rows []billing.ReportExportRow) {
	devices, orgs := map[string]string{}, map[string]string{}
	lookup := func(cache map[string]string, query, id string) string {
		if id == "" {
			return ""
		}
		if name, ok := cache[id]; ok {
			return name
		}
		var name sql.NullString
		if err := h.d.Store.QueryRow(ctx, query, id).Scan(&name); err != nil {
			name.String = ""
		}
		cache[id] = name.String
		return name.String
	}
	for i := range rows {
		rows[i].DeviceName = lookup(devices, `SELECT hostname FROM peers WHERE id = ?`, rows[i].DeviceID)
		rows[i].OrgName = lookup(orgs, `SELECT name FROM organizations WHERE id = ?`, rows[i].OrgID)
	}
}

// reader is how the PDF writes values for the account that asked for
// it: its time zone, Formats and Clock, Automatic resolved from the
// request's browser and language.
func (h *handlers) reader(r *http.Request) humanize.Reader {
	return people.PrefsOf(r.Context(), h.d.Store, kit.UserID(r)).Reader(kit.Lang(r), r.Header.Get("Accept-Language"))
}

// pdfLabels are the PDF's texts in lang, t the language's text of a key.
func pdfLabels(lang string, t func(key string) string) billing.PDFLabels {
	return billing.PDFLabels{
		Language: lang, RTL: i18n.RTL(lang),
		Title: t("commercialization.pdf.title"), Created: t("commercialization.pdf.created"), TimeZone: t("commercialization.pdf.time_zone"),
		Session: t("commercialization.ui.session_id"), Device: t("commercialization.sessions.device"),
		Organization: t("commercialization.sessions.org"), Operator: t("commercialization.sessions.operator"),
		Time: t("commercialization.ui.report_date"), Billed: t("commercialization.ui.billed_time"),
		Amount: t("commercialization.pdf.amount"), Category: t("commercialization.report.category"),
		Ticket: t("commercialization.report.ticket_ref"), Summary: t("commercialization.report.summary"),
		None: t("commercialization.pdf.empty"), Cut: t("commercialization.pdf.newest_only"),
		CategoryName: func(category string) string {
			for _, known := range []string{"software", "hardware", "network", "account", "other"} {
				if category == known {
					return t("commercialization.ui.category_" + known)
				}
			}
			return ""
		},
	}
}

// captured is an answer kept to look at before it goes out.
type captured struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captured) Header() http.Header { return c.header }

func (c *captured) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *captured) Write(p []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	return c.body.Write(p)
}

// send writes the answer as it was.
func (c *captured) send(w http.ResponseWriter) {
	for name, values := range c.header {
		w.Header()[name] = values
	}
	if c.status == 0 {
		c.status = http.StatusOK
	}
	w.WriteHeader(c.status)
	_, _ = w.Write(c.body.Bytes())
}
