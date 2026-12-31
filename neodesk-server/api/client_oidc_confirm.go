package api

// The question at the end of a desktop client's single sign-on. The
// identity provider sent the browser back and named the account; the page
// shows which app asked for the sign-in (computer, system, ID and the
// address it asked from), and the app gets its token only after Allow.
//
// The page is the answer of the callback, and its answer goes to the same
// address: GET <callback>?confirm=<secret>&answer=allow. So it works
// wherever the callback does: on the API port, on the client API port, on
// the console's address and on a server without a console, without an
// account that may use the console. The secret is in that one page only,
// works once and ends after a few minutes (auth.AskClientPending). The app
// keeps polling meanwhile, as it does while the person signs in.

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"unicode"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/poweredby"
	"github.com/neodeskapp/neodesk/neodesk-server/console/static"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const (
	clientConfirmParam = "confirm"
	clientAnswerParam  = "answer"
	clientAnswerAllow  = "allow"
	clientAnswerDeny   = "deny"
)

// askClientSignIn shows the person at the browser which app asks to be
// signed in as user, with Allow and Deny. code is the app's poll code.
func (s *Server) askClientSignIn(w http.ResponseWriter, r *http.Request, code string, user *db.User) {
	page := newSignInPage(r)
	pending := s.oidcProvider.PeekClientPending(code)
	if pending == nil {
		log.Printf("[OIDC] client pending missing for state after auth (user=%s)", user.Username)
		s.writeSignInPage(w, page, "ended_title", page.paragraph("ended_text", nil))
		return
	}
	secret, err := s.oidcProvider.AskClientPending(code, user.ID, user.Username, user.Role)
	if err != nil {
		log.Printf("[OIDC] ask about a client sign-in (user=%s): %v", user.Username, err)
		s.oidcProvider.FailClientPending(code)
		s.writeSignInPage(w, page, "ended_title", page.paragraph("ended_text", nil))
		return
	}

	var b strings.Builder
	b.WriteString(page.paragraph("description", map[string]string{"account": user.Username}))
	b.WriteString("<dl>")
	for _, fact := range []struct{ label, value string }{
		{"device_name", page.device(pending)},
		{"device_os", pending.DeviceOS},
		{"device_id", pending.ClientID},
		{"ip", pending.IP},
	} {
		if value := pageValue(fact.value); value != "" {
			b.WriteString("<div><dt>" + page.text(fact.label, nil) + "</dt><dd><bdi>" + html.EscapeString(value) + "</bdi></dd></div>")
		}
	}
	b.WriteString("</dl>")
	b.WriteString(page.paragraph("check", nil))
	// Without an action the form goes to the page's own address, with the
	// fields in place of its query
	b.WriteString(`<form method="get"><input type="hidden" name="` + clientConfirmParam + `" value="` + html.EscapeString(secret) + `">` +
		`<button class="main" name="` + clientAnswerParam + `" value="` + clientAnswerAllow + `">` + page.text("allow", nil) + `</button>` +
		`<button name="` + clientAnswerParam + `" value="` + clientAnswerDeny + `">` + page.text("deny", nil) + `</button></form>`)
	s.writeSignInPage(w, page, "title", b.String())
}

// answerClientSignIn takes the answer of the page askClientSignIn wrote.
// Anything but Allow is Deny, and a question that is unknown, answered or
// too old changes nothing.
func (s *Server) answerClientSignIn(w http.ResponseWriter, r *http.Request) {
	page := newSignInPage(r)
	asked := s.oidcProvider.TakeClientConfirm(r.URL.Query().Get(clientConfirmParam))
	var pending *auth.ClientOIDCPending
	if asked != nil {
		pending = s.oidcProvider.PeekClientPending(asked.Code)
	}
	if pending == nil {
		s.writeSignInPage(w, page, "ended_title", page.paragraph("ended_text", nil))
		return
	}
	details := map[string]string{"method": "oidc_client_callback", "client_id": pending.ClientID, "asked_from": pending.IP}

	if r.URL.Query().Get(clientAnswerParam) != clientAnswerAllow {
		// Keep the entry marked declined so the app's next poll gets the
		// declined text and stops, instead of waiting out its timeout.
		s.oidcProvider.DenyClientPending(asked.Code)
		if s.auditLog != nil {
			details["reason"] = "declined"
			s.auditLog.Log(audit.ActionAuthLoginFailed, s.signInIP(r), asked.Username, details)
		}
		s.writeSignInPage(w, page, "declined_title", page.paragraph("declined_text", nil))
		return
	}

	if !s.oidcProvider.CompleteClientPending(asked.Code, asked.UserID, asked.Username, asked.Role) {
		s.writeSignInPage(w, page, "ended_title", page.paragraph("ended_text", nil))
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLogin, s.signInIP(r), asked.Username, details)
	}
	_ = s.db.UpdateUserLogin(asked.UserID)
	s.writeSignInPage(w, page, "allowed_title", page.paragraph("allowed_text", map[string]string{
		"device": page.device(pending), "account": asked.Username,
	}))
}

// pageValue is a text an app or an account chose, as one line without
// control and direction characters.
func pageValue(v string) string {
	v = strings.Map(func(c rune) rune {
		switch {
		case unicode.IsSpace(c):
			return ' '
		case unicode.IsControl(c), unicode.Is(unicode.Cf, c):
			return -1
		}
		return c
	}, v)
	return strings.Join(strings.Fields(v), " ")
}

// signInPage is the language of a page and its texts: those of the
// console's page for the same question (/authorize-device).
type signInPage struct {
	lang  string
	texts *signInTexts
}

type signInTexts struct {
	Device   map[string]any `json:"device_authorize"`
	Branding struct {
		PoweredBy string `json:"powered_by_neodesk"`
	} `json:"branding"`
}

type pageLanguageKey struct{}

// WithPageLanguage returns ctx naming the language of the console's
// request, for a page the API server answers an in-process call with.
func WithPageLanguage(ctx context.Context, lang string) context.Context {
	return context.WithValue(ctx, pageLanguageKey{}, lang)
}

// newSignInPage picks the language of a page: the one the console names,
// the console's language cookie, what the browser asks for, else English.
func newSignInPage(r *http.Request) signInPage {
	named, _ := r.Context().Value(pageLanguageKey{}).(string)
	lang := i18n.PickLanguage(func(code string) bool { return textsOf(code) != nil }, "", named,
		i18n.CookieLanguage(strings.Join(r.Header.Values("Cookie"), "; ")),
		strings.Join(r.Header.Values("Accept-Language"), ", "), "en")
	return signInPage{lang: lang, texts: textsOf(lang)}
}

// pageTexts keeps the texts of each language that was asked for.
var pageTexts sync.Map

// textsOf reads a page's texts from the language file built into the
// server, nil for a language it has no file for.
func textsOf(lang string) *signInTexts {
	if kept, ok := pageTexts.Load(lang); ok {
		return kept.(*signInTexts)
	}
	if !i18n.ValidCode(lang) {
		return nil
	}
	files, err := static.Files()
	if err != nil {
		return nil
	}
	raw, err := fs.ReadFile(files, "lang/"+lang+".json")
	if err != nil {
		return nil
	}
	var texts signInTexts
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), &texts); err != nil || texts.Device == nil {
		log.Printf("[OIDC] texts of the sign-in page in %s: %v", lang, err)
		return nil
	}
	pageTexts.Store(lang, &texts)
	return &texts
}

// text is a text of the page as HTML, its placeholders filled with values
// that may hold anything.
func (p signInPage) text(key string, values map[string]string) string {
	text, found := "", false
	if p.texts != nil {
		text, found = p.texts.Device[key].(string)
	}
	if !found {
		if en := textsOf("en"); en != nil {
			text, _ = en.Device[key].(string)
		}
	}
	var fill []string
	for name, value := range values {
		fill = append(fill, "{"+name+"}", "<bdi>"+html.EscapeString(pageValue(value))+"</bdi>")
	}
	return strings.NewReplacer(fill...).Replace(html.EscapeString(text))
}

func (p signInPage) paragraph(key string, values map[string]string) string {
	return "<p>" + p.text(key, values) + "</p>"
}

// device is the name of the computer that asks.
func (p signInPage) device(pending *auth.ClientOIDCPending) string {
	if pageValue(pending.DeviceName) != "" {
		return pending.DeviceName
	}
	return html.UnescapeString(p.text("unnamed", nil))
}

// signInPagePolicy lets the page use its own style and the badge's image
// and send its form back here. It loads nothing else and stays out of
// frames.
const signInPagePolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// signInPageStyle is the page's style. The buttons take clicks after a
// second, so a page that opens under a double click isn't answered by it.
const signInPageStyle = `:root{color-scheme:light dark}
body{font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;
min-height:100vh;margin:0;background:#f0f2f5;color:#1a2332}
.wrap{display:flex;flex-direction:column;align-items:center;box-sizing:border-box;width:100%;padding:1rem}
.card{box-sizing:border-box;width:100%;max-width:32rem;padding:2rem;border-radius:12px;background:#fff}
h1{font-size:1.25rem;margin:0 0 .75rem}p{margin:0;line-height:1.5}
dl{margin:1.25rem 0}dl div{display:flex;gap:1rem;padding:.25rem 0}
dt{flex:0 0 7rem;opacity:.75}dd{flex:1;min-width:0;margin:0;font-weight:600;overflow-wrap:anywhere}
bdi{overflow-wrap:anywhere}
form{display:flex;flex-wrap:wrap;gap:.75rem;margin-top:1.5rem}
button{flex:1 1 9rem;padding:.75rem 1.25rem;border:1px solid #8a94a3;border-radius:6px;background:none;color:inherit;font:inherit;font-weight:600;cursor:pointer}
button.main{border-color:#1d4ed8;background:#1d4ed8;color:#fff}
form{animation:ready 1s steps(1) both}
@keyframes ready{from{pointer-events:none}to{pointer-events:auto}}
button:focus-visible{outline:3px solid #1d4ed8;outline-offset:2px}
@media (prefers-color-scheme:dark){body{background:#0f1419;color:#e7ecf3}.card{background:#1a2332}
button.main{border-color:#58a6ff;background:#58a6ff;color:#0d1117}button:focus-visible{outline-color:#58a6ff}}`

// writeSignInPage writes the page with the heading title and body, which
// is HTML already.
func (s *Server) writeSignInPage(w http.ResponseWriter, page signInPage, title, body string) {
	dir, badge := "ltr", ""
	if i18n.RTL(page.lang) {
		dir = "rtl"
	}
	if page.texts != nil {
		badge = page.texts.Branding.PoweredBy
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", signInPagePolicy)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	heading := page.text(title, nil)
	_, _ = w.Write([]byte(`<!DOCTYPE html>
<html lang="` + html.EscapeString(page.lang) + `" dir="` + dir + `"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>` + heading + `</title>
<style>` + signInPageStyle + `</style></head><body><div class="wrap"><main class="card"><h1>` + heading + `</h1>` + body + `</main>` +
		poweredby.HTML(s.poweredBy(), badge, poweredby.Auto) + `</div></body></html>`))
}
