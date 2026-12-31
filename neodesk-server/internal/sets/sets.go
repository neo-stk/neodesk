// Package sets makes the lookup maps that say which values are in a list.
package sets

// Of returns a map that is true for every value of list.
func Of[T comparable](list ...T) map[T]bool {
	set := make(map[T]bool, len(list))
	for _, v := range list {
		set[v] = true
	}
	return set
}
