package backup

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A dump of the other database has values PostgreSQL refuses for the
// column they go to: SQLite keeps an empty text or a time in milliseconds
// in a column PostgreSQL types as a timestamp, a 0 or 1 where PostgreSQL
// has a boolean, any text where it has JSON. One refused value rolls back
// the whole table, so before a row is written each value is made what
// its column takes, by the column's type in the database's own catalogue.

// columnRule is what a column of a PostgreSQL table takes.
type columnRule struct {
	// kind is the group of the column's data_type (see kindOf)
	kind string
	// notNull and hasDefault: a value that becomes NULL in a NOT NULL
	// column with a default is left out of the row, so the default fills
	// it
	notNull, hasDefault bool
}

// columnRules reads the columns of a PostgreSQL table from
// information_schema.
func columnRules(ctx context.Context, db *store.DB, table string) (map[string]columnRule, error) {
	rows, err := db.Query(ctx, `SELECT column_name, data_type, is_nullable, column_default IS NOT NULL
		FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ?`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]columnRule{}
	for rows.Next() {
		var name, typ, nullable string
		var hasDefault bool
		if err := rows.Scan(&name, &typ, &nullable, &hasDefault); err != nil {
			return nil, err
		}
		out[name] = columnRule{kind: kindOf(typ), notNull: nullable == "NO", hasDefault: hasDefault}
	}
	return out, rows.Err()
}

// kindOf groups PostgreSQL's data_type names by how a value is made to fit.
func kindOf(dataType string) string {
	switch dataType {
	case "timestamp with time zone", "timestamp without time zone":
		return "timestamp"
	case "date":
		return "date"
	case "boolean":
		return "boolean"
	case "smallint", "integer", "bigint":
		return "integer"
	case "numeric", "real", "double precision":
		return "number"
	case "json", "jsonb":
		return "json"
	}
	return ""
}

// pgValue is v as the column of rule takes it, and whether it is left out
// of the row so the column's default fills it.
func pgValue(rule columnRule, v any) (value any, omit bool) {
	value = fitValue(rule.kind, v)
	if value == nil && rule.notNull && rule.hasDefault {
		return nil, true
	}
	return value, false
}

func fitValue(kind string, v any) any {
	if kind == "" || v == nil {
		return v
	}
	text, isText := v.(string)
	if isText && strings.TrimSpace(text) == "" {
		// SQLite keeps "" where PostgreSQL has no value at all
		return nil
	}
	switch kind {
	case "timestamp", "date":
		n, isNumber := numberOf(v)
		if !isNumber {
			return v
		}
		t := epochTime(n)
		if kind == "date" {
			return t.Format("2006-01-02")
		}
		return t.Format(time.RFC3339Nano)
	case "boolean":
		if n, isNumber := numberOf(v); isNumber {
			return n != 0
		}
	case "integer", "number":
		if b, isBool := v.(bool); isBool {
			if b {
				return float64(1)
			}
			return float64(0)
		}
	case "json":
		if isText && !json.Valid([]byte(text)) {
			// text that is no JSON goes in as a JSON string
			return branding.Stringify(text)
		}
	}
	return v
}

// numberOf is v as a number when it is one or a text of digits only.
func numberOf(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" || strings.Trim(s, "0123456789") != "" && !(strings.HasPrefix(s, "-") && strings.Trim(s[1:], "0123456789") == "") {
			return 0, false
		}
		n, err := strconv.ParseFloat(s, 64)
		return n, err == nil
	}
	return 0, false
}

// epochTime is a time stored as a number: milliseconds since 1970 when it
// is that large (after March 1973 in milliseconds, after the year 5138 in
// seconds), else seconds.
func epochTime(n float64) time.Time {
	if math.Abs(n) >= 1e11 {
		return time.UnixMilli(int64(n)).UTC()
	}
	return time.Unix(int64(n), 0).UTC()
}

// sqliteValue is v as a SQLite column of the declared type decl takes it,
// for a dump of PostgreSQL: true and false are 1 and 0, a JSON value is
// its text, and a time in a column of integers is its milliseconds since
// 1970, as the console keeps times there.
func sqliteValue(decl string, v any) any {
	switch x := v.(type) {
	case bool:
		if x {
			return float64(1)
		}
		return float64(0)
	case *branding.Object, []any:
		return branding.Stringify(x)
	case string:
		if strings.Contains(decl, "INT") {
			if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
				return float64(t.UnixMilli())
			}
		}
	}
	return v
}
