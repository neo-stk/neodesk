package reports

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
)

// ToCSV writes rows as a CSV file (package exportfile): a header line
// with the keys of every row in the order they first come, then one line
// per row. A list or an object is written as JSON, a time as the ISO text
// the JSON answers carry, a number as its JavaScript text ("." decimals,
// no grouping), any other value as its JavaScript text; null and missing
// values are empty. A text that a spreadsheet would read as a formula
// starts with a single quote (exportfile.Text). No rows give the empty
// text.
func (e *Engine) ToCSV(rows []any) string {
	if len(rows) == 0 {
		return ""
	}
	var columns []string
	seen := map[string]bool{}
	for _, row := range rows {
		if o, ok := row.(*goapi.Object); ok {
			for _, key := range o.Keys() {
				if !seen[key] {
					seen[key] = true
					columns = append(columns, key)
				}
			}
		}
	}
	header := make([]string, len(columns))
	for i, column := range columns {
		header[i] = e.csvCell(column, true)
	}
	lines := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := make([]string, len(columns))
		for i, column := range columns {
			v, found := prop(row, column)
			cells[i] = e.csvCell(v, found)
		}
		lines = append(lines, cells)
	}
	data, err := exportfile.CSV(header, lines)
	if err != nil {
		// writes to memory do not fail
		panic(err)
	}
	return string(data)
}

// csvCell is a value in a CSV line; found false is undefined.
func (e *Engine) csvCell(v any, found bool) string {
	if !found || v == nil {
		return ""
	}
	switch t := v.(type) {
	case []any, *goapi.Object:
		return string(Stringify(t))
	case Date:
		return exportfile.Time(t.T)
	case string:
		return exportfile.Text(t)
	}
	return e.clock.String(v)
}

// CSVRows are the rows the CSV export writes for a report, as the route
// chose them: the list data[section] when there is one, otherwise one
// row of the top-level values that are not objects, or none. A device
// list with field columns has their values as text (Field.Text).
func (r *Report) CSVRows(section jsbind.Value) []any {
	if section.Truthy() {
		if rows, ok := r.Filters.text[section.ToString()]; ok {
			return rows
		}
		if list, ok := r.Data.Get(section.ToString()).([]any); ok {
			return list
		}
	}
	flat := goapi.NewObject()
	for _, key := range r.Data.Keys() {
		if v := r.Data.Get(key); !isObject(v) {
			flat.Set(key, v)
		}
	}
	if flat.Len() == 0 {
		return []any{}
	}
	return []any{flat}
}
