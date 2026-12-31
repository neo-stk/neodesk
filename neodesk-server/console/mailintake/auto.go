package mailintake

import (
	"net/mail"
	"regexp"
	"slices"
	"strings"
)

// The reasons a mail is not taken as a person's. They are the values of
// the log's reason column.
const (
	ReasonAutoSubmitted = "auto_submitted"
	ReasonAutoReply     = "auto_reply"
	ReasonBulk          = "bulk"
	ReasonBounce        = "bounce"
	ReasonOwnMail       = "own_mail"
	ReasonRateLimited   = "rate_limited"
	ReasonNoSender      = "no_sender"
	ReasonDuplicate     = "duplicate"
	ReasonTooLarge      = "too_large"
	ReasonUnreadable    = "unreadable"
)

// TicketHeader marks the mails this server sends about a ticket. A reply
// doesn't carry it, so a mail that does is one of the server's own that
// came back (a forward, a copy to the mailbox itself).
const TicketHeader = "X-NeoDesk-Ticket"

// autoHeaders are headers only automatic answers carry.
var autoHeaders = []string{"X-Autoreply", "X-Autorespond", "X-Autoresponder", "X-Auto-Reply", "X-Auto-Response-Suppress"}

// Automatic says why a mail is no person's mail: an automatic answer
// (out of office, a receipt of another ticket system), a bulk or list
// mail, or a delivery report. "" is a person's mail. Such a mail opens
// no ticket, becomes no comment and is never answered, so two systems
// can't mail each other forever.
func Automatic(p *Parsed) string {
	h := p.Header
	if h.Get(TicketHeader) != "" {
		return ReasonOwnMail
	}
	// RFC 3834: everything but "no" is automatic. "auto-replied" is an
	// answer to a mail, such as an out-of-office reply; the rest was sent
	// on a system's own account.
	if v := strings.ToLower(strings.TrimSpace(h.Get("Auto-Submitted"))); v != "" && !strings.HasPrefix(v, "no") {
		if strings.HasPrefix(v, "auto-replied") {
			return ReasonAutoReply
		}
		return ReasonAutoSubmitted
	}
	for _, name := range autoHeaders {
		if strings.TrimSpace(h.Get(name)) != "" {
			return ReasonAutoReply
		}
	}
	switch precedence(h) {
	case "bulk", "junk", "list":
		return ReasonBulk
	case "auto_reply":
		return ReasonAutoReply
	}
	if p.Report || h.Get("X-Failed-Recipients") != "" {
		return ReasonBounce
	}
	// A delivery report has an empty envelope sender
	if rp := strings.TrimSpace(h.Get("Return-Path")); rp == "<>" {
		return ReasonBounce
	}
	local := p.FromAddr
	if i := strings.LastIndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	switch local {
	case "mailer-daemon", "postmaster":
		return ReasonBounce
	}
	return ""
}

// dmarcFail is a mail server's verdict on a mail's sender (RFC 8601).
var dmarcFail = regexp.MustCompile(`(?i)(^|[;\s])dmarc\s*=\s*fail\b`)

// FalseSender reports whether a mail server on the mail's way gave it the
// verdict dmarc=fail.
func FalseSender(p *Parsed) bool {
	return slices.ContainsFunc(p.Header["Authentication-Results"], dmarcFail.MatchString)
}

func precedence(h mail.Header) string {
	return strings.ToLower(strings.TrimSpace(h.Get("Precedence")))
}
