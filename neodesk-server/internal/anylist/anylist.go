// Package anylist turns a list into one of any, as the arguments of a
// statement and the lists of a JSON value are.
package anylist

// Of is the items as a list of any.
func Of[T any](items []T) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}
