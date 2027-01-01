// Package poweredby holds the "Powered by NeoDesk" badge: the NeoDesk logo
// with "Powered by" set into the corner above "neo". A server in custom
// branding mode shows it below every mail and on every page a customer
// sees; whether it is shown is the branding service's answer
// (branding.Service.PoweredBy), never the caller's.
//
// The artwork in art/ is built by the brand's make_logo.py from the
// Funnel Display font, with both texts as outlines, and is used as it is:
// its own colours, never the hoster's accent, the light file on light
// backgrounds and the dark file on dark ones, no pill, card or border
// around it. Its smallest size is 48 pixels high, with clear space of at
// least the circle's radius around it (BRAND.md).
package poweredby

import (
	_ "embed"
)

// URL is where the badge links to.
const URL = "https://neode.sk"

// Label is the English text of the badge, which the image shows and which
// stands for it where no translation is at hand.
const Label = "Powered by NeoDesk"

// LabelKey is the language key of Label in the console's language files:
// the image's alternative text and the words of the text form.
const LabelKey = "branding.powered_by_neodesk"

// The size of the badge at its smallest: 48 pixels high, in the
// proportions of its viewBox (136.4 by 34.8).
const (
	Height = 48
	Width  = 188
)

// ClearSpace is the space to keep free around the badge at its smallest
// size, in pixels: the radius of the mark's circle.
const ClearSpace = 18

// The badge as SVG, for light and for dark backgrounds.
var (
	//go:embed art/powered-by-on-light.svg
	LightSVG []byte
	//go:embed art/powered-by-on-dark.svg
	DarkSVG []byte
)

// The badge as PNG at twice its smallest size (376 by 96), for mails:
// mail clients do not show SVG.
var (
	//go:embed art/powered-by-on-light-96h.png
	LightPNG []byte
	//go:embed art/powered-by-on-dark-96h.png
	DarkPNG []byte
)

// Text is the badge where an image cannot go, such as the text part of a
// mail: one line, label being the words in the reader's language ("" for
// English).
func Text(label string) string {
	return labelOr(label) + ", " + URL
}
