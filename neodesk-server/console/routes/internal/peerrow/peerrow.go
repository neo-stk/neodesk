// Package peerrow reads a device's row in the console's own table of devices,
// peer, which stands beside the signal server's table, peers.
//
// The two databases keep the info of a device differently: SQLite as text,
// PostgreSQL in a JSON column (jsonb), which holds any JSON value and
// normalizes an object (its keys sorted by length, then by name).
package peerrow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// Row is a device as the console knows it.
type Row struct {
	Note string
	// Info is the device's info as its column holds it. Not valid stands
	// for NULL.
	Info sql.NullString
	// Document says the column is a PostgreSQL JSON column, which holds a
	// JSON value. A text column holds text that should be JSON.
	Document bool
}

// Read reads the device's row, nil when there is none or it is marked
// deleted.
func Read(ctx context.Context, db *store.DB, id string) (*Row, error) {
	rows, err := db.Query(ctx, "SELECT note, info FROM peer WHERE id = ? AND "+db.Pick("is_deleted = 0", "NOT is_deleted"), id)
	if err != nil {
		return nil, fmt.Errorf("load device %s: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("load device %s: %w", id, err)
		}
		return nil, nil
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("load device %s: %w", id, err)
	}
	var note sql.NullString
	p := &Row{Document: strings.HasPrefix(strings.ToUpper(types[1].DatabaseTypeName()), "JSON")}
	if err := rows.Scan(&note, &p.Info); err != nil {
		return nil, fmt.Errorf("load device %s: %w", id, err)
	}
	p.Note = note.String
	return p, rows.Close()
}

// ParsedInfo is the info as the routes saw it after JSON.parse. It fails
// where JSON.parse threw.
//
// From a text column, no info is an empty object and the rest is parsed;
// the text null fails, because the lookup itself read members of what the
// text holds. From a JSON column, a text is parsed like the text of a text
// column, NULL is null, and every other value is itself (a number or a
// flag has no members, like an empty object).
func (p *Row) ParsedInfo() (jsjson.Value, error) {
	text := p.Info.String
	if p.Document {
		if !p.Info.Valid {
			return jsjson.NullValue, nil
		}
		value, err := jsjson.Parse(text)
		if err != nil {
			return jsjson.Value{}, fmt.Errorf("read the info document: %w", err)
		}
		if value.Kind() != jsjson.String {
			return value, nil
		}
		text = value.Str()
	}
	if text == "" {
		return jsjson.Parse("{}")
	}
	value, err := jsjson.Parse(text)
	if err == nil && value.Kind() == jsjson.Null {
		err = errNullInfo
	}
	return value, err
}

// errNullInfo is the TypeError of reading a member of null: the info of
// a device was the text "null".
var errNullInfo = errors.New("Cannot read properties of null")
