package jsbind

import (
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// ScanRows reads the rows of a statement whose columns the caller doesn't
// know: their names, and for each row the values in that order. A time
// column is a *store.Time and any other a *Cell, unless typed, which may
// be nil, gives the place for a column of the type with this upper-case
// name.
func ScanRows(rows *store.Rows, typed func(typeName string) any) (columns []string, out [][]any, err error) {
	columns, err = rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		values := make([]any, len(columns))
		for i := range values {
			name := types[i].DatabaseTypeName()
			values[i] = new(Cell)
			if store.IsTimeColumnOf(columns[i], name) {
				values[i] = new(store.Time)
			}
			if typed == nil {
				continue
			}
			if value := typed(strings.ToUpper(name)); value != nil {
				values[i] = value
			}
		}
		if err := rows.Scan(values...); err != nil {
			return nil, nil, err
		}
		out = append(out, values)
	}
	return columns, out, rows.Err()
}
