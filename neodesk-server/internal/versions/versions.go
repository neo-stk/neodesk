// Package versions orders release versions.
package versions

import "strings"

// Compare orders two versions X.Y.Z[-suffix] as semantic versioning does:
// the dotted parts before the first "-" one by one (numbers by value, a
// missing part as 0), then a version without a suffix after "-" above one
// with it, then the suffixes' dotted parts. It returns -1, 0 or 1.
func Compare(a, b string) int {
	coreA, preA, hasPreA := strings.Cut(a, "-")
	coreB, preB, hasPreB := strings.Cut(b, "-")
	partsA, partsB := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := 0; i < max(len(partsA), len(partsB)); i++ {
		x, y := "0", "0"
		if i < len(partsA) {
			x = partsA[i]
		}
		if i < len(partsB) {
			y = partsB[i]
		}
		if c := comparePart(x, y); c != 0 {
			return c
		}
	}
	switch {
	case hasPreA != hasPreB:
		if hasPreA {
			return -1
		}
		return 1
	case !hasPreA:
		return 0
	}
	partsA, partsB = strings.Split(preA, "."), strings.Split(preB, ".")
	for i := 0; i < min(len(partsA), len(partsB)); i++ {
		if c := comparePart(partsA[i], partsB[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(partsA) < len(partsB):
		return -1
	case len(partsA) > len(partsB):
		return 1
	}
	return 0
}

// comparePart orders two version parts: numbers by value and below
// text, text by its bytes.
func comparePart(x, y string) int {
	numX, numY := isDigits(x), isDigits(y)
	switch {
	case numX && numY:
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			if len(x) < len(y) {
				return -1
			}
			return 1
		}
	case numX:
		return -1
	case numY:
		return 1
	}
	return strings.Compare(x, y)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
