package phase45

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// Agent templates are enrollment presets with a one-use token
// (agent_templates, which store.Migrate creates). Deleting one revokes
// its token: enrollment and registration no longer find it (#621; the old
// console answered 501 here, BUGS C2).

type templateList struct {
	Success   bool          `json:"success"`
	Templates []templateRow `json:"templates"`
}

type templateListFailure struct {
	Success   bool   `json:"success"`
	Error     string `json:"error"`
	Templates []any  `json:"templates"`
}

// templates answers GET /api/companion-templates: every template, the newest
// first. A failed read answers 500 with the database's message. A
// read-only API token gets each enrollment token as its first eight
// characters and "…": the token admits a device, which a token that may
// only read must not be able to do.
func (h *handlers) templates(w http.ResponseWriter, r *http.Request) {
	rows, err := listTemplates(r.Context(), h.d.Store)
	if err != nil {
		kit.JSON(w, r, http.StatusInternalServerError, templateListFailure{Error: jsbind.Message(err), Templates: []any{}})
		return
	}
	if use := admintoken.FromRequest(r); use != nil && use.Token.ReadOnly {
		for i := range rows {
			if v := rows[i].EnrollmentToken.Value(); v.IsString() {
				rows[i].EnrollmentToken = jsbind.CellOf(hint(v.Str()))
			}
		}
	}
	kit.JSON(w, r, http.StatusOK, templateList{Success: true, Templates: rows})
}

// hint is the first eight characters of a token and "…".
func hint(token string) string {
	if len(token) <= 8 {
		return "…"
	}
	return token[:8] + "…"
}

// templateDeleted is {success: true}.
type templateDeleted struct {
	Success bool `json:"success"`
}

type templateCreated struct {
	Success         bool   `json:"success"`
	EnrollmentToken string `json:"enrollment_token"`
}

// createTemplate answers POST /api/companion-templates {name, description,
// config}: a name is needed (trimmed, at most 100 UTF-16 units), the
// description is cut to 500, config is kept when it is an object or a
// list. The answer 201 carries the new token, 48 hex digits. A name that is
// taken answers 409 name_exists where the database's message says
// "UNIQUE", which only SQLite's does; PostgreSQL's answers 500 with its
// message (BUGS UM3).
func (h *handlers) createTemplate(w http.ResponseWriter, r *http.Request) {
	name, err := textOr(field(r, "name"), "")
	if err != nil {
		fail(w, r, http.StatusInternalServerError, branding.Message(err))
		return
	}
	name = goapipath.Slice(branding.Trim(name), 100)
	if name == "" {
		fail(w, r, http.StatusBadRequest, "name_required")
		return
	}
	description, err := textOr(field(r, "description"), "")
	if err != nil {
		fail(w, r, http.StatusInternalServerError, branding.Message(err))
		return
	}
	description = goapipath.Slice(description, 500)
	config := field(r, "config")
	switch config.(type) {
	case *branding.Object, []any:
	default:
		config = branding.NewObject()
	}
	token, err := newEnrollmentToken()
	if err != nil {
		fail(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	var createdBy *int64
	if id := kit.UserID(r); id != 0 {
		createdBy = &id
	}
	if err := insertTemplate(r.Context(), h.d.Store, name, description, branding.Stringify(config), token, createdBy); err != nil {
		// A name (or, by chance, a token) another template has
		if isUniqueViolation(err) {
			fail(w, r, http.StatusConflict, "name_exists")
			return
		}
		h.log.Error("Create agent template error:", err)
		fail(w, r, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	_ = h.d.LogAction(r, "template_created", "Created agent template: "+name)
	kit.JSON(w, r, http.StatusCreated, templateCreated{Success: true, EnrollmentToken: token})
}

// isUniqueViolation reports whether err is a unique constraint the write
// broke: SQLite's codes for a unique or primary key constraint, or
// PostgreSQL's 23505.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		code := sqliteErr.Code()
		return code == sqlite3.SQLITE_CONSTRAINT_UNIQUE || code == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
	}
	return false
}

// newEnrollmentToken is crypto.randomBytes(24).toString('hex').
func newEnrollmentToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("could not make an enrollment token")
	}
	return hex.EncodeToString(b), nil
}

// deleteTemplate answers DELETE /api/companion-templates/{id}: the id must be
// a positive number (400 invalid_id). The template goes, and with it its
// enrollment token, which then admits no device; one already enrolled
// keeps its own token. A template that is not there answers 404
// template_not_found.
func (h *handlers) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := jsreq.ParseInt(r.PathValue("id"), 10)
	if !ok || math.IsInf(id, 0) || id <= 0 {
		fail(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	name, found := "", false
	if id < math.MaxInt64 {
		var err error
		if name, found, err = removeTemplate(r.Context(), h.d.Store, int64(id)); err != nil {
			h.log.Error("Delete agent template error:", err)
			fail(w, r, http.StatusInternalServerError, "Internal Server Error")
			return
		}
	}
	if !found {
		fail(w, r, http.StatusNotFound, "template_not_found")
		return
	}
	_ = h.d.LogAction(r, "template_deleted", "Deleted agent template: "+name)
	kit.JSON(w, r, http.StatusOK, templateDeleted{Success: true})
}

// enroll answers POST /api/nd/enroll {enrollment_token, device_id}, which
// an agent calls without a session: both are needed, the token must be a
// template's, and the answer is the template's name and its configuration
// as JSON.parse reads it ({} when it cannot). The token is not bound to
// the device here; /api/nd/register does that.
func (h *handlers) enroll(w http.ResponseWriter, r *http.Request) {
	token, err := textOr(field(r, "enrollment_token"), "")
	if err != nil {
		fail(w, r, http.StatusInternalServerError, branding.Message(err))
		return
	}
	device, err := textOr(field(r, "device_id"), "")
	if err != nil {
		fail(w, r, http.StatusInternalServerError, branding.Message(err))
		return
	}
	token, device = goapipath.Slice(token, 64), goapipath.Slice(device, 64)
	if token == "" || device == "" {
		fail(w, r, http.StatusBadRequest, "missing_fields")
		return
	}
	row, err := templateByToken(r.Context(), h.d.Store, branding.Trim(token))
	if err != nil {
		fail(w, r, http.StatusInternalServerError, jsbind.Message(err))
		return
	}
	if row == nil {
		fail(w, r, http.StatusUnauthorized, "invalid_token")
		return
	}
	config := any(branding.NewObject())
	if text := row.ConfigJSON.Value(); text.Truthy() {
		if parsed, err := branding.ParseJSON([]byte(text.ToString())); err == nil {
			config = parsed
		}
	}
	_ = h.d.Audit.Write(auditlog.ForDevice(r.Context(), device), 0, "device_enrolled", "Device "+device+" enrolled via template \""+row.Name.Value().ToString()+"\"", kit.ClientIP(r))
	nameJSON, _ := row.Name.MarshalJSON()
	body := `{"success":true,"template_name":` + string(nameJSON) + `,"preset_config":` + branding.Stringify(config) + `}`
	httpx.WriteJSONBytes(w, r, http.StatusOK, []byte(body))
}
