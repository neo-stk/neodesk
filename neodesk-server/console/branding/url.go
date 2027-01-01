package branding

import (
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// validateBrandingURL checks the address of a logo, background or slide
// picture. It accepts an address on this server (one leading slash, no
// ".." and no control character anywhere), which is returned as written,
// and an http or https URL, which is returned the way a browser writes it
// out. Nothing and the empty text give "". ok is false for everything
// else: other schemes, "//host/..." and text that is no URL. A control
// character would end the quoted url("...") of a background in the
// stylesheet.
func validateBrandingURL(value any) (string, bool) {
	if value == nil || value == Undefined {
		return "", true
	}
	trimmed := trim(toString(value))
	if trimmed == "" {
		return "", true
	}
	if strings.HasPrefix(trimmed, "//") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "/") {
		if strings.Contains(trimmed, "..") || strings.ContainsFunc(trimmed, isControl) {
			return "", false
		}
		return trimmed, true
	}
	u, ok := weburl.Parse(wellFormed(trimmed))
	if !ok || u.Href == "" {
		return "", false
	}
	return u.Href, true
}

// isControl reports the C0 control characters and DEL.
func isControl(r rune) bool { return r < 0x20 || r == 0x7f }
