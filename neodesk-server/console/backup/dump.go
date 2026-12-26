package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The logical dump of the database (console/data.json of a full backup):
//
//	{"_engine":"sqlite","tables":{"<table>":[{"<column>":<value>,...},...],...}}
//
// Every table of the database is in it, the server's tables too, sorted by
// name, each row with its columns in the table's order and each value as
// the old console's driver handed it to JSON.stringify:
//
//	                SQLite                    PostgreSQL
//	integer         number (string past 2^53) int2, int4: number; int8, numeric: string
//	real            number                    float4: its short form; float8: number
//	text            string                    string
//	blob, bytea     {"__buf__":"<base64>"}    {"__buf__":"<base64>"}
//	time            the stored text           ISO text in UTC, milliseconds and microseconds
//	json, jsonb     the stored text           the parsed value
//	boolean         -                         true, false
//
// A table whose name is no plain identifier is left out. One that cannot
// be read fails the dump.

// safeIdent is lib/safeSqlIdent.js: letters, digits and underscores, not
// starting with a digit.
var safeIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func isSafeIdent(name string) bool { return safeIdent.MatchString(name) }

// quoteIdent quotes a name for SQL.
func quoteIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// DumpAllTables returns the dump as JSON text. Every table is read in one
// snapshot (store.DB.InSnapshot), so the dump of a running server is one
// state of it.
func DumpAllTables(ctx context.Context, db *store.DB) ([]byte, error) {
	var dump []byte
	err := db.InSnapshot(ctx, func(tx *store.Tx) error {
		if err := tx.NoTimeLimits(ctx); err != nil {
			return err
		}
		var err error
		dump, err = dumpAllTables(ctx, tx)
		return err
	})
	return dump, err
}

// DumpTables returns the names of the tables in a dump. It reads over the
// rows without keeping them, since a dump can be large, and fails when the
// text breaks off.
func DumpTables(dump []byte) ([]string, error) {
	var names []string
	depth, inTables, next := 0, false, false
	for i := 0; i < len(dump); i++ {
		switch dump[i] {
		case '{', '[':
			depth++
			inTables = inTables || next && depth == 2
			next = false
		case '}', ']':
			depth--
			inTables = inTables && depth >= 2
		case '"':
			start := i + 1
			for i++; i < len(dump) && dump[i] != '"'; i++ {
				if dump[i] == '\\' {
					i++
				}
			}
			if i >= len(dump) {
				return nil, errDumpBrokenOff
			}
			if i+1 < len(dump) && dump[i+1] == ':' {
				key := dump[start:i]
				switch {
				case depth == 1:
					next = string(key) == "tables"
				case depth == 2 && inTables:
					names = append(names, string(key))
				}
			}
		}
	}
	if depth != 0 || len(dump) == 0 {
		return nil, errDumpBrokenOff
	}
	return names, nil
}

var errDumpBrokenOff = errors.New("the dump of the database breaks off")

func dumpAllTables(ctx context.Context, db store.Querier) ([]byte, error) {
	engine := "sqlite"
	query := `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	if db.Dialect() == store.Postgres {
		engine = "postgres"
		// A table somebody else put into the schema and the server may not
		// read is none of the backup's. One with the owner of the server's
		// tables stays in the list, so losing the right on it is noticed.
		query = `SELECT relname::text FROM pg_class
			WHERE relkind IN ('r', 'p') AND relnamespace = current_schema()::regnamespace
				AND (has_table_privilege(oid, 'SELECT') OR relowner = (SELECT relowner FROM pg_class WHERE oid = to_regclass('users')))
			ORDER BY relname`
	}
	names, err := readStrings(ctx, db, query)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	var out bytes.Buffer
	out.WriteString(`{"_engine":"` + engine + `","tables":{`)
	first := true
	for _, name := range names {
		if !isSafeIdent(name) || name == gosrvdb.PrivateTable {
			continue
		}
		rows, err := dumpTable(ctx, db, name)
		if err != nil {
			return nil, fmt.Errorf("read table %s: %w", name, err)
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		out.Write(jsQuote(nil, name))
		out.WriteByte(':')
		out.Write(rows)
	}
	out.WriteString("}}")
	return out.Bytes(), nil
}

func readStrings(ctx context.Context, q store.Querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// dumpTable returns the rows of one table as a JSON array.
func dumpTable(ctx context.Context, db store.Querier, table string) ([]byte, error) {
	if db.Dialect() == store.Postgres {
		return dumpPostgresTable(ctx, db, table)
	}
	return dumpSQLiteTable(ctx, db, table)
}

// dumpSQLiteTable reads every column through unary plus, which leaves the
// value as stored but takes away the declared type: the SQLite driver
// turns text in a DATETIME column into a time otherwise, and the dump
// needs the text.
func dumpSQLiteTable(ctx context.Context, db store.Querier, table string) ([]byte, error) {
	probe, err := db.Query(ctx, `SELECT * FROM `+quoteIdent(table)+` LIMIT 0`)
	if err != nil {
		return nil, err
	}
	columns, err := probe.Columns()
	probe.Close()
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return []byte("[]"), nil
	}
	exprs := make([]string, len(columns))
	for i, c := range columns {
		exprs[i] = "+" + quoteIdent(c) + " AS " + quoteIdent(c)
	}
	rows, err := db.Query(ctx, `SELECT `+strings.Join(exprs, ", ")+` FROM `+quoteIdent(table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]any, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	var out bytes.Buffer
	out.WriteByte('[')
	n := 0
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		if n > 0 {
			out.WriteByte(',')
		}
		n++
		out.WriteByte('{')
		for i, c := range columns {
			if i > 0 {
				out.WriteByte(',')
			}
			out.Write(jsQuote(nil, c))
			out.WriteByte(':')
			out.Write(sqliteValueJSON(values[i]))
		}
		out.WriteByte('}')
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

// sqliteValueJSON is the JSON of a value better-sqlite3 returned, but an
// integer past 2^53-1 either way, which a JSON number does not carry
// exactly to the reader, is its decimal text; a column of integer or
// numeric affinity turns that text back into the integer on restore.
func sqliteValueJSON(v any) []byte {
	switch x := v.(type) {
	case nil:
		return []byte("null")
	case int64:
		if x > maxSafeInteger || x < -maxSafeInteger {
			return jsQuote(nil, strconv.FormatInt(x, 10))
		}
		raw, _ := jsbind.CellOf(x).MarshalJSON()
		return raw
	case float64:
		return []byte(jsbind.Number(x).JSON())
	case string:
		return jsQuote(nil, nodeUTF8([]byte(x)))
	case []byte:
		return bufJSON(x)
	}
	return []byte("null")
}

// bufJSON is a Buffer as the dump writes it.
func bufJSON(b []byte) []byte {
	return []byte(`{"__buf__":"` + base64.StdEncoding.EncodeToString(b) + `"}`)
}

// dumpPostgresTable reads a table with SELECT * and turns each value into
// what node-postgres made of its type.
func dumpPostgresTable(ctx context.Context, db store.Querier, table string) ([]byte, error) {
	rows, err := store.Select(ctx, db, `SELECT * FROM `+quoteIdent(table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteByte('[')
	n := 0
	for rows.Next() {
		dest := make([]any, len(types))
		for i, t := range types {
			dest[i] = postgresTarget(t.DatabaseTypeName())
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if n > 0 {
			out.WriteByte(',')
		}
		n++
		out.WriteByte('{')
		for i, t := range types {
			if i > 0 {
				out.WriteByte(',')
			}
			out.Write(jsQuote(nil, t.Name()))
			out.WriteByte(':')
			raw, err := postgresValueJSON(dest[i])
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", t.Name(), err)
			}
			out.Write(raw)
		}
		out.WriteByte('}')
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

// pgBytes is a bytea column.
type pgBytes struct {
	b     []byte
	valid bool
}

func (p *pgBytes) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*p = pgBytes{}
	case []byte:
		*p = pgBytes{b: append([]byte(nil), v...), valid: true}
	case string:
		*p = pgBytes{b: []byte(v), valid: true}
	default:
		return fmt.Errorf("cannot scan %T into bytea", src)
	}
	return nil
}

// pgText is a column node-postgres passed on as its text.
type pgText struct {
	s     string
	valid bool
}

func (p *pgText) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*p = pgText{}
	case string:
		*p = pgText{s: v, valid: true}
	case []byte:
		*p = pgText{s: string(v), valid: true}
	default:
		*p = pgText{s: fmt.Sprint(v), valid: true}
	}
	return nil
}

func postgresTarget(typeName string) any {
	switch strings.ToUpper(typeName) {
	case "INT2", "INT4", "OID":
		return new(sql.NullInt64)
	case "INT8", "NUMERIC":
		return new(store.Int64String)
	case "FLOAT4", "FLOAT8":
		return new(store.Float)
	case "BOOL":
		return new(sql.NullBool)
	case "TIMESTAMPTZ", "TIMESTAMP", "DATE":
		return new(store.Time)
	case "JSON", "JSONB":
		return new(store.JSONText)
	case "BYTEA":
		return new(pgBytes)
	}
	return new(pgText)
}

func postgresValueJSON(v any) ([]byte, error) {
	switch x := v.(type) {
	case *sql.NullInt64:
		if !x.Valid {
			return []byte("null"), nil
		}
		return strconv.AppendInt(nil, x.Int64, 10), nil
	case *sql.NullBool:
		if !x.Valid {
			return []byte("null"), nil
		}
		return strconv.AppendBool(nil, x.Bool), nil
	case *pgBytes:
		if !x.valid {
			return []byte("null"), nil
		}
		return bufJSON(x.b), nil
	case *pgText:
		if !x.valid {
			return []byte("null"), nil
		}
		return jsQuote(nil, x.s), nil
	case *store.Time:
		if instant, ok := x.Instant(); ok {
			return jsQuote(nil, dumpTime(instant)), nil
		}
		return x.MarshalJSON()
	case interface{ MarshalJSON() ([]byte, error) }:
		return x.MarshalJSON()
	}
	return []byte("null"), nil
}

// dumpTime writes a PostgreSQL time as Date.toISOString does, with the
// microseconds after the milliseconds when it has any, so a restore
// brings the time back whole.
func dumpTime(t time.Time) string {
	iso := httpx.ISOTime(t)
	micro := t.Nanosecond() / 1000 % 1000
	if micro == 0 {
		return iso
	}
	return fmt.Sprintf("%s%03dZ", strings.TrimSuffix(iso, "Z"), micro)
}

// jsQuote appends s as JSON.stringify writes a string: only the quote,
// the backslash and control characters are escaped.
func jsQuote(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	buf = append(buf, '"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				buf = append(buf, '\\', c)
			case c == '\b':
				buf = append(buf, '\\', 'b')
			case c == '\f':
				buf = append(buf, '\\', 'f')
			case c == '\n':
				buf = append(buf, '\\', 'n')
			case c == '\r':
				buf = append(buf, '\\', 'r')
			case c == '\t':
				buf = append(buf, '\\', 't')
			case c < 0x20:
				buf = append(buf, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			default:
				buf = append(buf, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			buf = append(buf, "\ufffd"...)
		} else {
			buf = append(buf, s[i:i+size]...)
		}
		i += size
	}
	return append(buf, '"')
}
