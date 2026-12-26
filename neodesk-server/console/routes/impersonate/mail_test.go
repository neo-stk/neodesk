package impersonate

import (
	"bytes"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/impersonation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A notice mail whose address can't be read leaves a line in the log.
func TestAnUnreadableAddressIsLogged(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	// A database without the users table: every read of an account fails
	db := storetest.SQLite(t)
	d := &kit.Deps{Store: db, Mail: mail.New(mail.Options{DB: db})}
	h := &handlers{d: d, svc: impersonation.New(d), log: kit.NewLogger("info", true)}
	account := &authn.Account{Username: "olga"}
	h.notify(httptest.NewRequest("POST", "/", nil), account, account, "Ticket 4711", time.Now())
	if got := logged.String(); !strings.Contains(got, "olga") || !strings.Contains(got, "no such table") {
		t.Errorf("logged %q", got)
	}
}
