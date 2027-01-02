package restartnotices

import (
	"net/url"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/brandmail"
)

// MailFacts are what the mail says besides Back.
type MailFacts struct {
	Back
	// Reader reads the mail's times (zone, Formats, Clock).
	Reader brandmail.Reader
	// Base is the console's address; the button opens the device there.
	// Without it the mail has no button.
	Base string
}

// BuildMail writes the mail in a language: the device is back online,
// when it was restarted and when it came back, and a button to the
// device. The keys are below mail.restart_back. Nobody gets it unasked:
// the reader ticked the box when they restarted the device, so it has no
// link that turns it off.
func BuildMail(t brandmail.Translate, lang string, f MailFacts) brandmail.Mail {
	vars := map[string]any{"device": f.Device, "id": f.DeviceID}
	say := func(key string) string { return t("mail.restart_back."+key, vars) }
	m := brandmail.Mail{
		Kind: "restart-back", T: t, Lang: lang, Automatic: true,
		Subject:   say("subject"),
		Preheader: say("preheader"),
		Heading:   say("heading"),
		Lead:      say("lead"),
		Facts: []brandmail.Fact{
			{Label: t("automation.device_id", nil), Value: f.DeviceID},
			{Label: say("label_restarted"), Value: brandmail.DateTime(f.RestartedAt, lang, f.Reader)},
			{Label: say("label_back"), Value: brandmail.DateTime(f.BackAt, lang, f.Reader)},
		},
		Why: say("why"),
	}
	if f.Base != "" {
		m.Button, m.Link = t("mail.alert.button", vars), f.Base+"/devices?open="+url.QueryEscape(f.DeviceID)
	}
	return m
}

// PreviewMail is the mail with made-up facts, for the mail previews.
func PreviewMail(t brandmail.Translate, lang, base string, reader brandmail.Reader, now time.Time) brandmail.Mail {
	return BuildMail(t, lang, MailFacts{
		Back:   Back{DeviceID: "123456789", Device: "Reception PC", RestartedAt: now.Add(-4 * time.Minute), BackAt: now},
		Reader: reader, Base: base,
	})
}
