// Package weburl reads web addresses the way browsers do, by the WHATWG URL
// standard: "http://0x7f.1/" is 127.0.0.1, tabs in it count for nothing and a
// name such as "bücher.example" is "xn--bcher-kva.example". The console reads
// every address somebody types or sends with it, so a check and the request
// that follows it see the same host.
package weburl

import (
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// URL is a parsed URL with the members of JavaScript's URL object that
// the console reads.
type URL struct {
	// Href is the whole URL in its normal form. It is set for http and
	// https URLs only, the ones a check can let through.
	Href string
	// Protocol is the scheme with its colon: "http:".
	Protocol string
	Username string
	Password string
	// Hostname is the host in its normal form: a domain in lower case, an
	// IPv4 address as four decimal numbers ("http://0x7f.1/" has the
	// hostname "127.0.0.1"), an IPv6 address in brackets.
	Hostname string
	// Port is the port as text, "" for the scheme's own port.
	Port string
	// Pathname, Search and Hash are set for http and https URLs.
	Pathname string
	Search   string
	Hash     string
}

// defaultPorts are the schemes that have a host by rule ("special"
// schemes) and their ports; file has none.
var defaultPorts = map[string]int{"ftp": 21, "file": -1, "http": 80, "https": 443, "ws": 80, "wss": 443}

type parseState int

const (
	stateSchemeStart parseState = iota
	stateScheme
	stateSpecialAuthoritySlashes
	stateSpecialAuthorityIgnoreSlashes
	statePathOrAuthority
	stateAuthority
	stateHost
	statePort
	stateFile
	stateFileSlash
	stateFileHost
	statePathStart
	statePath
	stateOpaquePath
	stateQuery
	stateFragment
)

const eof = rune(-1)

func isASCIIAlpha(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isASCIIDigit(c rune) bool { return c >= '0' && c <= '9' }
func isASCIIHex(c rune) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// Parse is new URL(text) without a base: it reads an absolute URL. ok is
// false where the constructor throws.
func Parse(text string) (u *URL, ok bool) {
	input := []rune(strings.TrimFunc(text, func(r rune) bool { return r >= 0 && r <= 0x20 }))
	kept := input[:0]
	for _, c := range input {
		if c != '\t' && c != '\n' && c != '\r' {
			kept = append(kept, c)
		}
	}
	input = kept

	var (
		scheme                     string
		special                    bool
		state                      = stateSchemeStart
		schemeBuf                  strings.Builder
		buffer                     []rune
		atSignSeen, insideBrackets bool
		passwordTokenSeen          bool
		username, password         strings.Builder
		host                       string
		port                       = -1
		path                       []string
		query, fragment            strings.Builder
		hasQuery, hasFragment      bool
		querySet                   = isQueryEncode
	)
	at := func(i int) rune {
		if i < 0 || i >= len(input) {
			return eof
		}
		return input[i]
	}
	isDriveLetter := func(b []rune) bool {
		return len(b) == 2 && isASCIIAlpha(b[0]) && (b[1] == ':' || b[1] == '|')
	}

	for p := 0; ; p++ {
		c := at(p)
		switch state {
		case stateSchemeStart:
			if !isASCIIAlpha(c) {
				return nil, false
			}
			schemeBuf.WriteRune(lowerASCII(c))
			state = stateScheme

		case stateScheme:
			switch {
			case isASCIIAlpha(c) || isASCIIDigit(c) || c == '+' || c == '-' || c == '.':
				schemeBuf.WriteRune(lowerASCII(c))
			case c == ':':
				scheme = schemeBuf.String()
				_, special = defaultPorts[scheme]
				if special {
					querySet = isSpecialQueryEncode
				}
				switch {
				case scheme == "file":
					state = stateFile
				case special:
					state = stateSpecialAuthoritySlashes
				case at(p+1) == '/':
					state = statePathOrAuthority
					p++
				default:
					state = stateOpaquePath
				}
			default:
				// Without a scheme the text would be a relative reference,
				// and there is nothing it could be relative to
				return nil, false
			}

		case stateSpecialAuthoritySlashes:
			if c == '/' && at(p+1) == '/' {
				p++
			} else {
				p--
			}
			state = stateSpecialAuthorityIgnoreSlashes

		case stateSpecialAuthorityIgnoreSlashes:
			if c != '/' && c != '\\' {
				state = stateAuthority
				p--
			}

		case statePathOrAuthority:
			if c == '/' {
				state = stateAuthority
			} else {
				state = statePath
				p--
			}

		case stateAuthority:
			switch {
			case c == '@':
				if atSignSeen {
					buffer = append([]rune("%40"), buffer...)
				}
				atSignSeen = true
				for _, cp := range buffer {
					if cp == ':' && !passwordTokenSeen {
						passwordTokenSeen = true
						continue
					}
					if passwordTokenSeen {
						percentEncode(&password, cp, isUserinfoEncode)
					} else {
						percentEncode(&username, cp, isUserinfoEncode)
					}
				}
				buffer = buffer[:0]
			case c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\'):
				if atSignSeen && len(buffer) == 0 {
					return nil, false
				}
				p -= len(buffer) + 1
				buffer = buffer[:0]
				state = stateHost
			default:
				buffer = append(buffer, c)
			}

		case stateHost:
			switch {
			case c == ':' && !insideBrackets:
				if len(buffer) == 0 {
					return nil, false
				}
				parsed, ok := parseHost(string(buffer), !special)
				if !ok {
					return nil, false
				}
				host = parsed
				buffer = buffer[:0]
				state = statePort
			case c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\'):
				p--
				if special && len(buffer) == 0 {
					return nil, false
				}
				parsed, ok := parseHost(string(buffer), !special)
				if !ok {
					return nil, false
				}
				host = parsed
				buffer = buffer[:0]
				state = statePathStart
			default:
				if c == '[' {
					insideBrackets = true
				}
				if c == ']' {
					insideBrackets = false
				}
				buffer = append(buffer, c)
			}

		case statePort:
			switch {
			case isASCIIDigit(c):
				buffer = append(buffer, c)
			case c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\'):
				if len(buffer) != 0 {
					n := 0
					for _, digit := range buffer {
						n = n*10 + int(digit-'0')
						if n > 65535 {
							return nil, false
						}
					}
					port = n
					if def, ok := defaultPorts[scheme]; ok && def == n {
						port = -1
					}
					buffer = buffer[:0]
				}
				state = statePathStart
				p--
			default:
				return nil, false
			}

		case stateFile:
			if c == '/' || c == '\\' {
				state = stateFileSlash
			} else {
				state = statePath
				p--
			}

		case stateFileSlash:
			if c == '/' || c == '\\' {
				state = stateFileHost
			} else {
				state = statePath
				p--
			}

		case stateFileHost:
			if c == eof || c == '/' || c == '\\' || c == '?' || c == '#' {
				p--
				switch {
				case isDriveLetter(buffer):
					state = statePath
				case len(buffer) == 0:
					state = statePathStart
				default:
					parsed, ok := parseHost(string(buffer), false)
					if !ok {
						return nil, false
					}
					if parsed == "localhost" {
						parsed = ""
					}
					host = parsed
					buffer = buffer[:0]
					state = statePathStart
				}
			} else {
				buffer = append(buffer, c)
			}

		case statePathStart:
			switch {
			case special:
				state = statePath
				if c != '/' && c != '\\' {
					p--
				}
			case c == '?':
				hasQuery = true
				state = stateQuery
			case c == '#':
				hasFragment = true
				state = stateFragment
			case c != eof:
				state = statePath
				if c != '/' {
					p--
				}
			}

		case statePath:
			slash := c == '/' || (special && c == '\\')
			if c == eof || slash || c == '?' || c == '#' {
				segment := string(buffer)
				switch {
				case isDoubleDot(segment):
					if len(path) > 0 && !(scheme == "file" && len(path) == 1 && isNormalizedDriveLetter(path[0])) {
						path = path[:len(path)-1]
					}
					if !slash {
						path = append(path, "")
					}
				case isSingleDot(segment):
					if !slash {
						path = append(path, "")
					}
				default:
					if scheme == "file" && len(path) == 0 && isDriveLetter(buffer) {
						segment = string(buffer[0]) + ":"
					}
					path = append(path, segment)
				}
				buffer = buffer[:0]
				if c == '?' {
					hasQuery = true
					state = stateQuery
				}
				if c == '#' {
					hasFragment = true
					state = stateFragment
				}
			} else {
				var encoded strings.Builder
				percentEncode(&encoded, c, isPathEncode)
				buffer = append(buffer, []rune(encoded.String())...)
			}

		case stateOpaquePath:
			switch {
			case c == '?':
				hasQuery = true
				state = stateQuery
			case c == '#':
				hasFragment = true
				state = stateFragment
			}

		case stateQuery:
			if c == '#' || c == eof {
				for _, cp := range buffer {
					percentEncode(&query, cp, querySet)
				}
				buffer = buffer[:0]
				if c == '#' {
					hasFragment = true
					state = stateFragment
				}
			} else {
				buffer = append(buffer, c)
			}

		case stateFragment:
			if c != eof {
				percentEncode(&fragment, c, isFragmentEncode)
			}
		}
		// A state that steps back over the end reads it once more
		if p >= len(input) {
			break
		}
	}

	u = &URL{Protocol: scheme + ":"}
	u.Username = username.String()
	u.Password = password.String()
	u.Hostname = host
	if port >= 0 {
		u.Port = strconv.Itoa(port)
	}
	if scheme != "http" && scheme != "https" {
		return u, true
	}
	u.Pathname = "/" + strings.Join(path, "/")
	if hasQuery && query.Len() > 0 {
		u.Search = "?" + query.String()
	}
	if hasFragment && fragment.Len() > 0 {
		u.Hash = "#" + fragment.String()
	}
	var href strings.Builder
	href.WriteString(scheme + "://")
	if u.Username != "" || u.Password != "" {
		href.WriteString(u.Username)
		if u.Password != "" {
			href.WriteString(":" + u.Password)
		}
		href.WriteString("@")
	}
	href.WriteString(host)
	if port >= 0 {
		href.WriteString(":" + u.Port)
	}
	href.WriteString(u.Pathname)
	if hasQuery {
		href.WriteString("?" + query.String())
	}
	if hasFragment {
		href.WriteString("#" + fragment.String())
	}
	u.Href = href.String()
	return u, true
}

// Resolve is new URL(ref, u): it reads an address that may be relative to u,
// an http or https URL, such as the Location of a redirect.
func (u *URL) Resolve(ref string) (*URL, bool) {
	ref = strings.TrimFunc(ref, func(r rune) bool { return r >= 0 && r <= 0x20 })
	ref = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(ref)
	isSlash := func(c byte) bool { return c == '/' || c == '\\' }
	slashes := func(s string) int {
		n := 0
		for n < 2 && n < len(s) && isSlash(s[n]) {
			n++
		}
		return n
	}
	if scheme, ok := leadingScheme(ref); ok {
		rest := ref[len(scheme)+1:]
		if strings.ToLower(scheme)+":" != u.Protocol || slashes(rest) == 2 {
			return Parse(ref)
		}
		// "http:picture.png" under an http address is a relative path
		ref = rest
	}
	origin := u.Href[:len(u.Href)-len(u.Hash)]
	origin = strings.TrimSuffix(strings.TrimSuffix(origin, "#"), u.Search)
	origin = strings.TrimSuffix(strings.TrimSuffix(origin, "?"), u.Pathname)
	switch slashes(ref) {
	case 2:
		return Parse(u.Protocol + ref)
	case 1:
		return Parse(origin + ref)
	}
	switch {
	case ref == "" || ref[0] == '#':
		return Parse(origin + u.Pathname + u.Search + ref)
	case ref[0] == '?':
		return Parse(origin + u.Pathname + ref)
	}
	return Parse(origin + u.Pathname[:strings.LastIndexByte(u.Pathname, '/')+1] + ref)
}

// leadingScheme is the scheme an address starts with, without its colon.
func leadingScheme(s string) (string, bool) {
	for i, c := range s {
		switch {
		case c == ':':
			return s[:i], i > 0
		case isASCIIAlpha(c) || i > 0 && (isASCIIDigit(c) || c == '+' || c == '-' || c == '.'):
		default:
			return "", false
		}
	}
	return "", false
}

func lowerASCII(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func isSingleDot(segment string) bool {
	return segment == "." || strings.EqualFold(segment, "%2e")
}

func isDoubleDot(segment string) bool {
	switch strings.ToLower(segment) {
	case "..", ".%2e", "%2e.", "%2e%2e":
		return true
	}
	return false
}

func isNormalizedDriveLetter(segment string) bool {
	return len(segment) == 2 && isASCIIAlpha(rune(segment[0])) && segment[1] == ':'
}

// The percent-encode sets say which characters a part of a URL writes as
// %XX. Each set holds the one before it.

func isC0Encode(c rune) bool { return c < 0x20 || c > 0x7E }

func isFragmentEncode(c rune) bool {
	return isC0Encode(c) || c == ' ' || c == '"' || c == '<' || c == '>' || c == '`'
}

func isQueryEncode(c rune) bool {
	return isC0Encode(c) || c == ' ' || c == '"' || c == '#' || c == '<' || c == '>'
}

func isSpecialQueryEncode(c rune) bool { return isQueryEncode(c) || c == '\'' }

func isPathEncode(c rune) bool {
	return isQueryEncode(c) || c == '?' || c == '`' || c == '{' || c == '}'
}

func isUserinfoEncode(c rune) bool {
	return isPathEncode(c) || c == '/' || c == ':' || c == ';' || c == '=' || c == '@' || (c >= '[' && c <= '^') || c == '|'
}

const upperHex = "0123456789ABCDEF"

// percentEncode writes c, as %XX for each of its UTF-8 bytes when the set
// holds it.
func percentEncode(b *strings.Builder, c rune, inSet func(rune) bool) {
	if !inSet(c) {
		b.WriteRune(c)
		return
	}
	var raw [utf8.UTFMax]byte
	n := utf8.EncodeRune(raw[:], c)
	for _, octet := range raw[:n] {
		b.WriteByte('%')
		b.WriteByte(upperHex[octet>>4])
		b.WriteByte(upperHex[octet&0xF])
	}
}

// Unescape turns every %XX into its byte and leaves a % that is not
// followed by two hex digits as it is.
func Unescape(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isASCIIHex(rune(s[i+1])) && isASCIIHex(rune(s[i+2])) {
			out = append(out, hexNibble(s[i+1])<<4|hexNibble(s[i+2]))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	return out
}

func hexNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

func isForbiddenHost(c rune) bool {
	switch c {
	case 0, '\t', '\n', '\r', ' ', '#', '/', ':', '<', '>', '?', '@', '[', '\\', ']', '^', '|':
		return true
	}
	return false
}

func isForbiddenDomain(c rune) bool {
	return isForbiddenHost(c) || c <= 0x1F || c == '%' || c == 0x7F
}

// Host is a host name as Parse gives it in Hostname: a domain in lower case
// with its "xn--" labels, an IPv4 address in its usual form, an IPv6 address
// in brackets. ok is false for text that is no host.
func Host(name string) (string, bool) { return parseHost(name, false) }

// parseHost reads the host of a URL into its normal form. opaque is true
// for schemes that have no rules for their host.
func parseHost(input string, opaque bool) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return "", false
		}
		address, ok := parseIPv6([]rune(input[1 : len(input)-1]))
		if !ok {
			return "", false
		}
		return "[" + serializeIPv6(address) + "]", true
	}
	if opaque {
		var b strings.Builder
		for _, c := range input {
			if isForbiddenHost(c) {
				return "", false
			}
			percentEncode(&b, c, isC0Encode)
		}
		return b.String(), true
	}
	decoded := Unescape(input)
	if !utf8.Valid(decoded) {
		return "", false
	}
	domain, ok := domainToASCII(string(decoded))
	if !ok {
		return "", false
	}
	for _, c := range domain {
		if isForbiddenDomain(c) {
			return "", false
		}
	}
	if endsInNumber(domain) {
		return parseIPv4(domain)
	}
	return domain, true
}

// domains are the rules the URL standard names for international domain
// names (UTS 46): every label mapped and checked, without the limits of the
// DNS on hyphens, other ASCII characters and length.
var domains = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.Transitional(false),
	idna.StrictDomainName(false), idna.CheckHyphens(false), idna.CheckJoiners(true), idna.VerifyDNSLength(false))

// domainToASCII is the form of a domain that goes on the wire: lower case,
// and labels with letters outside ASCII written as "xn--...". A label that
// turns out empty, such as "xn--" or one of invisible characters, refuses
// the domain.
func domainToASCII(domain string) (string, bool) {
	out, err := domains.ToASCII(domain)
	return out, err == nil && out != "" && emptyLabels(out) == emptyLabels(domain)
}

var fullStops = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".")

func emptyLabels(domain string) int {
	n := 0
	for _, label := range strings.Split(fullStops.Replace(domain), ".") {
		if label == "" {
			n++
		}
	}
	return n
}

// endsInNumber reports whether the last label of a domain is a number, in
// which case the whole domain has to be an IPv4 address.
func endsInNumber(domain string) bool {
	parts := strings.Split(domain, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, ok := parseIPv4Number(last)
	return ok
}

// parseIPv4Number reads one part of an IPv4 address: decimal, octal with
// a leading 0, or hex with a leading 0x.
func parseIPv4Number(part string) (*big.Int, bool) {
	if part == "" {
		return nil, false
	}
	radix := 10
	switch {
	case len(part) >= 2 && (part[:2] == "0x" || part[:2] == "0X"):
		part, radix = part[2:], 16
	case len(part) >= 2 && part[0] == '0':
		part, radix = part[1:], 8
	}
	if part == "" {
		return new(big.Int), true
	}
	for i := 0; i < len(part); i++ {
		c := part[i]
		switch {
		case radix == 10 && c >= '0' && c <= '9':
		case radix == 8 && c >= '0' && c <= '7':
		case radix == 16 && isASCIIHex(rune(c)):
		default:
			return nil, false
		}
	}
	n, ok := new(big.Int).SetString(part, radix)
	return n, ok
}

// parseIPv4 reads an IPv4 address of one to four parts, the last of which
// fills the bytes the others leave ("127.1" is 127.0.0.1).
func parseIPv4(domain string) (string, bool) {
	parts := strings.Split(domain, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return "", false
	}
	numbers := make([]*big.Int, len(parts))
	for i, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok {
			return "", false
		}
		numbers[i] = n
	}
	limit := big.NewInt(255)
	for _, n := range numbers[:len(numbers)-1] {
		if n.Cmp(limit) > 0 {
			return "", false
		}
	}
	last := numbers[len(numbers)-1]
	room := new(big.Int).Exp(big.NewInt(256), big.NewInt(int64(5-len(numbers))), nil)
	if last.Cmp(room) >= 0 {
		return "", false
	}
	address := last.Uint64()
	for i, n := range numbers[:len(numbers)-1] {
		address += n.Uint64() << (8 * uint(3-i))
	}
	return strconv.FormatUint(address>>24, 10) + "." + strconv.FormatUint(address>>16&0xFF, 10) + "." +
		strconv.FormatUint(address>>8&0xFF, 10) + "." + strconv.FormatUint(address&0xFF, 10), true
}

// parseIPv6 reads the text between the brackets of an IPv6 host.
func parseIPv6(input []rune) ([8]uint16, bool) {
	var address [8]uint16
	at := func(i int) rune {
		if i >= len(input) {
			return eof
		}
		return input[i]
	}
	pieceIndex, compress, p := 0, -1, 0
	if at(p) == ':' {
		if at(p+1) != ':' {
			return address, false
		}
		p += 2
		pieceIndex++
		compress = pieceIndex
	}
	for at(p) != eof {
		if pieceIndex == 8 {
			return address, false
		}
		if at(p) == ':' {
			if compress != -1 {
				return address, false
			}
			p++
			pieceIndex++
			compress = pieceIndex
			continue
		}
		value, length := 0, 0
		for length < 4 && isASCIIHex(at(p)) {
			value = value*0x10 + int(hexNibble(byte(at(p))))
			p++
			length++
		}
		if at(p) == '.' {
			if length == 0 {
				return address, false
			}
			p -= length
			if pieceIndex > 6 {
				return address, false
			}
			numbersSeen := 0
			for at(p) != eof {
				piece := -1
				if numbersSeen > 0 {
					if at(p) == '.' && numbersSeen < 4 {
						p++
					} else {
						return address, false
					}
				}
				if !isASCIIDigit(at(p)) {
					return address, false
				}
				for isASCIIDigit(at(p)) {
					number := int(at(p) - '0')
					switch {
					case piece == -1:
						piece = number
					case piece == 0:
						return address, false
					default:
						piece = piece*10 + number
					}
					if piece > 255 {
						return address, false
					}
					p++
				}
				address[pieceIndex] = address[pieceIndex]*0x100 + uint16(piece)
				numbersSeen++
				if numbersSeen == 2 || numbersSeen == 4 {
					pieceIndex++
				}
			}
			if numbersSeen != 4 {
				return address, false
			}
			break
		} else if at(p) == ':' {
			p++
			if at(p) == eof {
				return address, false
			}
		} else if at(p) != eof {
			return address, false
		}
		address[pieceIndex] = uint16(value)
		pieceIndex++
	}
	if compress != -1 {
		swaps := pieceIndex - compress
		pieceIndex = 7
		for pieceIndex != 0 && swaps > 0 {
			address[pieceIndex], address[compress+swaps-1] = address[compress+swaps-1], address[pieceIndex]
			pieceIndex--
			swaps--
		}
	} else if pieceIndex != 8 {
		return address, false
	}
	return address, true
}

// serializeIPv6 writes an address in lower-case hex with its first
// longest run of two or more zero pieces as "::".
func serializeIPv6(address [8]uint16) string {
	compress, longest := -1, 1
	for i := 0; i < 8; {
		if address[i] != 0 {
			i++
			continue
		}
		start := i
		for i < 8 && address[i] == 0 {
			i++
		}
		if i-start > longest {
			compress, longest = start, i-start
		}
	}
	var b strings.Builder
	ignore0 := false
	for i := 0; i < 8; i++ {
		if ignore0 && address[i] == 0 {
			continue
		}
		ignore0 = false
		if compress == i {
			if i == 0 {
				b.WriteString("::")
			} else {
				b.WriteString(":")
			}
			ignore0 = true
			continue
		}
		b.WriteString(strconv.FormatUint(uint64(address[i]), 16))
		if i != 7 {
			b.WriteString(":")
		}
	}
	return b.String()
}
