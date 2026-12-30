//go:build windows

package safepath

// openFlags is empty: Windows has no such flag, and the comparison in
// OpenRegular tells a link's target from the link.
const openFlags = 0
