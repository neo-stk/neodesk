package dashboards

import (
	"math"
	"strconv"
	"testing"
)

// luminance is the relative luminance of "#rrggbb" (WCAG).
func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	sum := 0.0
	for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
		n, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatalf("%s: %v", hex, err)
		}
		c := float64(n) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		sum += weight * c
	}
	return sum
}

// Every chart colour has 3:1 against the panels of both themes, white and
// OpenSearch's #1d1e24, also the ones only a chart with many series uses.
// The browser check sees those only when the samples fill the series.
func TestChartColorsAreReadableInBothThemes(t *testing.T) {
	check := func(where, hex string) {
		t.Helper()
		for theme, panel := range map[string]string{"light": "#ffffff", "dark": "#1d1e24"} {
			a, b := luminance(t, hex), luminance(t, panel)
			if ratio := (max(a, b) + 0.05) / (min(a, b) + 0.05); ratio < 3 {
				t.Errorf("%s: %s has %.2f:1 in the %s theme", where, hex, ratio, theme)
			}
		}
	}
	for i, hex := range chartPalette {
		check("palette "+strconv.Itoa(i), hex)
	}
	for _, b := range boards() {
		for _, p := range b.panels {
			for label, hex := range p.colors {
				check(p.id+" "+label, hex)
			}
		}
	}
}
