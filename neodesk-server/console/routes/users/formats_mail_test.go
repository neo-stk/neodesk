package users_test

import (
	"context"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/mail"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/users"
)

// The account mails write dates and times in the reader's Formats and
// Clock (account profile), not in the language's default region: en-US on
// a 12-hour clock reads "Dec 3, 2026, 9:05 AM UTC" where English with no
// setting reads "3 Dec 2026, 09:05 UTC", and a long date "December 3, 2026"
// where it reads "3 December 2026".
var (
	usDateTime = regexp.MustCompile(`[A-Z][a-z]{2} \d{1,2}, \d{4}, \d{1,2}:\d{2}\x{202f}[AP]M UTC`)
	usLongDate = regexp.MustCompile(`(January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4}`)
)

func mailText(m mail.Outgoing) string {
	if m.Text == nil {
		return m.Subject
	}
	return m.Subject + "\n" + *m.Text
}

func TestAccountMailsFollowTheReadersFormats(t *testing.T) {
	w, box := mailWorld(t, true)
	admin := w.As("admin")
	setUS := func(id string) {
		t.Helper()
		expect(t, "formats of "+id, admin.Do("PUT", "/api/users/"+id+"/profile", `{"formats":"en-US","clock":"12h","time_zone":"UTC"}`), 200, "")
	}
	want := func(what string, got []mail.Outgoing, rx *regexp.Regexp) {
		t.Helper()
		if len(got) == 0 {
			t.Errorf("%s: no mail", what)
			return
		}
		if text := mailText(got[len(got)-1]); !rx.MatchString(text) {
			t.Errorf("%s is not in the reader's formats (%s):\n%s", what, rx, text)
		}
	}

	// Security notice: a sign-in from a new browser
	kim := makeAccount(t, w, admin, "kim", "kim@example.test")
	setUS(kim)
	login := `{"username":"kim","password":"Old-Pass-123!"}`
	expect(t, "first browser", w.SignedOut().Do("POST", "/api/auth/login", login), 200, "")
	expect(t, "other browser", w.SignedOut().Do("POST", "/api/auth/login", login, "User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:140.0) Gecko/20100101 Firefox/140.0"), 200, "")
	want("the sign-in notice", mailsTo(box, "kim@example.test", 2*time.Second), usDateTime)

	// Password links: the person's own reset and the admin's link
	pat := makeAccount(t, w, admin, "pat", "pat@example.test")
	setUS(pat)
	expect(t, "forgot password", w.SignedOut().Do("POST", "/api/auth/password-reset/request", `{"login":"pat"}`), 200, "")
	want("the reset link the person asked for", mailsTo(box, "pat@example.test", 2*time.Second), usDateTime)
	expect(t, "admin's link", admin.Do("POST", "/api/users/"+pat+"/password-reset-link", "{}"), 200, "")
	want("the reset link an admin sent", mailsTo(box, "pat@example.test", 2*time.Second), usDateTime)

	// Email change: the confirmation link to the new address
	viewerID := routetest.RoleIDs["viewer"]
	setUS(strconv.FormatInt(viewerID, 10))
	setColumn(t, w, viewerID, "email", "old@example.test")
	setPassword(t, w, viewerID)
	expect(t, "email change", w.As("viewer").Do("POST", "/api/users/me/email", `{"email":"mine@example.test","password":"`+myPassword+`"}`), 200, "")
	want("the email change link", mailsTo(box, "mine@example.test", 2*time.Second), usDateTime)

	// End date: the notice to the admins who may change the account
	adminID := routetest.RoleIDs["admin"]
	setUS(strconv.FormatInt(adminID, 10))
	setColumn(t, w, adminID, "email", "admin@example.test")
	end := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	expect(t, "end date", admin.Do("PATCH", "/api/users/5", `{"expires_at":"`+end.Format(time.RFC3339)+`"}`), 200, "")
	ctx := context.Background()
	if err := users.Sweep(ctx, w.Server.Deps(), end.Add(-6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	want("the end date notice", box.mailTo("admin@example.test"), usLongDate)
}

// The inactivity notice gives the day the account will be disabled in
// the reader's Formats.
func TestInactivityNoticeFollowsTheReadersFormats(t *testing.T) {
	w, box := mailWorld(t, true)
	ctx := context.Background()
	now := time.Now().UTC()
	ids := routetest.RoleIDs
	for _, role := range []string{"admin", "super_admin", "viewer", "operator", "guest_issuer", "pro"} {
		setLastLogin(t, w, ids[role], now.Add(-60*24*time.Hour))
	}
	setColumn(t, w, ids["viewer"], "email", "viewer@example.test")
	expect(t, "formats", w.As("admin").Do("PUT", "/api/users/"+strconv.FormatInt(ids["viewer"], 10)+"/profile", `{"formats":"en-US","clock":"12h","time_zone":"UTC"}`), 200, "")
	setInactiveDays(t, w, "30")
	if err := users.Sweep(ctx, w.Server.Deps(), now); err != nil {
		t.Fatal(err)
	}
	got := box.mailTo("viewer@example.test")
	if len(got) != 1 || !usLongDate.MatchString(mailText(got[0])) {
		t.Errorf("the inactivity notice is not in the reader's formats: %d mails\n%v", len(got), func() string {
			if len(got) == 0 {
				return ""
			}
			return mailText(got[0])
		}())
	}
}
