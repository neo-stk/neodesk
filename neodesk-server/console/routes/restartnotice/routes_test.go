package restartnotice_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

const device = "123456789"

type outbox struct{ sent chan mail.Outgoing }

func (o *outbox) Send(_ context.Context, _ mail.Settings, m mail.Outgoing) error {
	o.sent <- m
	return nil
}

func (o *outbox) Verify(context.Context, mail.Settings) error { return nil }

type options struct {
	// restricted gives the accounts below the admins no device
	// (DEVICE_SCOPE_DEFAULT=restricted).
	restricted bool
	// noMail leaves the console without a mail server.
	noMail bool
	roles  routetest.Overrides
}

// newWorld is a console with the real language files whose API server
// knows one device, with a mail server unless o.noMail.
func newWorld(t *testing.T, o options) (*routetest.World, *outbox) {
	t.Helper()
	api := routetest.NewAPI().On("GET /api/peers/"+device, 200, `{"id":"`+device+`","hostname":"Reception PC","status":"online"}`)
	lang, err := filepath.Abs(filepath.Join("..", "..", "static", "files", "lang"))
	if err != nil {
		t.Fatal(err)
	}
	opts := routetest.Options{API: api, Config: func(cfg *config.Config) {
		cfg.LangDir = lang
		if o.restricted {
			cfg.DeviceScopeDefault = "restricted"
		}
	}}
	if o.roles != nil {
		opts.Roles = o.roles
	}
	w := routetest.New(t, opts)
	box := &outbox{sent: make(chan mail.Outgoing, 4)}
	if !o.noMail {
		w.Server.Deps().Mail = mail.New(mail.Options{DB: w.DB, Transport: box, Getenv: func(string) string { return "" }})
		if _, err := w.DB.Exec(context.Background(), `INSERT INTO settings (key, value) VALUES ('smtp_config', '{"host":"smtp.example.test","port":25,"from":"desk@example.test"}')`); err != nil {
			t.Fatal(err)
		}
	}
	return w, box
}

func setEmail(t *testing.T, w *routetest.World, role, email string) {
	t.Helper()
	if _, err := w.DB.Exec(context.Background(), `UPDATE users SET email = ? WHERE id = ?`, email, routetest.RoleIDs[role]); err != nil {
		t.Fatal(err)
	}
}

// token is an access token of the role's account, as a desktop app gets
// from POST /api/login.
func token(t *testing.T, w *routetest.World, role string) string {
	t.Helper()
	tok, err := w.Server.Deps().Authn.IssueAccessToken(context.Background(), routetest.RoleIDs[role], "client", "uuid", routetest.ClientIP)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type answer struct {
	Success bool   `json:"success"`
	Mail    bool   `json:"mail"`
	Reason  string `json:"reason"`
	At      string `json:"at"`
	Error   string `json:"error"`
}

func read(t *testing.T, res routetest.Answer) answer {
	t.Helper()
	var a answer
	if err := json.Unmarshal([]byte(res.Body), &a); err != nil {
		t.Fatalf("%d %s: %v", res.Status, res.Body, err)
	}
	return a
}

type bellItem struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Hostname    string `json:"hostname"`
	DeviceID    string `json:"device_id"`
	Link        string `json:"link"`
	Read        bool   `json:"read"`
	RestartedAt string `json:"restarted_at"`
}

// bell is what GET /api/nd/notifications lists for the browser.
func bell(t *testing.T, a *routetest.Agent) (items []bellItem, unread int) {
	t.Helper()
	res := a.Do(http.MethodGet, "/api/nd/notifications", "")
	var list struct {
		Items  []bellItem `json:"items"`
		Unread int        `json:"unread_count"`
	}
	if err := json.Unmarshal([]byte(res.Body), &list); err != nil || res.Status != http.StatusOK {
		t.Fatalf("notifications: %d %s", res.Status, res.Body)
	}
	return list.Items, list.Unread
}

// comesBack is the signal server seeing the device go offline and
// register again.
func comesBack(w *routetest.World) {
	notices := w.Server.Deps().RestartNotices
	notices.Offline(context.Background(), device)
	notices.Online(context.Background(), device)
}

// The viewer asks with its session; when the device is back the account
// has an unread entry in its bell that opens the device, and the mail it
// asked for.
func TestTheViewerAsksAndHearsBack(t *testing.T) {
	w, box := newWorld(t, options{})
	setEmail(t, w, "operator", "olga@example.com")
	op := w.As("operator")

	res := op.Do(http.MethodPost, "/api/devices/"+device+"/restart-notice", `{"mail":true}`)
	a := read(t, res)
	if res.Status != http.StatusOK || !a.Success || !a.Mail || a.Reason != "" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", a.At); err != nil {
		t.Errorf("at %q: %v", a.At, err)
	}
	if items, _ := bell(t, op); len(items) != 0 {
		t.Fatalf("an entry before the device was back: %+v", items)
	}

	comesBack(w)
	items, unread := bell(t, op)
	if len(items) != 1 || unread != 1 {
		t.Fatalf("%d entries, %d unread: %+v", len(items), unread, items)
	}
	it := items[0]
	if it.Kind != "restart_back" || it.DeviceID != device || it.Title != "Reception PC" || it.Hostname != "Reception PC" ||
		it.Link != "/devices?open="+device || it.Read || it.RestartedAt != a.At {
		t.Errorf("entry %+v, asked at %s", it, a.At)
	}
	select {
	case m := <-box.sent:
		if len(m.To) != 1 || m.To[0] != "olga@example.com" || m.Subject != "Reception PC is back online" {
			t.Errorf("mail to %v, subject %q", m.To, m.Subject)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no mail")
	}

	// Another account's bell stays empty, and reading all marks it read
	if items, _ := bell(t, w.As("admin")); len(items) != 0 {
		t.Errorf("another account sees it: %+v", items)
	}
	if res := op.Do(http.MethodPost, "/api/nd/notifications/read-all", ""); res.Status != http.StatusOK {
		t.Fatalf("read all: %d %s", res.Status, res.Body)
	}
	if items, unread := bell(t, op); len(items) != 1 || !items[0].Read || unread != 0 {
		t.Errorf("after reading all: %d unread, %+v", unread, items)
	}
}

// The answer says why no mail will come; the bell's entry comes anyway.
func TestTheViewerHearsWhyNoMailComes(t *testing.T) {
	w, box := newWorld(t, options{})
	op := w.As("operator")
	res := op.Do(http.MethodPost, "/api/devices/"+device+"/restart-notice", `{"mail":true}`)
	if a := read(t, res); res.Status != http.StatusOK || a.Mail || a.Reason != "no_address" {
		t.Errorf("without an address: %d %s", res.Status, res.Body)
	}
	res = op.Do(http.MethodPost, "/api/devices/"+device+"/restart-notice", `{}`)
	if a := read(t, res); res.Status != http.StatusOK || a.Mail || a.Reason != "" {
		t.Errorf("without asking for one: %d %s", res.Status, res.Body)
	}
	comesBack(w)
	if items, _ := bell(t, op); len(items) != 1 {
		t.Errorf("%d entries", len(items))
	}
	select {
	case m := <-box.sent:
		t.Errorf("a mail to %v", m.To)
	case <-time.After(200 * time.Millisecond):
	}

	w, _ = newWorld(t, options{noMail: true})
	setEmail(t, w, "operator", "olga@example.com")
	res = w.As("operator").Do(http.MethodPost, "/api/devices/"+device+"/restart-notice", `{"mail":true}`)
	if a := read(t, res); res.Status != http.StatusOK || a.Mail || a.Reason != "mail_off" {
		t.Errorf("a console without mail: %d %s", res.Status, res.Body)
	}
}

// The viewer's route needs a session, Connect to devices, the device in
// the account's scope and a device there is.
func TestWhoMayAskFromTheViewer(t *testing.T) {
	w, _ := newWorld(t, options{})
	path := "/api/devices/" + device + "/restart-notice"
	if res := w.SignedOut().Do(http.MethodPost, path, `{}`); res.Status != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", res.Status, res.Body)
	}
	if res := w.As("operator").Do(http.MethodPost, path, `{}`); res.Status != http.StatusOK {
		t.Errorf("an operator: %d %s", res.Status, res.Body)
	}
	noConnect, _ := newWorld(t, options{roles: routetest.Overrides{"operator": {"device.connect": false}}})
	if res := noConnect.As("operator").Do(http.MethodPost, path, `{}`); res.Status != http.StatusForbidden {
		t.Errorf("an operator without Connect to devices: %d %s", res.Status, res.Body)
	}
	for _, id := range []string{"000000000", "rt_target1"} {
		if res := w.As("admin").Do(http.MethodPost, "/api/devices/"+id+"/restart-notice", `{}`); res.Status != http.StatusNotFound {
			t.Errorf("%s: %d %s", id, res.Status, res.Body)
		}
	}

	w, _ = newWorld(t, options{restricted: true})
	if res := w.As("operator").Do(http.MethodPost, path, `{}`); res.Status != http.StatusForbidden {
		t.Errorf("a device outside the account's scope: %d %s", res.Status, res.Body)
	}
	if res := w.As("admin").Do(http.MethodPost, path, `{}`); res.Status != http.StatusOK {
		t.Errorf("an admin: %d %s", res.Status, res.Body)
	}
	comesBack(w)
	if items, _ := bell(t, w.As("operator")); len(items) != 0 {
		t.Errorf("the refused account has an entry: %+v", items)
	}
}

// NeoDesk Desktop asks with its account's token, no session and no CSRF
// token.
func TestDesktopAsksWithItsToken(t *testing.T) {
	w, box := newWorld(t, options{})
	setEmail(t, w, "operator", "olga@example.com")
	auth := "Bearer " + token(t, w, "operator")
	desktop := w.SignedOut()

	res := desktop.Do(http.MethodPost, "/api/restart-notice", `{"id":"`+device+`","mail":true}`, "Authorization", auth, "X-CSRF-Token", "")
	if res.Status != http.StatusOK || strings.TrimSpace(res.Body) != `{"mail":true}` {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	comesBack(w)
	select {
	case m := <-box.sent:
		if len(m.To) != 1 || m.To[0] != "olga@example.com" {
			t.Errorf("mail to %v", m.To)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no mail")
	}
	// The account's bell in the web console has it too
	if items, _ := bell(t, w.As("operator")); len(items) != 1 || items[0].DeviceID != device {
		t.Errorf("bell: %+v", items)
	}
}

func TestWhoMayAskFromDesktop(t *testing.T) {
	w, _ := newWorld(t, options{})
	desktop := w.SignedOut()
	post := func(body string, header ...string) routetest.Answer {
		return desktop.Do(http.MethodPost, "/api/restart-notice", body, header...)
	}
	good := `{"id":"` + device + `","mail":true}`
	operator := "Bearer " + token(t, w, "operator")

	if res := post(good); res.Status != http.StatusUnauthorized || read(t, res).Error != "Authorization required" {
		t.Errorf("no token: %d %s", res.Status, res.Body)
	}
	if res := post(good, "Authorization", "Bearer "+strings.Repeat("a", 64)); res.Status != http.StatusUnauthorized {
		t.Errorf("an unknown token: %d %s", res.Status, res.Body)
	}
	// A browser session is no token
	if res := w.As("operator").Do(http.MethodPost, "/api/restart-notice", good); res.Status != http.StatusUnauthorized {
		t.Errorf("a session: %d %s", res.Status, res.Body)
	}
	for _, body := range []string{`{"mail":true}`, `{"id":"a b","mail":true}`, `{"id":"rt_target1","mail":true}`} {
		if res := post(body, "Authorization", operator); res.Status != http.StatusBadRequest || read(t, res).Error != "invalid_id" {
			t.Errorf("%s: %d %s", body, res.Status, res.Body)
		}
	}
	if res := post(`{"id":"000000000"}`, "Authorization", operator); res.Status != http.StatusNotFound || read(t, res).Error != "not_found" {
		t.Errorf("a device there is none of: %d %s", res.Status, res.Body)
	}
	noConnect, _ := newWorld(t, options{roles: routetest.Overrides{"operator": {"device.connect": false}}})
	res := noConnect.SignedOut().Do(http.MethodPost, "/api/restart-notice", good, "Authorization", "Bearer "+token(t, noConnect, "operator"))
	if res.Status != http.StatusForbidden || read(t, res).Error != "forbidden" {
		t.Errorf("an operator without Connect to devices: %d %s", res.Status, res.Body)
	}
	if res := post(good, "Authorization", operator); res.Status != http.StatusOK || read(t, res).Reason != "no_address" {
		t.Errorf("an operator without an address: %d %s", res.Status, res.Body)
	}

	w, _ = newWorld(t, options{restricted: true})
	desktop = w.SignedOut()
	if res := post(good, "Authorization", "Bearer "+token(t, w, "operator")); res.Status != http.StatusForbidden {
		t.Errorf("a device outside the account's scope: %d %s", res.Status, res.Body)
	}
	comesBack(w)
	if items, _ := bell(t, w.As("operator")); len(items) != 0 {
		t.Errorf("the refused account has an entry: %+v", items)
	}
}

// A Desktop signed in on the client API port in proxy mode holds a token
// of the server's API: the console asks the API whose it is and takes the
// account of that name.
func TestDesktopWithATokenOfTheServersAPI(t *testing.T) {
	w, _ := newWorld(t, options{})
	apiToken := strings.Repeat("b", 64)
	w.Server.Deps().ClientSession = func(tok string) (string, string, bool) {
		switch tok {
		case apiToken:
			return "e2e_operator", "operator", true
		case strings.Repeat("c", 64):
			return "nobody", "admin", true
		}
		return "", "", false
	}
	desktop := w.SignedOut()
	good := `{"id":"` + device + `"}`
	if res := desktop.Do(http.MethodPost, "/api/restart-notice", good, "Authorization", "Bearer "+apiToken); res.Status != http.StatusOK {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	comesBack(w)
	if items, _ := bell(t, w.As("operator")); len(items) != 1 {
		t.Errorf("the account of the token has %d entries", len(items))
	}
	// A token of an account the console does not have, and one the API
	// does not know
	for _, tok := range []string{strings.Repeat("c", 64), strings.Repeat("d", 64)} {
		if res := desktop.Do(http.MethodPost, "/api/restart-notice", good, "Authorization", "Bearer "+tok); res.Status != http.StatusUnauthorized {
			t.Errorf("token %s...: %d %s", tok[:4], res.Status, res.Body)
		}
	}
	// A disabled account's token of the API is refused
	if _, err := w.DB.Exec(context.Background(), `UPDATE users SET disabled = 1 WHERE username = 'e2e_operator'`); err != nil {
		t.Skip("no disabled column:", err)
	}
	if res := desktop.Do(http.MethodPost, "/api/restart-notice", good, "Authorization", "Bearer "+apiToken); res.Status != http.StatusUnauthorized {
		t.Errorf("a disabled account: %d %s", res.Status, res.Body)
	}
}
