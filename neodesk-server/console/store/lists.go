package store

import (
	"context"
	"database/sql"
	"strings"
)

// JoinList writes a list for a text column as ",a,b,": the commas around
// each name let a filter match one whole name with LIKE. An empty list is
// "".
func JoinList(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return "," + strings.Join(list, ",") + ","
}

// SplitList reads a list JoinList wrote.
func SplitList(s string) []string {
	out := []string{}
	for _, v := range strings.Split(strings.Trim(s, ","), ",") {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ReadStrings are the values of a query's one text column.
func ReadStrings(ctx context.Context, q Querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return All(rows, func(row Scanner) (s string, err error) {
		err = row.Scan(&s)
		return s, err
	})
}

// Scanner is a row of a query: sql.Row and sql.Rows.
type Scanner interface {
	Scan(dest ...any) error
}

// All reads every row with scan and closes rows. It is an empty list, not nil,
// for a query without rows.
func All[T any](rows *sql.Rows, scan func(row Scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
