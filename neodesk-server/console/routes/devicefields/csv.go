package devicefields

import (
	"bytes"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// The CSV export and import of values (devicefields.ReadCSV and
// WriteCSV say what a file looks like).
//
//	GET  /api/device-fields/export   the values of the devices the account sees, as a CSV file
//	POST /api/device-fields/import   a CSV file of values: a dry run, or the import
//
// The export takes f (repeated, key:op:value) to keep the devices a
// filter keeps, keys (repeated or separated by commas) to choose the
// columns, and sep=semicolon for spreadsheets that expect semicolons. It
// has the stored values only: a device that has a field's default and no
// value of its own has an empty cell, and an empty cell leaves a value as
// it is on import, so an export imports back without changes.
//
// The import takes the file as multipart/form-data (field file), as the
// body itself (text/csv or text/plain) or as JSON {"csv": "..."}, and the
// options dry_run, skip_bad_rows and plan_id in the query or beside the
// file. A dry run changes nothing and answers the plan
// (devicefields.Plan): per line what changes, what is wrong, and required
// fields that stay empty. The import works the plan out again and sets
// what it lists; plan_id from the dry run makes it refuse (409
// device_field_import_changed) when the plan came out different, because
// values changed in between. A file with columns that are no key of a
// field the account sees is refused like a filter by such a key; lines
// with problems refuse the import (device_field_import_has_problems)
// unless skip_bad_rows=true leaves them out. One audit entry per changed
// value.

// exportKeys reads the keys of ?keys=, repeated or separated by commas.
func exportKeys(r *http.Request) []string {
	var keys []string
	for _, list := range r.URL.Query()["keys"] {
		for _, k := range strings.Split(list, ",") {
			if k = strings.TrimSpace(k); k != "" {
				keys = append(keys, k)
			}
		}
	}
	return keys
}

// export answers GET /api/device-fields/export with a CSV file.
func (h *handlers) export(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	q := r.URL.Query()
	sep, err := devicefields.Separator(q.Get("sep"))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	conds, err := devicefields.ParseConditions(q["f"])
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	all, err := h.fields.Fields(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	devicefields.SortFields(all)
	fields := devicefields.Visible(all, v)
	if keys := exportKeys(r); len(keys) > 0 {
		chosen := make([]*devicefields.Field, 0, len(keys))
		for _, key := range keys {
			f := devicefields.ByKey(fields, key)
			if f == nil {
				h.refuse(w, r, unknownKey(key))
				return
			}
			chosen = append(chosen, f)
		}
		fields = chosen
	}
	_, ids, err := h.visibleDevices(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	ids, err = h.fields.Match(r.Context(), v, conds, ids)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	sort.Strings(ids)
	stored, err := h.fields.StoredValues(r.Context(), fields, ids)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	var orgs map[string]map[string]bool
	for _, f := range fields {
		if f.OrgID != "" {
			orgs = devicefields.DeviceOrgs(r.Context(), h.d.Store, ids)
			break
		}
	}
	var buf bytes.Buffer
	if err := devicefields.WriteCSV(&buf, sep, fields, ids, stored, orgs); err != nil {
		h.refuse(w, r, err)
		return
	}
	name := "device-fields-" + time.Now().In(serverzone.Location()).Format(time.DateOnly) + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// importInput is the file of an import and its options.
type importInput struct {
	data    []byte
	dryRun  bool
	skipBad bool
	planID  string
}

// readImport reads the file and the options of an import request.
func readImport(r *http.Request) (*importInput, error) {
	in := &importInput{}
	q := r.URL.Query()
	option := func(name string) string { return q.Get(name) }
	media := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	switch {
	case media == "multipart/form-data":
		up, err := middleware.ParseUpload(r, middleware.UploadOptions{Field: "file", MaxFileSize: devicefields.MaxImportBytes})
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "too large") {
				return nil, tooLarge()
			}
			return nil, refusal(http.StatusBadRequest, "import_no_file", "The request must carry the CSV file in the field file")
		}
		if up.File == nil {
			return nil, refusal(http.StatusBadRequest, "import_no_file", "The request must carry the CSV file in the field file")
		}
		in.data = up.File.Buffer
		option = func(name string) string {
			if s, ok := up.Fields.Get(name).Str(); ok {
				return s
			}
			return q.Get(name)
		}
	case media == "application/json":
		body := kit.Body(r)
		text, ok := body.Get("csv").Str()
		if !ok {
			return nil, refusal(http.StatusBadRequest, "import_no_file", "The request must carry the CSV file in the field csv")
		}
		in.data = []byte(text)
		option = func(name string) string {
			if s, ok := body.Get(name).Str(); ok {
				return s
			}
			if b, ok := body.Get(name).Bool(); ok {
				return fmt.Sprint(b)
			}
			return q.Get(name)
		}
	default:
		data, err := io.ReadAll(io.LimitReader(r.Body, devicefields.MaxImportBytes+1))
		if err != nil {
			return nil, refusal(http.StatusBadRequest, "import_no_file", "The request must carry the CSV file")
		}
		if len(data) > devicefields.MaxImportBytes {
			return nil, tooLarge()
		}
		in.data = data
	}
	in.dryRun = option("dry_run") == "true"
	in.skipBad = option("skip_bad_rows") == "true"
	in.planID = strings.TrimSpace(option("plan_id"))
	return in, nil
}

func tooLarge() error {
	return &devicefields.Refusal{Status: http.StatusRequestEntityTooLarge, Code: "import_too_large",
		Count: devicefields.MaxImportBytes >> 20, English: "The file is larger than " + humanize.System(time.UTC).Bytes(devicefields.MaxImportBytes)}
}

// importProblem is a problem of the plan as the answer gives it, with the
// text in the request's language.
type importProblem struct {
	devicefields.ImportProblem
	Error string `json:"error"`
}

type importRow struct {
	Line     int                         `json:"line"`
	DeviceID string                      `json:"device_id"`
	Changes  []devicefields.ImportChange `json:"changes"`
	Problems []importProblem             `json:"problems"`
	Warnings []importProblem             `json:"warnings"`
}

// importAnswer is the plan as the routes give it. Applied tells a dry run
// (false) from an import; Changed counts what the import changed, Skipped
// the lines it left out for their problems.
type importAnswer struct {
	*devicefields.Plan
	Rows    []importRow `json:"rows"`
	DryRun  bool        `json:"dry_run"`
	Applied bool        `json:"applied"`
	Changed int         `json:"changed"`
	Skipped int         `json:"skipped"`
	Limits  struct {
		Bytes int `json:"bytes"`
		Rows  int `json:"rows"`
	} `json:"limits"`
}

// problemText is the text of a problem in the request's language, the
// English text when the language has none.
func problemText(r *http.Request, p devicefields.ImportProblem) importProblem {
	key := "customfields.err_" + p.Code
	name := p.Key
	if name == "" {
		name = p.Value
	}
	text := kit.T(r, key, kit.Vars("key", name, "value", p.Value, "max", devicefields.MaxText))
	if text == key || text == "" {
		text = p.English
	}
	return importProblem{ImportProblem: p, Error: text}
}

func (h *handlers) answerPlan(r *http.Request, plan *devicefields.Plan, dryRun bool) *importAnswer {
	out := &importAnswer{Plan: plan, Rows: make([]importRow, 0, len(plan.Rows)), DryRun: dryRun}
	out.Limits.Bytes, out.Limits.Rows = devicefields.MaxImportBytes, devicefields.MaxImportRows
	for _, row := range plan.Rows {
		ar := importRow{Line: row.Line, DeviceID: row.DeviceID, Changes: row.Changes, Problems: []importProblem{}, Warnings: []importProblem{}}
		for _, p := range row.Problems {
			ar.Problems = append(ar.Problems, problemText(r, p))
		}
		for _, p := range row.Warnings {
			ar.Warnings = append(ar.Warnings, problemText(r, p))
		}
		out.Rows = append(out.Rows, ar)
	}
	return out
}

// importValues answers POST /api/device-fields/import.
func (h *handlers) importValues(w http.ResponseWriter, r *http.Request) {
	in, err := readImport(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	sheet, err := devicefields.ReadCSV(in.data)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	v := ViewerOf(h.d, r)
	byID, _, err := h.visibleDevices(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	devices := make(map[string]bool, len(byID))
	for id := range byID {
		devices[id] = true
	}
	plan, err := h.fields.PlanImport(r.Context(), v, sheet, devices)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if in.dryRun {
		kit.OK(w, r, h.answerPlan(r, plan, true))
		return
	}
	if in.planID != "" && in.planID != plan.ID {
		h.refuse(w, r, refusal(http.StatusConflict, "import_changed", "The values changed since the dry run; run it again"))
		return
	}
	if !h.maySet(w, r, plan.ImportSets()) {
		return
	}
	changed, err := h.fields.ApplyImport(r.Context(), plan, in.skipBad, kit.UserID(r))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	h.auditValues(r, changed)
	out := h.answerPlan(r, plan, false)
	out.Applied, out.Changed, out.Skipped = true, len(changed), plan.BadRows
	kit.OK(w, r, out)
}
