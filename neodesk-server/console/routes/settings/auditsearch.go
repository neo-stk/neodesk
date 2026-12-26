package settings

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/reports"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
)

// The audit log page searches and exports the whole log on the server:
//
//	GET /api/settings/audit/search   a page of the entries that match, with how many match
//	GET /api/settings/audit/export   every entry that matches, as a CSV file
//
// Both take the same filters, all optional:
//
//   - q: text in the account's username or name, the action code (also
//     with spaces for underscores), the details or the address, any case
//   - actions: action codes, separated by commas, that also match q; the
//     console sends the codes whose label in its language contains q
//   - type: one of the kinds in auditKinds; any other value keeps all
//   - from, to: RFC 3339 times, or dates (2026-11-29) of whole UTC days;
//     both ends are included
//
// /api/settings/audit stays as the Node console answered it: the newest
// entries without filters.
//
// An account limited to some devices gets only the entries it may read
// (kit.Deps.AuditView), here as everywhere. For it the counts are of those,
// and an entry's id is its number among those that match, counted from the
// oldest, so neither tells how many others there are.

// auditKinds are the kinds the audit log page filters by, each a list of
// LIKE patterns on the action code in lower case (with ESCAPE '\'). An
// entry is of a kind when its action matches one of them.
var auditKinds = map[string][]string{
	// "ban" or "unban" at the start or after an underscore, and every
	// action about banned peers, the blocklist and blocked addresses
	"bans":    {`ban%`, `unban%`, `%\_ban%`, `%\_unban%`, `%banned%`, `%blocklist%`, `%ip\_block%`, `device\_revoked`},
	"signins": prefixes("login", "logout", "auth_", "session_", "2fa_", "password_", "api_login_", "console_device_login_"),
	"failed":  {`%login\_failed%`, `%auth\_failed%`, `%token\_refused%`, `console\_device\_login\_denied`},
	"devices": prefixes("device_", "devices_", "enrollment_", "folder_", "peer_", "remote_",
		"registration", "unattended_", "recording_", "help_request", "quick_support_"),
	"people": prefixes("user_", "role_", "permission", "group_", "org_", "organization_", "tenant_",
		"invite", "impersonation_", "email_", "password_", "temporary_password", "two_factor_",
		"recovery_codes_"),
	"settings": prefixes("settings", "setting_", "config", "theme_", "branding_", "backup_", "restore",
		"server_", "update", "smtp", "commercialization_", "billing_", "key_", "token_", "policy",
		"audit_retention", "security_detections", "integration_", "wazuh_", "oidc_", "audit_verified", "audit_chain_broken", "response_fence_"),
}

func prefixes(starts ...string) []string {
	out := make([]string, len(starts))
	for i, s := range starts {
		out[i] = store.EscapeLike(s) + "%"
	}
	return out
}

// actionCode is the form of an action code the actions filter takes.
var actionCode = regexp.MustCompile(`^[a-z0-9_.-]{1,100}$`)

// maxActions is how many codes the actions filter takes; more are left out.
const maxActions = 500

// auditFilter is the filters of a search or an export.
type auditFilter struct {
	q       string
	actions []string
	kind    string
	from    time.Time
	to      time.Time
}

// filtered reports whether the filter leaves out any entry.
func (f auditFilter) filtered() bool {
	return f.q != "" || f.kind != "" || !f.from.IsZero() || !f.to.IsZero()
}

// readAuditFilter reads the filters of the request; ok is false for a
// from or to that is no time.
func readAuditFilter(r *http.Request) (f auditFilter, ok bool) {
	q := r.URL.Query()
	f.q = strings.TrimSpace(q.Get("q"))
	if f.q != "" {
		for _, list := range q["actions"] {
			for _, a := range strings.Split(list, ",") {
				if a = strings.TrimSpace(a); actionCode.MatchString(a) && len(f.actions) < maxActions {
					f.actions = append(f.actions, a)
				}
			}
		}
	}
	if _, known := auditKinds[q.Get("type")]; known {
		f.kind = q.Get("type")
	}
	if v := strings.TrimSpace(q.Get("from")); v != "" {
		if f.from, ok = parseAuditTime(v, false); !ok {
			return f, false
		}
	}
	if v := strings.TrimSpace(q.Get("to")); v != "" {
		if f.to, ok = parseAuditTime(v, true); !ok {
			return f, false
		}
	}
	return f, true
}

// parseAuditTime reads an RFC 3339 time or a date; a date is the start of
// that UTC day, or with end its last millisecond.
func parseAuditTime(v string, end bool) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if end {
			t = t.Add(24*time.Hour - time.Millisecond)
		}
		return t, true
	}
	return time.Time{}, false
}

// where is the WHERE clause of the filter on audit_log a joined with
// users u, for what the view reads, with its arguments; "" without any.
func (f auditFilter) where(ctx context.Context, db *store.DB, view auditlog.View) (string, []any) {
	var conds []string
	seen, args := view.Where(ctx, db, "a")
	if seen != "" {
		conds = append(conds, seen)
	}
	like := func(expr, pattern string) string {
		args = append(args, pattern)
		return store.FoldCaseSQL(db.Dialect(), expr) + ` LIKE ? ESCAPE '\'`
	}
	if f.q != "" {
		pattern := "%" + store.EscapeLike(strings.ToLower(f.q)) + "%"
		ors := []string{
			like("u.username", pattern),
			like(people.FullNameSQL("u"), pattern),
			like("a.action", pattern),
			like("REPLACE(a.action, '_', ' ')", pattern),
			like("a.details", pattern),
			like("a.ip_address", pattern),
		}
		if len(f.actions) > 0 {
			ors = append(ors, "a.action IN ("+strings.TrimSuffix(strings.Repeat("?, ", len(f.actions)), ", ")+")")
			for _, a := range f.actions {
				args = append(args, a)
			}
		}
		conds = append(conds, "("+strings.Join(ors, " OR ")+")")
	}
	if patterns := auditKinds[f.kind]; len(patterns) > 0 {
		kind := make([]string, len(patterns))
		for i, p := range patterns {
			// The codes are A to Z, so the database's own LOWER does
			kind[i] = `LOWER(a.action) LIKE ? ESCAPE '\'`
			args = append(args, p)
		}
		conds = append(conds, "("+strings.Join(kind, " OR ")+")")
	}
	at := func(op string, t time.Time) string {
		if db.IsPostgres() {
			args = append(args, t.UTC().Format(time.RFC3339Nano))
			return "a.created_at " + op + " CAST(? AS TIMESTAMPTZ)"
		}
		args = append(args, store.SQLiteTime(t))
		return "datetime(a.created_at) " + op + " datetime(?)"
	}
	if !f.from.IsZero() {
		conds = append(conds, at(">=", f.from))
	}
	if !f.to.IsZero() {
		conds = append(conds, at("<=", f.to))
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

const auditFrom = ` FROM audit_log a LEFT JOIN users u ON a.user_id = u.id`

// auditPage is the answer of a search.
type auditPage struct {
	// Entries are the matching entries of the page, newest first, in the
	// form /api/settings/audit answers them.
	Entries json.RawMessage `json:"entries"`
	// Total is how many entries match, All how many the log holds, of
	// those the account may read.
	Total int64 `json:"total"`
	All   int64 `json:"all"`
	// Limited says that the account is limited to some devices; left out
	// for one that isn't.
	Limited bool `json:"limited,omitempty"`
}

// numbered gives the entries of a limited view numbers of their own for
// their ids: first for the newest, down to the oldest.
func numbered(rows []*goapi.Object, view auditlog.View, first int64) {
	if !view.Limited() {
		return
	}
	for i, row := range rows {
		row.Set("id", float64(first-int64(i)))
	}
}

// searchAudit is a page of the entries that match f, newest first.
func searchAudit(ctx context.Context, db *store.DB, view auditlog.View, f auditFilter, limit, offset int) (*auditPage, error) {
	where, args := f.where(ctx, db, view)
	page := &auditPage{Limited: view.Limited()}
	if err := db.QueryRow(ctx, `SELECT COUNT(*)`+auditFrom+where, args...).Scan(&page.Total); err != nil {
		return nil, fmt.Errorf("count the audit log: %w", err)
	}
	page.All = page.Total
	if f.filtered() {
		all, allArgs := auditFilter{}.where(ctx, db, view)
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM audit_log a`+all, allArgs...).Scan(&page.All); err != nil {
			return nil, fmt.Errorf("count the audit log: %w", err)
		}
	}
	rows, err := reports.SelectRows(ctx, db, nil, `SELECT a.id, a.user_id, a.action, a.details, a.ip_address, a.created_at, u.username, `+
		people.FullNameSQL("u")+` AS display_name`+auditFrom+where+` ORDER BY a.created_at DESC, a.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
	numbered(rows, view, page.Total-int64(offset))
	list := make([]any, len(rows))
	for i, row := range rows {
		list[i] = row
	}
	page.Entries = reports.Stringify(list)
	return page, nil
}

// readAuditFilterOr400 reads the filters, or answers 400 and returns false:
// for a from or to that is no time, and for a from after the to.
func readAuditFilterOr400(w http.ResponseWriter, r *http.Request) (auditFilter, bool) {
	f, ok := readAuditFilter(r)
	if !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_date", nil), "audit_bad_date")
		return f, false
	}
	// A range that ends before it starts finds nothing; say so instead of
	// answering an empty list (#635)
	if !f.from.IsZero() && !f.to.IsZero() && f.from.After(f.to) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "commercialization.ui.dates_order", nil), "audit_range_reversed")
		return f, false
	}
	return f, true
}

// auditSearch answers GET /api/settings/audit/search: {entries, total,
// all} for the filters, limit held between 1 and 500 (50 when it is no
// number), offset at least 0.
func (g *general) auditSearch(w http.ResponseWriter, r *http.Request) {
	f, ok := readAuditFilterOr400(w, r)
	if !ok {
		return
	}
	limit := queryInt(r, "limit", 50, 1, 500)
	offset := queryInt(r, "offset", 0, 0, 1<<31-1)
	view, ok := g.auditView(w, r)
	if !ok {
		return
	}
	page, err := searchAudit(r.Context(), g.d.Store, view, f, limit, offset)
	if err != nil {
		g.serverError(w, r, "Search audit logs error", err)
		return
	}
	kit.OK(w, r, page)
}

// auditView is what the account may read of the log. When its devices can't
// be read it answers 500 with a text that says so, and returns false.
func (g *general) auditView(w http.ResponseWriter, r *http.Request) (auditlog.View, bool) {
	view, err := g.d.AuditView(r)
	if err != nil {
		g.log.Error("Audit log: which entries the account may read:", err)
		kit.FailCode(w, r, http.StatusInternalServerError, kit.T(r, "errors.audit_devices_unknown", nil), "audit_devices_unknown")
		return view, false
	}
	return view, true
}

// queryInt is the whole number of ?name=, def when it is none, held
// between low and high.
func queryInt(r *http.Request, name string, def, low, high int) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get(name)))
	if err != nil {
		return def
	}
	return min(max(n, low), high)
}

// auditCSVHeader is the first line of the export.
var auditCSVHeader = []string{"id", "time", "username", "name", "action", "details", "ip_address"}

// auditExport answers GET /api/settings/audit/export: every entry that
// matches the filters, newest first, as a CSV file with a byte order mark
// so that spreadsheets read it as UTF-8. Times are in UTC (RFC 3339), and
// a text a spreadsheet would read as a formula starts with a single quote.
// The export itself is an entry of the log (audit_log_exported), written
// after the file, with how many entries went out and the filters. When
// reading fails on the way the connection is dropped, so the download fails
// too, and the entry says that the export broke off.
func (g *general) auditExport(w http.ResponseWriter, r *http.Request) {
	f, ok := readAuditFilterOr400(w, r)
	if !ok {
		return
	}
	view, ok := g.auditView(w, r)
	if !ok {
		return
	}
	db := g.d.Store
	where, args := f.where(r.Context(), db, view)
	var left int64
	if view.Limited() {
		if err := db.QueryRow(r.Context(), `SELECT COUNT(*)`+auditFrom+where, args...).Scan(&left); err != nil {
			g.serverError(w, r, "Export audit logs error", err)
			return
		}
	}
	rows, err := store.Select(r.Context(), db, `SELECT a.id, a.created_at, COALESCE(u.username, ''), `+
		people.FullNameSQL("u")+`, a.action, COALESCE(a.details, ''), COALESCE(a.ip_address, '')`+auditFrom+where+
		` ORDER BY a.created_at DESC, a.id DESC`, args...)
	if err != nil {
		g.serverError(w, r, "Export audit logs error", err)
		return
	}
	defer rows.Close()
	name := exportfile.Name("audit-log", "csv", time.Now())
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	out := bufio.NewWriter(w)
	c := exportfile.NewWriter(out)
	_ = c.Write(auditCSVHeader)
	exported := 0
	var broke error
	for rows.Next() {
		var id int64
		var at store.Time
		var username, fullName, action, details, ip string
		if err := rows.Scan(&id, &at, &username, &fullName, &action, &details, &ip); err != nil {
			broke = err
			break
		}
		if view.Limited() {
			id, left = left, left-1
		}
		when := at.Text()
		if t, ok := at.Instant(); ok {
			when = exportfile.Time(t)
		}
		_ = c.Write([]string{exportfile.Int(id), when, exportfile.Text(username), exportfile.Text(fullName),
			exportfile.Text(action), exportfile.Text(details), exportfile.Text(ip)})
		exported++
	}
	if broke == nil {
		broke = rows.Err()
	}
	if broke != nil {
		g.log.Error("Export audit logs error:", broke)
		_ = rows.Close()
		// Also for a client that is gone: it has the entries sent so far
		r = r.WithContext(context.WithoutCancel(r.Context()))
		if err := g.d.LogAction(r, "audit_log_exported", f.exportDetails(exported)+", then the export broke off"); err != nil {
			g.log.Error("Export audit logs error:", err)
		}
		// Status 200 is out: only a dropped connection makes the download fail
		panic(http.ErrAbortHandler)
	}
	_ = c.Flush()
	_ = out.Flush()
	_ = rows.Close()
	if err := g.d.LogAction(r, "audit_log_exported", f.exportDetails(exported)); err != nil {
		g.log.Error("Export audit logs error:", err)
	}
}

// exportDetails are the details of an export's own entry: how many
// entries went out and with which filters.
func (f auditFilter) exportDetails(n int) string {
	details := "Exported " + strconv.Itoa(n) + " audit log entries"
	var filters []string
	if f.q != "" {
		filters = append(filters, "search "+strconv.Quote(f.q))
	}
	if f.kind != "" {
		filters = append(filters, "kind "+f.kind)
	}
	if !f.from.IsZero() {
		filters = append(filters, "from "+httpx.ISOTime(f.from))
	}
	if !f.to.IsZero() {
		filters = append(filters, "to "+httpx.ISOTime(f.to))
	}
	if len(filters) > 0 {
		details += " (" + strings.Join(filters, ", ") + ")"
	}
	return details
}
