package securityalerts

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
)

// Mailer is what the service needs to send its mails. DepsMailer is the
// console's.
type Mailer interface {
	// Ready reports whether the console can send mail now.
	Ready(ctx context.Context) bool
	// Send sends one mail to one address.
	Send(ctx context.Context, to string, m brandmail.Mail) error
	// BaseURL is the console's public address without a trailing slash,
	// "" when it has none.
	BaseURL() string
	// ServerName is the console's name in its branding.
	ServerName(ctx context.Context) string
	// AlertEmail is the alert address of the mail settings, "" for none.
	AlertEmail(ctx context.Context) string
	// Reader gives the texts a mail to the account is written in and
	// their language: its preferred one, else the console's default. An
	// id of 0 is the default.
	Reader(ctx context.Context, userID int64) (brandmail.Translate, string)
}

// sendTimeout bounds the sending of one mail.
const sendTimeout = time.Minute

// adminRoles are the roles whose accounts get the mails: the server-level
// roles (auth.IsServerLevel).
const adminRoles = "'super_admin', 'admin', 'server_admin', 'global_admin'"

// recipient is an address a digest goes to: an admin's (userID set) or the
// alert address.
type recipient struct {
	userID int64
	email  string
}

// recipients are the admins that can sign in and have an address, else
// the alert address of the mail settings. An address is there once.
func (s *Service) recipients(ctx context.Context) []recipient {
	var out []recipient
	seen := map[string]bool{}
	rows, err := s.opts.DB.Query(ctx, `SELECT id, email FROM users WHERE role IN (`+adminRoles+`)
		AND `+s.opts.DB.Pick(`COALESCE(disabled, 0) = 0`, `COALESCE(disabled, FALSE) = FALSE`)+` ORDER BY id`)
	if err != nil {
		s.log.Warn("Reading the admins for a security alert failed:", err.Error())
	} else {
		for rows.Next() {
			var id int64
			var email sql.NullString
			if err := rows.Scan(&id, &email); err != nil {
				s.log.Warn("Reading the admins for a security alert failed:", err.Error())
				break
			}
			address := strings.TrimSpace(email.String)
			if address == "" || seen[strings.ToLower(address)] {
				continue
			}
			seen[strings.ToLower(address)] = true
			out = append(out, recipient{userID: id, email: address})
		}
		rows.Close()
	}
	if len(out) == 0 {
		for _, address := range strings.Split(s.opts.Mail.AlertEmail(ctx), ",") {
			if address = strings.TrimSpace(address); address != "" && !seen[strings.ToLower(address)] {
				seen[strings.ToLower(address)] = true
				out = append(out, recipient{email: address})
			}
		}
	}
	return out
}

// mailDigest sends a digest to every recipient in their language. Nothing
// is sent while the console cannot send mail; a failure is logged.
func (s *Service) mailDigest(ctx context.Context, d *digest) {
	if s.opts.Mail == nil || !s.opts.Mail.Ready(ctx) {
		return
	}
	server := s.opts.Mail.ServerName(ctx)
	base := s.opts.Mail.BaseURL()
	for _, r := range s.recipients(ctx) {
		t, lang := s.opts.Mail.Reader(ctx, r.userID)
		m := buildDigest(t, lang, server, base, d, r.userID != 0)
		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := s.opts.Mail.Send(sendCtx, r.email, m)
		cancel()
		if err != nil {
			s.log.Warn("Security alert mail not sent:", err.Error())
		}
	}
	s.log.Info("Security alert sent: " + d.kind + ", " + strconv.Itoa(len(d.items)) + " items") // formatscan:ok a log line, not the mail
}

// mailTexts are the keys below mail.security_alert of one kind's mail.
type mailTexts struct {
	subjectOne, subjectMany, headingOne, headingMany, lead, button, path string
}

var kindTexts = map[string]mailTexts{
	KindNewDevice: {"new_devices_subject_one", "new_devices_subject_many", "new_devices_heading_one", "new_devices_heading_many",
		"new_devices_lead", "new_devices_button", "/devices"},
	KindJoinRequest: {"join_requests_subject_one", "join_requests_subject_many", "join_requests_heading_one", "join_requests_heading_many",
		"join_requests_lead", "join_requests_button", "/registrations"},
	KindFailedSignIn: {"failed_signins_subject", "failed_signins_subject", "failed_signins_heading", "failed_signins_heading",
		"failed_signins_lead", "failed_signins_button", "/security-audit"},
	KindDetection: {"detections_subject", "detections_subject", "detections_heading", "detections_heading",
		"detections_lead", "failed_signins_button", "/security-audit"},
}

// buildDigest writes a digest's mail: what happened, a row per item (up
// to MaxListed), the button to the page where to act, and why the reader
// gets it.
func buildDigest(t brandmail.Translate, lang, server, base string, d *digest, admin bool) brandmail.Mail {
	k := kindTexts[d.kind]
	first := ""
	if len(d.items) > 0 {
		first = nameOf(d.items[0])
	}
	vars := map[string]any{"server": server, "count": len(d.items), "device": first}
	say := func(key string) string { return t("mail.security_alert."+key, vars) }
	subject, heading := say(k.subjectMany), say(k.headingMany)
	if len(d.items) == 1 {
		subject, heading = say(k.subjectOne), say(k.headingOne)
	}
	m := brandmail.Mail{
		Kind: "security-alert-" + strings.ReplaceAll(d.kind, "_", "-"), T: t, Lang: lang, Automatic: true,
		Unsubscribe:   mail.NotifyAlert,
		Subject:       subject,
		Heading:       heading,
		Lead:          say(k.lead),
		Why:           say("why_alert"),
		TurnOff:       say("turn_off"),
		TurnOffNoLink: say("turn_off_nolink"),
	}
	if admin {
		m.Why = say("why_admin")
	}
	var names []string
	for i, it := range d.items {
		if i == MaxListed {
			break
		}
		if i < 3 {
			names = append(names, nameOf(it))
		}
		m.Facts = append(m.Facts, factOf(t, d.kind, it))
	}
	m.Preheader = strings.Join(names, ", ")
	if more := len(d.items) - MaxListed; more > 0 {
		m.Preheader += ", …"
		m.Details = append(m.Details, t("mail.security_alert.more", map[string]any{"count": more}))
	}
	if base != "" {
		m.Button, m.Link = say(k.button), base+k.path
	}
	return m
}

// nameOf is what an item is called: its label, else its detail.
func nameOf(it Item) string {
	if it.Label != "" {
		return it.Label
	}
	return it.Detail
}

// factOf is an item's row in the mail: a device's name and ID, or an
// account name or address and its failures.
func factOf(t brandmail.Translate, kind string, it Item) brandmail.Fact {
	if kind == KindDetection {
		return brandmail.Fact{Label: t("webhooks.event_security_"+it.Detail, nil), Value: detectionText(t, it)}
	}
	if kind != KindFailedSignIn {
		return brandmail.Fact{Label: nameOf(it), Value: it.Detail}
	}
	key := "mail.security_alert.failed_signins_address"
	if strings.HasPrefix(it.Key, "account:") {
		key = "mail.security_alert.failed_signins_account"
	}
	return brandmail.Fact{Label: it.Label, Value: t(key, map[string]any{"count": it.Detail})}
}

// PreviewMails are the four digests with made-up items, for the mail
// previews.
func PreviewMails(t brandmail.Translate, lang, server, base string, at time.Time) []brandmail.Mail {
	devices := &digest{kind: KindNewDevice, at: at, items: []Item{
		{Key: "a", Label: "FRONTDESK-01", Detail: "123456789"},
		{Key: "b", Label: "FRONTDESK-02", Detail: "234567891"},
		{Key: "c", Label: "LAB-PC-14", Detail: "345678912"},
	}}
	requests := &digest{kind: KindJoinRequest, at: at, items: []Item{{Key: "a", Label: "WAREHOUSE-PC", Detail: "456789123"}}}
	signins := &digest{kind: KindFailedSignIn, at: at, items: []Item{
		{Key: "account:alice@1", Label: "alice", Detail: "10"},
		{Key: "address:203.0.113.24@1", Label: "203.0.113.24", Detail: "30"},
	}}
	detected := &digest{kind: KindDetection, at: at, items: []Item{{Key: "a", Label: "alice", Detail: "session_sweep"}}}
	return []brandmail.Mail{
		buildDigest(t, lang, server, base, devices, true),
		buildDigest(t, lang, server, base, requests, true),
		buildDigest(t, lang, server, base, signins, true),
		buildDigest(t, lang, server, base, detected, true),
	}
}
