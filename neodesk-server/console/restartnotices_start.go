package console

import (
	"context"
	"errors"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restartnotices"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
)

// newRestartNotices makes the service that tells who restarted a device
// when it is back, with the console's mail, accounts and devices.
func newRestartNotices(d *kit.Deps) *restartnotices.Service {
	return restartnotices.New(restartnotices.Options{
		KV:   d.KV,
		Mail: restartMailer{d},
		DeviceName: func(ctx context.Context, id string) string {
			device := d.Backend.GetDeviceByID(ctx, id, true)
			if device == nil {
				return ""
			}
			name, _ := device.Get("hostname").(string)
			return strings.TrimSpace(name)
		},
		Logger: d.Log.Child("RESTART-NOTICE"),
	})
}

// restartMailer writes the mails as the security notices are written
// (package securitymail): in the account's language, with its times.
type restartMailer struct{ d *kit.Deps }

func (m restartMailer) Ready(ctx context.Context) bool {
	return m.d.Mail.Ready(ctx)
}

func (m restartMailer) Address(ctx context.Context, userID int64) string {
	return people.EmailOf(ctx, m.d.Store, userID)
}

func (m restartMailer) Send(ctx context.Context, userID int64, to string, b restartnotices.Back) error {
	if m.d.Mail == nil {
		return errors.New("the console sends no mail")
	}
	t, lang, reader := securitymail.ReaderOf(ctx, m.d, userID)
	sent, err := m.d.Mail.SendEmail(ctx, mail.Email{To: []string{to}, Mail: restartnotices.BuildMail(t, lang, restartnotices.MailFacts{
		Back: b, Reader: reader, Base: strings.TrimRight(m.d.Mail.GetPanelBaseURL(), "/"),
	})})
	if err == nil && !sent {
		err = errors.New("the console sends no mail")
	}
	return err
}
