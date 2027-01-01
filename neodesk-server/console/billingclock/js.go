package billingclock

import (
	"strings"
	"unicode"
)

// jsUpper is String.prototype.toUpperCase for what the flag words need:
// the simple mappings of Unicode, and the ligature ﬀ, which JavaScript
// writes as FF.
func jsUpper(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == 0xFB00 {
			b.WriteString("FF")
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}
