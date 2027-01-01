package kit

import (
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/session/cookie"
)

// Cookie is req.cookies[name] for a cookie that holds text: the first
// cookie of that name in the Cookie header, without quotes around the
// value and with percent escapes decoded when they decode. ok is false when
// there is no such cookie.
func Cookie(r *http.Request, name string) (value string, ok bool) {
	return cookie.Get(r, name)
}

// CookieOptions are the attributes of a cookie the console sets, with
// the names res.cookie took.
type CookieOptions struct {
	// MaxAge is the cookie's lifetime; zero makes a cookie that lasts
	// until the browser closes. It sets both Max-Age and Expires.
	MaxAge time.Duration
	// Path is "/" when empty.
	Path     string
	HTTPOnly bool
	Secure   bool
	// SameSite is "lax", "strict" or "none"; empty leaves it out.
	SameSite string
	// Now is the time Expires is counted from; the zero value means
	// time.Now().
	Now time.Time
}

// SetCookie adds a Set-Cookie header the way res.cookie(name, value,
// options) wrote it: the value percent-encoded and the attributes in the
// order Max-Age, Path, Expires, HttpOnly, Secure, SameSite.
func SetCookie(w http.ResponseWriter, name, value string, o CookieOptions) {
	a := cookie.Attributes{MaxAge: o.MaxAge, Path: o.Path, HTTPOnly: o.HTTPOnly, Secure: o.Secure, SameSite: o.SameSite}
	if a.Path == "" {
		a.Path = "/"
	}
	if o.MaxAge != 0 {
		now := o.Now
		if now.IsZero() {
			now = time.Now()
		}
		a.Expires = now.Add(o.MaxAge)
	}
	cookie.Set(w, name, value, a)
}
