package message

import (
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
	"golang.org/x/net/idna"
)

// maxMappedLength is the longest domain, in characters, that is mapped and
// encoded. It is longer than any domain in the DNS and bounds the work for
// one.
const maxMappedLength = 1024

// normalizeDomain returns the form of a domain that goes into the address:
// lower case with "xn--" labels, or with toUnicode the letters themselves,
// which stand next to a local part that is not ASCII. Package weburl reads
// the domain, so an IP address comes back in its usual form.
//
// A name it refuses, such as one that mixes right-to-left and Latin letters,
// is encoded without mapping or checking it, and a domain of more than
// maxMappedLength characters stays as it is.
func normalizeDomain(domain string, toUnicode bool) string {
	if utf8.RuneCountInString(domain) > maxMappedLength {
		return domain
	}
	// A capital sharp s is a small one here, not "ss", and the Turkish
	// capital I with a dot keeps its dot: both are other domains
	domain = strings.ToLower(strings.ReplaceAll(domain, "\u0130", "i\u0307"))
	out, ok := "", false
	if !hasURLUnsafe(domain) {
		out, ok = weburl.Host(domain)
	}
	if !ok {
		if strings.ContainsAny(domain, "@[]") {
			return domain // no name, and a changed bracket would free the "@"
		}
		out = fullStops.Replace(domain)
	}
	labels := strings.Split(out, ".")
	for i, label := range labels {
		switch {
		case !isASCII(label) && !toUnicode:
			// The library encodes a label it finds wrong, too, and says so
			if encoded, _ := idna.Punycode.ToASCII(label); isASCII(encoded) {
				labels[i] = encoded
			}
		case ok && toUnicode:
			if decoded, err := idna.Punycode.ToUnicode(label); err == nil {
				labels[i] = decoded
			}
		}
	}
	return strings.Join(labels, ".")
}

// fullStops are the three wide full stops, which separate labels too.
var fullStops = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".")

// hasURLUnsafe reports whether the domain holds a character the URL host
// parser would cut the name at, drop or decode. Such a domain must not
// reach that parser: "evil.example/mail.corp.example" would come back as
// "evil.example".
func hasURLUnsafe(domain string) bool {
	return strings.ContainsFunc(domain, func(c rune) bool {
		return c <= ' ' || c == 0x7f || strings.ContainsRune(`/\?#%`, c)
	})
}
