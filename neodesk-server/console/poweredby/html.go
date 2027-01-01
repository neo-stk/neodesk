package poweredby

import (
	"encoding/base64"
	"html"
	"strconv"
	"sync/atomic"
)

// The badge for the pages the server writes itself (the unsubscribe page,
// the result page of NeoDesk Desktop's sign-in, the "use HTTPS" page, the
// page of a redirect). Every such page calls one of the two functions
// here; none builds the badge itself.

// Scheme says which background a page has, so the badge is the file that
// reads on it.
type Scheme int

const (
	// Auto is a page that follows the reader's colour scheme.
	Auto Scheme = iota
	// Light is a page that is always light.
	Light
	// Dark is a page that is always dark.
	Dark
)

// decide is the server's answer to "is the badge shown", registered by the
// console.
var decide atomic.Pointer[func() bool]

// Decide registers the server's answer: the console registers its
// branding service's PoweredBy at start. The pages that have no branding
// service at hand ask it through Shown. A nil f takes the answer away.
func Decide(f func() bool) {
	if f == nil {
		decide.Store(nil)
		return
	}
	decide.Store(&f)
}

// Shown is the registered answer. known is false when no console
// registered one, which is a server without a console.
func Shown() (shown, known bool) {
	f := decide.Load()
	if f == nil {
		return false, false
	}
	return (*f)(), true
}

// The badge as a data address, for light and for dark backgrounds.
var (
	lightData = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(LightSVG)
	darkData  = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(DarkSVG)
)

func labelOr(label string) string {
	if label == "" {
		return Label
	}
	return label
}

// HTML is the badge as an image for a page the server writes: a link to
// URL around the file for the page's background, 48 pixels high, with the
// clear space the brand asks for above and below, and nothing drawn around
// it. label is "Powered by NeoDesk" in the page's language ("" for
// English), the image's alternative text. The images are data addresses,
// so the page loads nothing; its policy must allow them (img-src data:).
//
// It is "" when shown is false: the caller passes the server's answer.
func HTML(shown bool, label string, scheme Scheme) string {
	if !shown {
		return ""
	}
	alt := html.EscapeString(labelOr(label))
	size := ` width="` + strconv.Itoa(Width) + `" height="` + strconv.Itoa(Height) + `" style="display: block; width: ` + strconv.Itoa(Width) + `px; height: ` + strconv.Itoa(Height) + `px; border: 0;"`
	var image string
	switch scheme {
	case Light:
		image = `<img src="` + lightData + `" alt="` + alt + `"` + size + `>`
	case Dark:
		image = `<img src="` + darkData + `" alt="` + alt + `"` + size + `>`
	default:
		image = `<picture><source srcset="` + darkData + `" media="(prefers-color-scheme: dark)"><img src="` + lightData + `" alt="` + alt + `"` + size + `></picture>`
	}
	return `<footer class="nd-powered-by" style="margin: 0; padding: ` + strconv.Itoa(ClearSpace+6) + `px 0;"><a href="` + URL + `" target="_blank" rel="noopener noreferrer" style="display: inline-block; text-decoration: none;">` + image + `</a></footer>`
}

// TextHTML is the badge for a page that can show no image (its policy
// allows none): the one line of the text form, as a link. It is "" when
// shown is false.
func TextHTML(shown bool, label string) string {
	if !shown {
		return ""
	}
	return `<p class="nd-powered-by"><a href="` + URL + `" rel="noopener noreferrer">` + html.EscapeString(labelOr(label)) + `</a>, ` + URL + `</p>`
}
