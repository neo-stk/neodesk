package message

import (
	"strings"
	"unicode/utf8"
)

// The message is built by rules that were written for JavaScript strings,
// which are sequences of UTF-16 code units: lengths count units, so a
// character outside the Basic Multilingual Plane counts as two. The helpers
// here give Go strings the same view.

// utf16Units converts a string to UTF-16 code units. Bytes that are no valid
// UTF-8 become U+FFFD.
func utf16Units(s string) []uint16 {
	units := make([]uint16, 0, len(s))
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			units = append(units, uint16(0xd800+(r>>10)), uint16(0xdc00+(r&0x3ff)))
		} else {
			units = append(units, uint16(r))
		}
	}
	return units
}

// unitsString converts UTF-16 code units back to a string. Half of a
// surrogate pair on its own becomes U+FFFD.
func unitsString(units []uint16) string {
	var out strings.Builder
	out.Grow(len(units))
	for i := 0; i < len(units); i++ {
		u := rune(units[i])
		switch {
		case u >= 0xd800 && u < 0xdc00 && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] < 0xe000:
			out.WriteRune(0x10000 + (u-0xd800)<<10 + rune(units[i+1]) - 0xdc00)
			i++
		case u >= 0xd800 && u < 0xe000:
			out.WriteRune(utf8.RuneError)
		default:
			out.WriteRune(u)
		}
	}
	return out.String()
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}
