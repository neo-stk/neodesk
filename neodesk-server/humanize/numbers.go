package humanize

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Number is v with at most maxFraction fraction digits, rounded half away
// from zero, Intl {maximumFractionDigits}: "1,234.5" (en), "1.234,5" (de).
// NaN and infinities give "".
func (r Reader) Number(v float64, maxFraction int) string {
	dec, neg, ok := floatDecimal(v)
	if !ok {
		return ""
	}
	return r.loc.formatDecimal(&r.loc.decimal, dec, neg, 0, maxFraction, numberSymbols{})
}

// Int is n with the locale's digit grouping: "12,345".
func (r Reader) Int(n int64) string {
	dec, neg := intDecimal(n)
	return r.loc.formatDecimal(&r.loc.decimal, dec, neg, 0, 0, numberSymbols{})
}

// Percent is a value of 0 to 100 as a percentage with at most
// maxFraction fraction digits, Intl style percent: "62%" (en), "62 %"
// (de).
func (r Reader) Percent(v float64, maxFraction int) string {
	dec, neg, ok := floatDecimal(v)
	if !ok {
		return ""
	}
	return r.loc.formatDecimal(&r.loc.percent, dec, neg, 0, maxFraction, numberSymbols{})
}

// Money is an amount in minor units of currency (an ISO 4217 code) that
// has minorDigits digits after the point (EUR 2, JPY 0, BHD 3), Intl
// style currency in the reader's Formats: "€1,234.50" (en-GB),
// "1.234,50 €" (de-DE). The amount is never a float.
func (r Reader) Money(minor int64, currency string, minorDigits int) string {
	d := r.loc
	code := strings.ToUpper(currency)
	digits, neg := intDecimal(minor)
	for len(digits) <= minorDigits {
		digits = "0" + digits
	}
	if minorDigits > 0 {
		digits = digits[:len(digits)-minorDigits] + "." + digits[len(digits)-minorDigits:]
	}
	symbol := code
	if s, ok := d.Symbols[code]; ok {
		symbol = s
	}
	sym := numberSymbols{currency: symbol, decimal: d.Number.CurrencyDecimal, group: d.Number.CurrencyGroup}
	pattern := &d.money
	if f, ok := d.CurrencyFormats[code]; ok {
		p, err := parseNumberPattern(f.Pattern)
		if err == nil {
			pattern = &p
			sym.decimal, sym.group = f.Decimal, f.Group
		}
	}
	return d.formatDecimal(pattern, digits, neg, minorDigits, minorDigits, sym)
}

// numberSymbols overrides the locale's symbols for one call.
type numberSymbols struct {
	currency string
	decimal  string
	group    string
}

// floatDecimal is v as its shortest decimal digits ("1234.5"), the way
// Intl reads a JavaScript number.
func floatDecimal(v float64) (digits string, neg, ok bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "", false, false
	}
	neg = math.Signbit(v)
	return strconv.FormatFloat(math.Abs(v), 'f', -1, 64), neg, true
}

func intDecimal(n int64) (digits string, neg bool) {
	if n < 0 {
		return strings.TrimPrefix(strconv.FormatInt(n, 10), "-"), true
	}
	return strconv.FormatInt(n, 10), false
}

// roundDecimal rounds a non-negative decimal string to maxFraction
// fraction digits, half away from zero (ICU's halfExpand), and pads or
// trims the fraction to at least minFraction digits.
func roundDecimal(dec string, minFraction, maxFraction int) (intPart, frac string) {
	intPart, frac, _ = strings.Cut(dec, ".")
	if len(frac) > maxFraction {
		up := frac[maxFraction] >= '5'
		frac = frac[:maxFraction]
		if up {
			digits := []byte(intPart + frac)
			i := len(digits) - 1
			for ; i >= 0; i-- {
				if digits[i] == '9' {
					digits[i] = '0'
					continue
				}
				digits[i]++
				break
			}
			s := string(digits)
			if i < 0 {
				s = "1" + s
			}
			intPart, frac = s[:len(s)-maxFraction], s[len(s)-maxFraction:]
		}
	}
	frac = strings.TrimRight(frac, "0")
	for len(frac) < minFraction {
		frac += "0"
	}
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	return intPart, frac
}

// numberPattern is a parsed CLDR number pattern such as "#,##0.00 ¤" or
// "¤#,##0.00;(¤#,##0.00)".
type numberPattern struct {
	prefix, suffix       string
	negPrefix, negSuffix string
	hasNegative          bool
	primary, secondary   int // grouping sizes, 0 for none
	minInt               int
}

func parseNumberPattern(p string) (numberPattern, error) {
	var np numberPattern
	pos, neg, hasNeg := splitPattern(p)
	prefix, body, suffix, err := splitAffixes(pos)
	if err != nil {
		return np, fmt.Errorf("number pattern %q: %w", p, err)
	}
	np.prefix, np.suffix = prefix, suffix
	if hasNeg {
		np.hasNegative = true
		if np.negPrefix, _, np.negSuffix, err = splitAffixes(neg); err != nil {
			return np, fmt.Errorf("number pattern %q: %w", p, err)
		}
	}
	intPart, _, _ := strings.Cut(body, ".")
	groups := strings.Split(intPart, ",")
	if len(groups) >= 2 {
		np.primary = len(groups[len(groups)-1])
		np.secondary = np.primary
	}
	if len(groups) >= 3 {
		np.secondary = len(groups[len(groups)-2])
	}
	np.minInt = strings.Count(intPart, "0")
	return np, nil
}

// splitPattern splits a pattern at its ";" outside quotes.
func splitPattern(p string) (pos, neg string, hasNeg bool) {
	quoted := false
	for i, c := range p {
		switch {
		case c == '\'':
			quoted = !quoted
		case c == ';' && !quoted:
			return p[:i], p[i+1:], true
		}
	}
	return p, "", false
}

// splitAffixes splits a subpattern into prefix, number body and suffix.
func splitAffixes(p string) (prefix, body, suffix string, err error) {
	start, end := -1, -1
	quoted := false
	for i, c := range p {
		if c == '\'' {
			quoted = !quoted
			continue
		}
		if !quoted && strings.ContainsRune("#0,.123456789@", c) {
			if start < 0 {
				start = i
			}
			end = i + 1
		}
	}
	if start < 0 {
		return "", "", "", fmt.Errorf("no number in it")
	}
	return p[:start], p[start:end], p[end:], nil
}

// formatDecimal writes a non-negative decimal string through a pattern.
func (d *localeData) formatDecimal(p *numberPattern, dec string, neg bool, minFraction, maxFraction int, sym numberSymbols) string {
	intPart, frac := roundDecimal(dec, minFraction, maxFraction)
	for len(intPart) < p.minInt {
		intPart = "0" + intPart
	}
	decimal, group := d.Number.Decimal, d.Number.Group
	if sym.decimal != "" {
		decimal = sym.decimal
	}
	if sym.group != "" {
		group = sym.group
	}
	var num strings.Builder
	if p.primary > 0 && len(intPart) >= p.primary+max(d.Number.MinGrouping, 1) {
		head := intPart[:len(intPart)-p.primary]
		var parts []string
		for len(head) > p.secondary {
			parts = append([]string{head[len(head)-p.secondary:]}, parts...)
			head = head[:len(head)-p.secondary]
		}
		parts = append([]string{head}, parts...)
		parts = append(parts, intPart[len(intPart)-p.primary:])
		for i, part := range parts {
			if i > 0 {
				num.WriteString(group)
			}
			num.WriteString(d.localDigits(part))
		}
	} else {
		num.WriteString(d.localDigits(intPart))
	}
	if frac != "" {
		num.WriteString(decimal)
		num.WriteString(d.localDigits(frac))
	}
	number := num.String()

	rawPrefix, rawSuffix := p.prefix, p.suffix
	if neg && p.hasNegative {
		rawPrefix, rawSuffix = p.negPrefix, p.negSuffix
	}
	prefix, suffix := d.affix(rawPrefix, sym.currency), d.affix(rawSuffix, sym.currency)
	// Currency spacing: a symbol that ends (or starts) in a letter gets a
	// no-break space between it and the digits ("CHF 12.00").
	if sym.currency != "" {
		if strings.HasSuffix(rawPrefix, "¤") && spaced(lastRune(sym.currency)) {
			prefix += " "
		}
		if strings.HasPrefix(rawSuffix, "¤") && spaced(firstRune(sym.currency)) {
			suffix = " " + suffix
		}
	}
	if neg && !p.hasNegative {
		prefix = d.Number.Minus + prefix
	}
	return prefix + number + suffix
}

// affix fills a pattern prefix or suffix: ¤ is the currency symbol, % the
// percent sign, - the minus sign, quoted text is literal.
func (d *localeData) affix(s, currency string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	quoted := false
	for _, c := range s {
		switch {
		case c == '\'':
			quoted = !quoted
		case quoted:
			b.WriteRune(c)
		case c == '¤':
			b.WriteString(currency)
		case c == '%':
			b.WriteString(d.Number.PercentSign)
		case c == '-':
			b.WriteString(d.Number.Minus)
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// spaced reports whether a currency symbol's rune next to the digits asks
// for a space: anything but a symbol or a space ([[:^S:]&[:^Z:]]).
func spaced(r rune) bool {
	return !unicode.IsSymbol(r) && !unicode.In(r, unicode.Z)
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}
