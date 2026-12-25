package sqliteuri

import (
	"database/sql/driver"
	"strings"

	"modernc.org/sqlite"
)

// FoldCase is the SQL function that puts a text in lower case in every
// script, on each SQLite connection of this process. SQLite's own LOWER
// changes A to Z only. Not for an index or anything else the database file
// keeps: other programs that open it don't have the function.
const FoldCase = "neodesk_fold_case"

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(FoldCase, 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch v := args[0].(type) {
			case string:
				return strings.ToLower(v), nil
			case []byte:
				return strings.ToLower(string(v)), nil
			default:
				return v, nil
			}
		})
}
