package attestation

import (
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
)

// Texts here are JavaScript strings as package branding keeps them: UTF-8,
// with a lone surrogate (half of a character outside the basic plane) kept
// as its three WTF-8 bytes, so it is written back as \udXXX in JSON.

// normalizeBadgeText cleans a badge text as normalizeBadgeText did:
// String(value), null and a missing value as "", without the control
// characters U+0000 to U+001F and U+007F, trimmed, cut to limit UTF-16
// units. It fails where String() threw.
func normalizeBadgeText(value any, limit int) (string, error) {
	text := ""
	if value != nil && value != branding.Undefined {
		s, err := branding.ToString(value)
		if err != nil {
			return "", err
		}
		text = s
	}
	return jsjson.Slice(branding.Trim(dropControls(text)), limit), nil
}

// dropControls removes the bytes 0x00 to 0x1F and 0x7F. They are ASCII,
// so removing them byte by byte leaves every other character whole.
func dropControls(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x1f || s[i] == 0x7f {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > 0x1f && c != 0x7f {
			b.WriteByte(c)
		}
	}
	return b.String()
}
