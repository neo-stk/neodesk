package reports

import (
	"context"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// SelectRows runs a query and returns its rows as the old console's
// drivers returned them: one object per row with the columns in order,
// each value as fromDriver makes it. Of two columns with one name the
// object keeps the place of the first and the value of the last, as a
// JavaScript row object did.
//
// local is the zone PostgreSQL times without a zone are read in; nil is
// UTC, the zone the database keeps its times in.
func SelectRows(ctx context.Context, q store.Querier, local *time.Location, query string, args ...any) ([]*goapi.Object, error) {
	if local == nil {
		local = time.UTC
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(types))
	typeNames := make([]string, len(types))
	for i, t := range types {
		names[i], typeNames[i] = t.Name(), t.DatabaseTypeName()
	}
	out := []*goapi.Object{}
	values := make([]any, len(types))
	targets := make([]any, len(types))
	for i := range values {
		targets[i] = &values[i]
	}
	for rows.Next() {
		for i := range values {
			values[i] = nil
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := goapi.NewObject()
		for i, name := range names {
			v := fromDriver(q.Dialect(), typeNames[i], values[i], local)
			if s, isText := v.(string); isText && q.Dialect() == store.SQLite && store.IsTimeColumn(name) {
				// SQLite keeps a time as text: the instant, as on PostgreSQL
				if t, ok := store.ParseTime(s); ok {
					v = Date{T: t}
				}
			}
			row.Set(name, v)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
