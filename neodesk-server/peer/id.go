package peer

import "regexp"

var idRegexp = regexp.MustCompile(`^[A-Za-z0-9_-]{6,16}$`)

// ValidID reports whether id has the form of an id a device registers with:
// 6 to 16 letters, digits, hyphens and underscores.
func ValidID(id string) bool { return idRegexp.MatchString(id) }
