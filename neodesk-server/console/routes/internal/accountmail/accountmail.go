// Package accountmail sends the mails about an account (an address to
// confirm, a notice that the address is being changed, an account that
// ends or is about to be disabled for inactivity). The mail service lays
// them out.
package accountmail

import (
	"context"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
)

// Base is the address people reach the console at: the configured public
// address, else fallback (the address of the request).
func Base(d *kit.Deps, fallback string) string {
	if d.Mail != nil {
		if base := d.Mail.GetPanelBaseURL(); base != "" {
			return strings.TrimRight(base, "/")
		}
	}
	return strings.TrimRight(fallback, "/")
}

// Send sends a mail to one address. It reports whether the mail server
// took it.
func Send(ctx context.Context, d *kit.Deps, to string, m brandmail.Mail) (bool, error) {
	if d.Mail == nil {
		return false, nil
	}
	return d.Mail.SendEmail(ctx, mail.Email{To: []string{to}, Mail: m})
}
