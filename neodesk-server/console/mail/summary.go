package mail

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// AlertSummary is what an alert rule recorded in its quiet hours, mailed
// to the rule's recipients in one mail when the quiet hours end.
type AlertSummary struct {
	// RuleName names the rule; NotifyEmails is who gets the mail.
	RuleName     string
	NotifyEmails string
	// Items are the alerts, the first first.
	Items []AlertSummaryItem
	// Collected says that the alerts didn't come in quiet hours but as
	// many at once, after the ones mailed one by one.
	Collected bool
}

// AlertSummaryItem is one alert of a summary.
type AlertSummaryItem struct {
	DeviceID, Severity, Message string
	// TriggeredAt is ISO text.
	TriggeredAt string
	// Reading is what the rule saw (alertreading.Stored as JSON): the mail
	// writes it in the reader's language instead of the stored message.
	Reading string
}

// maxSummaryLines is how many alerts a summary mail lists; the rest are
// counted.
const maxSummaryLines = 50

// alertSummaryMail writes the summary in the words' language: the rule
// and the number of alerts in the subject, one line per alert (time,
// device, what the rule saw), a button to the alerts.
func alertSummaryMail(sum AlertSummary, w mailWords, f AlertFacts) brandmail.Mail {
	reader := f.Reader.For(w.lang)
	count := reader.Int(int64(len(sum.Items)))
	vars := []string{"rule", sum.RuleName, "count", count, "server", f.Server}
	var lines []string
	for i, it := range sum.Items {
		if i == maxSummaryLines {
			lines = append(lines, w.say("maintenance.summary_mail.more", "count", reader.Int(int64(len(sum.Items)-maxSummaryLines))))
			break
		}
		when := it.TriggeredAt
		if at, err := time.Parse(time.RFC3339Nano, strings.Replace(it.TriggeredAt, " ", "T", 1)); err == nil {
			when = brandmail.DateTime(at, w.lang, f.Reader)
		}
		severity := it.Severity
		if word := w.say("automation.severity_" + strings.ToLower(severity)); word != "" {
			severity = word
		}
		device := it.DeviceID
		if device == "" {
			device = "N/A"
		}
		message := it.Message
		if text, ok := alertreading.TextOf(it.Reading, w.say, reader); ok {
			message = text
		}
		lines = append(lines, when+", "+device+" ("+severity+"): "+message)
	}
	m := brandmail.Mail{
		Kind: "alert-summary", T: w.translate(), Lang: w.lang, Automatic: true, Unsubscribe: NotifyAlert,
		Subject:   w.say("maintenance.summary_mail.subject", vars...),
		Preheader: w.say("maintenance.summary_mail.preheader", vars...),
		Heading:   w.say("maintenance.summary_mail.heading", vars...),
		Lead:      w.say("maintenance.summary_mail.lead", vars...),
		Details:   lines,
		Why:       w.say("mail.alert.why", vars...),
		TurnOff:   w.say("mail.alert.turn_off", vars...), TurnOffNoLink: w.say("mail.alert.turn_off_nolink", vars...),
	}
	if sum.Collected {
		m.Heading, m.Lead = w.say("maintenance.collected.title", vars...), w.say("maintenance.collected.lead", vars...)
		m.Subject, m.Preheader = f.Server+": "+m.Heading, m.Lead
	}
	if f.Base != "" {
		m.Button, m.Link = w.say("mail.alert.button_alerts", vars...), f.Base+"/automation?tab=alerts"
	}
	return m
}

// SendAlertSummary mails the summary of a rule's quiet hours to its
// recipients, each in their language and time zone. It reports whether a
// mail went out. The error is a delivery that failed and is worth another
// try: who turned these mails off gets none, and without a mail server or a
// readable address there is nothing to try.
func (s *Service) SendAlertSummary(ctx context.Context, sum AlertSummary) (bool, error) {
	if strings.TrimSpace(sum.NotifyEmails) == "" || len(sum.Items) == 0 {
		return false, nil
	}
	brand := s.Branding(ctx)
	facts := AlertFacts{Server: brand.Name(), Base: s.GetPanelBaseURL(), Reader: brandmail.In(serverzone.Location())}
	to, list, unreadable := recipients(jsbind.String(sum.NotifyEmails))
	if unreadable != nil {
		ok, _ := s.sendBranded(ctx, Email{To: to, ToList: list, Mail: alertSummaryMail(sum, s.words(), facts)}, unreadable)
		return ok, nil
	}
	sent := false
	var failed error
	for _, addr := range splitRecipients(to, list) {
		reader := s.ReaderOf(ctx, addr)
		f := facts
		f.Reader = reader.Mail()
		if ok, _ := s.sendBranded(ctx, Email{To: []string{addr}, Mail: alertSummaryMail(sum, s.wordsIn(reader.Lang), f)}, nil); ok {
			sent = true
		} else if s.transporterFor(ctx) == nil {
			return false, nil
		} else if off, err := s.Unsubscribed(ctx, NotifyAlert, addr); err != nil {
			failed = err
		} else if !off {
			failed = errors.New("the mail server did not take the mail")
		}
	}
	return sent, failed
}
