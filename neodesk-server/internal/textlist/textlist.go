// Package textlist reads lists of texts as settings and requests hold them.
package textlist

import "strings"

// Split is the entries of a comma-separated list, trimmed, without blank
// ones; nil for none.
func Split(text string) []string {
	var out []string
	for _, part := range strings.Split(text, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Unique is list trimmed, without blank and repeated entries, each where it
// stands first; nil for none.
func Unique(list []string) []string {
	var out []string
	seen := make(map[string]bool, len(list))
	for _, entry := range list {
		if entry = strings.TrimSpace(entry); entry != "" && !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	return out
}
