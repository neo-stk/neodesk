package mailintake_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func data(t *testing.T, res routetest.Answer, into any) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var out struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || !out.Success {
		t.Fatalf("answer %s (%v)", res.Body, err)
	}
	if into != nil {
		if err := json.Unmarshal(out.Data, into); err != nil {
			t.Fatalf("data %s: %v", out.Data, err)
		}
	}
}

type view struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username"`
	Password string `json:"password"`
	Folder   string `json:"folder"`
	Enabled  bool   `json:"enabled"`
	Confirm  bool   `json:"confirm"`
	Priority string `json:"priority"`
}

const base = "/api/integrations/mail-intake/mailboxes"

// Mailboxes are server settings: only an account with server.config sees
// or changes them. The password comes back masked and the mask sent back
// keeps it; it is stored sealed, and no audit entry holds it.
func TestMailboxesNeedServerConfigAndKeepThePasswordMasked(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		for _, role := range []string{"viewer", "operator"} {
			if res := w.As(role).Do("GET", base, ""); res.Status != http.StatusForbidden {
				t.Errorf("%s lists mailboxes: %d", role, res.Status)
			}
			if res := w.As(role).Do("POST", base, `{"name":"x"}`); res.Status != http.StatusForbidden {
				t.Errorf("%s adds a mailbox: %d", role, res.Status)
			}
		}
		if res := w.SignedOut().Do("GET", base, ""); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
			t.Errorf("nobody lists mailboxes: %d", res.Status)
		}
		a := w.As("admin")
		const password = "Imap-Passw0rd-s3cr3t"
		var made view
		data(t, a.Do("POST", base, `{"name":"Support","address":"Support@Fernhill-IT.example","host":"imap.fernhill-it.invalid",
			"username":"support","password":"`+password+`"}`), &made)
		if !strings.HasPrefix(made.ID, "mbx_") || made.Password != integrations.Mask || made.Address != "support@fernhill-it.example" ||
			made.Port != 993 || made.Security != "tls" || made.Folder != "INBOX" || !made.Enabled || !made.Confirm || made.Priority != "medium" {
			t.Fatalf("created: %+v", made)
		}
		var listed struct{ Mailboxes []view }
		data(t, a.Do("GET", base, ""), &listed)
		if len(listed.Mailboxes) != 1 || listed.Mailboxes[0].Password != integrations.Mask {
			t.Fatalf("listed: %+v", listed)
		}
		var got view
		data(t, a.Do("PATCH", base+"/"+made.ID, `{"name":"Helpdesk","password":"********","folder":"Support"}`), &got)
		if got.Name != "Helpdesk" || got.Folder != "Support" || got.Password != integrations.Mask {
			t.Fatalf("changed: %+v", got)
		}
		svc := w.Server.Deps().MailIntake
		m, err := svc.Mailbox(t.Context(), made.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(m.PasswordSealed, password) || m.PasswordSealed == "" {
			t.Errorf("the password is stored as %q", m.PasswordSealed)
		}
		opened, err := w.Server.Deps().Integrations.Box().Open("mailintake", made.ID, "password", m.PasswordSealed)
		if err != nil || opened != password {
			t.Errorf("the mask did not keep the password: %q %v", opened, err)
		}
		data(t, a.Do("PATCH", base+"/"+made.ID, `{"enabled":false}`), &got)
		if got.Enabled {
			t.Error("the mailbox is still on")
		}
		// the test reaches no mail server here: it answers what failed
		var checked struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		data(t, a.Do("POST", base+"/"+made.ID+"/test", "{}"), &checked)
		if checked.OK || checked.Error == "" || strings.Contains(checked.Error, password) {
			t.Errorf("test: %+v", checked)
		}
		var logged struct{ Messages []any }
		data(t, a.Do("GET", base+"/"+made.ID+"/log", ""), &logged)
		if logged.Messages == nil || len(logged.Messages) != 0 {
			t.Errorf("log: %+v", logged)
		}
		data(t, a.Do("DELETE", base+"/"+made.ID, ""), nil)
		if res := a.Do("GET", base+"/"+made.ID, ""); res.Status != http.StatusNotFound {
			t.Errorf("deleted mailbox: %d", res.Status)
		}

		rows := strings.Join(w.AuditRows(), "\n")
		for _, action := range []string{"mail_intake_created|", "mail_intake_changed|", "mail_intake_disabled|", "mail_intake_tested|", "mail_intake_deleted|"} {
			if !strings.Contains(rows, action) {
				t.Errorf("no %s entry in:\n%s", action, rows)
			}
		}
		if strings.Contains(rows, password) {
			t.Errorf("the password is in the audit log:\n%s", rows)
		}
	})
}

// The stored password stays with the server and the account it was given
// for: another host, port or user name, or no certificate check any more,
// needs it again, left out or masked.
func TestAMailboxOnAnotherServerNeedsItsPasswordAgain(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		a := w.As("admin")
		var made view
		data(t, a.Do("POST", base, `{"name":"Support","address":"support@fernhill-it.example","host":"imap.fernhill-it.invalid",
			"username":"support","password":"first-password"}`), &made)
		at := base + "/" + made.ID
		before, err := w.Server.Deps().MailIntake.Mailbox(t.Context(), made.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range []string{`"host":"imap.other.invalid"`, `"port":1993`, `"username":"other"`, `"tls_verify":false`} {
			for _, password := range []string{``, `,"password":"********"`} {
				if res := a.Do("PATCH", at, `{`+change+password+`}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_password"`) {
					t.Errorf("%s%s: %d %s", change, password, res.Status, res.Body)
				}
			}
		}
		if now, err := w.Server.Deps().MailIntake.Mailbox(t.Context(), made.ID); err != nil || *now != *before {
			t.Errorf("a refused change is stored: %+v %v", now, err)
		}
		data(t, a.Do("PATCH", at, `{"host":"imap.other.invalid","tls_verify":false,"password":"second-password"}`), nil)
		data(t, a.Do("PATCH", at, `{"host":"IMAP.other.invalid","tls_verify":true,"password":"********"}`), nil)
	})
}

// What a mailbox needs, and the address rule of the integrations: a host
// on loopback, link-local or the metadata service is refused.
func TestMailboxSettingsAreChecked(t *testing.T) {
	a := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)}).As("admin")
	good := map[string]any{"name": "Support", "address": "support@example.org", "host": "imap.example.org", "username": "support", "password": "pw"}
	for field, values := range map[string][]any{
		"name":     {"", nil},
		"address":  {"", "not an address", "Support <support@example.org>", "a@b", nil},
		"host":     {"", "127.0.0.1", "localhost", "169.254.169.254", "imap.example.org:993", "user@imap.example.org", nil},
		"username": {"", nil},
		"password": {"", nil},
		"port":     {0.5, -1, 70000},
		"security": {"none", "ssl"},
		"priority": {"urgent"},
		"category": {"printers"},
	} {
		for _, value := range values {
			body := map[string]any{}
			for k, v := range good {
				body[k] = v
			}
			if value == nil {
				delete(body, field)
			} else {
				body[field] = value
			}
			raw, _ := json.Marshal(body)
			res := a.Do("POST", base, string(raw))
			if res.Status != http.StatusBadRequest {
				t.Errorf("%s = %v: %d %s", field, value, res.Status, res.Body)
			}
		}
	}
	raw, _ := json.Marshal(good)
	if res := a.Do("POST", base, string(raw)); res.Status != http.StatusOK {
		t.Errorf("a good mailbox: %d %s", res.Status, res.Body)
	}
	// a LAN address is fine: mail servers often stand there
	good["host"] = "10.0.0.25"
	raw, _ = json.Marshal(good)
	if res := a.Do("POST", base, string(raw)); res.Status != http.StatusOK {
		t.Errorf("a mailbox on the LAN: %d %s", res.Status, res.Body)
	}
}

// One folder of one account is read by one mailbox: a second mailbox for
// it would open a second ticket for every mail. Another folder, another
// account or another server is fine, and so is saving the mailbox itself.
func TestAFolderIsReadByOneMailbox(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		a := routetest.New(t, routetest.Options{DB: db}).As("admin")
		post := func(body map[string]any) routetest.Answer {
			raw, _ := json.Marshal(body)
			return a.Do("POST", base, string(raw))
		}
		mailbox := func(over map[string]any) map[string]any {
			body := map[string]any{"name": "Support", "address": "support@example.org", "host": "imap.example.org", "username": "support", "password": "pw"}
			for k, v := range over {
				body[k] = v
			}
			return body
		}
		var first view
		data(t, post(mailbox(nil)), &first)
		for _, over := range []map[string]any{
			{"name": "Again"},
			{"name": "Shouting", "host": "IMAP.example.org", "username": "SUPPORT", "folder": "inbox"},
		} {
			if res := post(mailbox(over)); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_folder"`) {
				t.Errorf("a second mailbox %v: %d %s", over, res.Status, res.Body)
			}
		}
		var other view
		data(t, post(mailbox(map[string]any{"name": "Sales", "folder": "Sales"})), &other)
		data(t, post(mailbox(map[string]any{"name": "Billing", "username": "billing"})), nil)
		// Saving a mailbox does not count itself; moving one onto another's folder does
		data(t, a.Do("PATCH", base+"/"+first.ID, `{"name":"Support desk"}`), nil)
		if res := a.Do("PATCH", base+"/"+other.ID, `{"folder":"INBOX"}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_folder"`) {
			t.Errorf("moving Sales onto the inbox: %d %s", res.Status, res.Body)
		}
	})
}
