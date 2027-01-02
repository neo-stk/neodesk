package message

import (
	"strings"
	"unicode/utf8"
)

// The message is built by rules that were written for JavaScript strings,
// which are sequences of UTF-16 code units: lengths count units, so a
// character outside the Basic Multilingual Plane counts as two.

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}
