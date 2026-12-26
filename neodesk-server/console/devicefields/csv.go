package devicefields

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
)

// CSV files of values. The first line names the columns: id (the device
// ID), then one column per field key. Every other line is one device.
//
// Reading takes what spreadsheets write: a UTF-8 byte order mark, a comma
// or a semicolon (Excel in German and other languages) or a tab between
// cells, cells in double quotes with separators, quotes ("") and line
// breaks in them, and CRLF or LF line ends.
//
// A cell of the import:
//   - empty: the value stays as it is
//   - ClearMarker ("-") alone: the value is cleared
//   - anything else: the new value, read like a value of the command line
//     (Field.Parse), a choice field's several values separated by ";"
//
// Writing puts a single quote in front of a text that a spreadsheet would
// read as a formula (it starts with = + - @, a tab or a carriage return,
// after any single quotes), so it shows as text; reading takes one such
// quote off again, so an export imports back unchanged. Numbers and dates
// are written as they are.

// ClearMarker is the cell of an import that clears a value.
const ClearMarker = "-"

// Limits of an import. They are in the docs.
const (
	// MaxImportBytes is the largest file.
	MaxImportBytes = 2_000_000
	// MaxImportRows is the most devices one file names.
	MaxImportRows = 10000
)

// Sheet is a CSV file of values as read: the column names after the id
// column, and the lines.
type Sheet struct {
	// Columns are the names of the columns after id, trimmed, in their
	// order; "" for a column without a name.
	Columns []string
	Rows    []SheetRow
}

// SheetRow is one line: its number in the file (the column names are line
// 1), the device ID and the cells of Columns ("" for a missing cell).
type SheetRow struct {
	Line     int
	DeviceID string
	Cells    []string
}

// ReadCSV reads a CSV file of values. A file it can't take is a refusal:
// import_too_large, import_empty, import_no_id, import_column_twice (Key
// names it), import_bad_csv (Count is the line), import_too_many_rows.
func ReadCSV(data []byte) (*Sheet, error) {
	if len(data) > MaxImportBytes {
		r := bad("import_too_large", "The file is larger than %s", humanize.System(time.UTC).Bytes(MaxImportBytes))
		r.Status = http.StatusRequestEntityTooLarge
		return nil, r
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, bad("import_not_utf8", "The file must be UTF-8 text")
	}
	text := string(data)
	reader := csv.NewReader(strings.NewReader(text))
	reader.Comma = separatorOf(text)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, bad("import_empty", "The file names no devices")
	}
	if err != nil {
		return nil, unreadable(err)
	}
	idColumn := -1
	sheet := &Sheet{}
	// columnOf maps a cell's index to its column in sheet.Columns, -1 for
	// the id column
	columnOf := make([]int, len(header))
	seen := map[string]bool{}
	for i, name := range header {
		name = strings.TrimSpace(exportfile.UnText(name))
		lower := strings.ToLower(name)
		if idColumn < 0 && (lower == "id" || lower == "device_id") {
			idColumn, columnOf[i] = i, -1
			continue
		}
		if name != "" {
			if seen[lower] {
				r := bad("import_column_twice", "The file has the column %s twice", name)
				r.Key = name
				return nil, r
			}
			seen[lower] = true
		}
		columnOf[i] = len(sheet.Columns)
		sheet.Columns = append(sheet.Columns, name)
	}
	if idColumn < 0 {
		return nil, bad("import_no_id", "The first line must name the column id, with the device IDs")
	}
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, unreadable(err)
		}
		line, _ := reader.FieldPos(0)
		row := SheetRow{Line: line, Cells: make([]string, len(sheet.Columns))}
		blank := true
		for i, cell := range record {
			if strings.TrimSpace(cell) != "" {
				blank = false
			}
			if i >= len(columnOf) {
				continue
			}
			if columnOf[i] < 0 {
				row.DeviceID = strings.TrimSpace(exportfile.UnText(strings.TrimSpace(cell)))
				continue
			}
			row.Cells[columnOf[i]] = cell
		}
		if blank {
			continue
		}
		if len(sheet.Rows) == MaxImportRows {
			r := bad("import_too_many_rows", "The file names more than %d devices", MaxImportRows)
			r.Count = MaxImportRows
			return nil, r
		}
		sheet.Rows = append(sheet.Rows, row)
	}
	if len(sheet.Rows) == 0 {
		return nil, bad("import_empty", "The file names no devices")
	}
	return sheet, nil
}

// unreadable is the refusal of a file the CSV reader stopped at.
func unreadable(err error) error {
	line := 1
	var parse *csv.ParseError
	if errors.As(err, &parse) {
		line = parse.StartLine
	}
	r := bad("import_bad_csv", "The file is no CSV file the import can read (line %d)", line)
	r.Count = line
	return r
}

// separatorOf is the separator of the file: the one of comma, semicolon
// and tab that its first line has most of outside quotes, a comma when it
// has none.
func separatorOf(text string) rune {
	counts := map[rune]int{}
	quoted := false
	for _, c := range text {
		if c == '"' {
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		if c == '\n' || c == '\r' {
			break
		}
		if c == ',' || c == ';' || c == '\t' {
			counts[c]++
		}
	}
	best := ','
	for _, c := range []rune{';', '\t'} {
		if counts[c] > counts[best] {
			best = c
		}
	}
	return best
}

// ExportCell is a stored value as the export writes it: the text form
// (Field.Text), safe to open in a spreadsheet. Numbers and dates keep
// their sign and form.
func (f *Field) ExportCell(stored string) string {
	text := f.Text(stored)
	switch f.Type {
	case TypeNumber, TypeDate, TypeYesNo:
		return text
	}
	return exportfile.Text(text)
}

// Separator is the separator of a CSV export: "," (the default) or ";"
// (also "semicolon"), anything else is refused.
func Separator(name string) (rune, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", ",", "comma":
		return ',', nil
	case ";", "semicolon":
		return ';', nil
	}
	return 0, bad("bad_separator", "The separator must be comma or semicolon")
}

// WriteCSV writes the stored values of fields for devices as CSV: a byte
// order mark (so spreadsheets read it as UTF-8), the line of column names
// (id and the keys) and one line per device, with CRLF line ends. orgs
// are the devices' organizations; a field of an organization is empty on
// devices outside it.
func WriteCSV(w io.Writer, sep rune, fields []*Field, devices []string, stored map[string]map[int64]Stored, orgs map[string]map[string]bool) error {
	out := exportfile.NewWriterSep(w, sep)
	record := make([]string, 0, len(fields)+1)
	record = append(record, "id")
	for _, f := range fields {
		record = append(record, f.Key)
	}
	if err := out.Write(record); err != nil {
		return err
	}
	for _, id := range devices {
		record = record[:0]
		record = append(record, exportfile.Text(id))
		for _, f := range fields {
			cell := ""
			if s, ok := stored[id][f.ID]; ok && applies(f, orgs[id]) {
				cell = f.ExportCell(s.Value)
			}
			record = append(record, cell)
		}
		if err := out.Write(record); err != nil {
			return err
		}
	}
	return out.Flush()
}

// ImportChange is one value an import sets or clears: the text forms
// before and after ("" for none).
type ImportChange struct {
	Key string `json:"key"`
	Old string `json:"old"`
	New string `json:"new"`
}

// ImportProblem is what is wrong with a line or one of its cells: a code
// the console's strings know as customfields.err_<code>, the field's key
// ("" for the line), the English text and its values.
type ImportProblem struct {
	Key     string `json:"key"`
	Code    string `json:"code"`
	English string `json:"-"`
	Value   string `json:"value,omitempty"`
}

// ImportRow is one line of the plan: what it changes, what is wrong with
// it (problems keep the line from being imported), and what it leaves
// to know (warnings: a required field that stays empty).
type ImportRow struct {
	Line     int             `json:"line"`
	DeviceID string          `json:"device_id"`
	Changes  []ImportChange  `json:"changes"`
	Problems []ImportProblem `json:"problems"`
	Warnings []ImportProblem `json:"warnings"`

	sets []Set
}

// Plan is what an import of a sheet would do. Rows lists the lines that
// change something or have problems or warnings; Unchanged counts the
// others. UnknownColumns are column names that are no key of a field the
// account sees (a field it may not see is named the same way as one that
// doesn't exist); a file with any is never imported.
type Plan struct {
	Columns        []string    `json:"columns"`
	UnknownColumns []string    `json:"unknown_columns"`
	Rows           []ImportRow `json:"rows"`
	Lines          int         `json:"lines"`
	Changes        int         `json:"changes"`
	BadRows        int         `json:"bad_rows"`
	Unchanged      int         `json:"unchanged"`
	// ID names the plan: the same file on the same values gives the same
	// ID, so the real run can check that it does what the dry run showed.
	ID string `json:"plan_id"`
}

// PlanImport works out what importing the sheet would do for the viewer,
// without changing anything. devices are the devices the viewer sees; a
// line naming another device is a problem (unknown_device) the same as a
// device that doesn't exist.
func (s *Service) PlanImport(ctx context.Context, v *Viewer, sheet *Sheet, devices map[string]bool) (*Plan, error) {
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, err
	}
	visible := Visible(all, v)
	plan := &Plan{Columns: []string{}, UnknownColumns: []string{}, Rows: []ImportRow{}, Lines: len(sheet.Rows)}
	columns := make([]*Field, len(sheet.Columns))
	for i, name := range sheet.Columns {
		if name == "" {
			continue
		}
		f := ByKey(visible, strings.ToLower(name))
		if f == nil {
			plan.UnknownColumns = append(plan.UnknownColumns, name)
			continue
		}
		columns[i] = f
		plan.Columns = append(plan.Columns, f.Key)
	}
	var known []string
	for _, row := range sheet.Rows {
		if devices[row.DeviceID] {
			known = append(known, row.DeviceID)
		}
	}
	used := []*Field{}
	for _, f := range columns {
		if f != nil {
			used = append(used, f)
		}
	}
	// Required fields without a column stay as they are; those with one
	// are checked per line
	stored, err := s.StoredValues(ctx, used, known)
	if err != nil {
		return nil, err
	}
	var orgs map[string]map[string]bool
	if hasOrgFields(used) {
		orgs = DeviceOrgs(ctx, s.db, known)
	}
	seenLine := map[string]int{}
	for _, sr := range sheet.Rows {
		row := ImportRow{Line: sr.Line, DeviceID: sr.DeviceID, Changes: []ImportChange{}, Problems: []ImportProblem{}, Warnings: []ImportProblem{}}
		switch {
		case sr.DeviceID == "":
			row.Problems = append(row.Problems, ImportProblem{Code: "import_no_device", English: "The line has no device ID"})
		case !devices[sr.DeviceID]:
			row.Problems = append(row.Problems, ImportProblem{Code: "device_not_found", English: "No such device: " + sr.DeviceID, Value: sr.DeviceID})
		case seenLine[sr.DeviceID] > 0:
			row.Problems = append(row.Problems, ImportProblem{Code: "import_device_twice", English: "The device is on an earlier line too", Value: sr.DeviceID})
		}
		if sr.DeviceID != "" && seenLine[sr.DeviceID] == 0 {
			seenLine[sr.DeviceID] = sr.Line
		}
		named := len(row.Problems) == 0
		for i, f := range columns {
			if f == nil {
				continue
			}
			cell := sr.Cells[i]
			trimmed := strings.TrimSpace(cell)
			old := ""
			if sv, ok := stored[sr.DeviceID][f.ID]; ok {
				old = sv.Value
			}
			fits := named && applies(f, orgs[sr.DeviceID])
			if trimmed == "" {
				if fits && f.Required && old == "" && f.DefaultStored() == "" {
					row.Warnings = append(row.Warnings, ImportProblem{Key: f.Key, Code: "import_required_empty", English: f.Label + " is required and stays empty"})
				}
				continue
			}
			if named && !fits {
				row.Problems = append(row.Problems, ImportProblem{Key: f.Key, Code: "import_not_applicable", English: f.Label + " is a field of another organization than the device's"})
				continue
			}
			var p Parsed
			if trimmed == ClearMarker {
				p = Parsed{Empty: true}
				if f.Required {
					row.Problems = append(row.Problems, ImportProblem{Key: f.Key, Code: "required", English: f.Label + " is required and can't be cleared"})
					continue
				}
			} else {
				p, err = f.Parse(exportfile.UnText(trimmed))
				if err != nil {
					ref := IsRefusal(err)
					if ref == nil {
						return nil, err
					}
					row.Problems = append(row.Problems, ImportProblem{Key: f.Key, Code: ref.Code, English: ref.English, Value: trimmed})
					continue
				}
			}
			if !named {
				continue
			}
			if p.Empty && old == "" || !p.Empty && p.Stored == old {
				continue
			}
			row.Changes = append(row.Changes, ImportChange{Key: f.Key, Old: f.Text(old), New: f.Text(p.Stored)})
			row.sets = append(row.sets, Set{Field: f, DeviceID: sr.DeviceID, Value: p})
		}
		if len(row.Problems) > 0 {
			plan.BadRows++
		}
		if len(row.Changes) == 0 && len(row.Problems) == 0 && len(row.Warnings) == 0 {
			plan.Unchanged++
			continue
		}
		plan.Changes += len(row.Changes)
		plan.Rows = append(plan.Rows, row)
	}
	plan.ID = plan.hash()
	return plan, nil
}

// hash names what the plan does: every change and problem in order.
func (p *Plan) hash() string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			h.Write([]byte(part))
			h.Write([]byte{0})
		}
	}
	write(p.UnknownColumns...)
	for _, row := range p.Rows {
		write("row", strconv.Itoa(row.Line), row.DeviceID)
		for _, c := range row.Changes {
			write("change", c.Key, c.Old, c.New)
		}
		for _, pr := range row.Problems {
			write("problem", pr.Key, pr.Code)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ApplyImport sets what the plan lists, in one transaction. A plan with
// unknown columns is refused (unknown_field, the first one's key); so is
// one with lines that have problems (import_has_problems, Count), unless
// skipBad leaves those lines out. by is the account, 0 for the server.
func (s *Service) ApplyImport(ctx context.Context, plan *Plan, skipBad bool, by int64) ([]Changed, error) {
	if len(plan.UnknownColumns) > 0 {
		return nil, unknownField(plan.UnknownColumns[0])
	}
	if plan.BadRows > 0 && !skipBad {
		r := bad("import_has_problems", "%d lines have problems; fix them, or import with skip_bad_rows=true to leave them out", plan.BadRows)
		r.Count = plan.BadRows
		return nil, r
	}
	sets := plan.ImportSets()
	if len(sets) == 0 {
		return []Changed{}, nil
	}
	return s.Write(ctx, sets, by)
}

// ImportSets are the values the real run of the plan sets, in order: the
// changes of every line without problems.
func (p *Plan) ImportSets() []Set {
	var out []Set
	for _, row := range p.Rows {
		if len(row.Problems) > 0 {
			continue
		}
		out = append(out, row.sets...)
	}
	return out
}
