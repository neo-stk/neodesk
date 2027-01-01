// Package channels holds the notification channels of the outgoing
// integrations: presets on top of the webhook core (package
// integrations) that turn an event into a message for Slack, Microsoft
// Teams, Discord, ntfy, Gotify or Pushover.
//
// A channel is a row of integration_targets with one of the Kinds. The
// core does the rest: the queue, retries, the delivery log, the test
// button, redelivery, switching off, sealing the secrets and the address
// guard. A preset only says which fields its service needs (Validate) and
// builds the request (Request).
//
// # Fields
//
// Every channel has two settings: language (a console language, "" for
// the console's default) and time_zone (an IANA name, "" for the
// server's). The message is written in that language (the console's
// language files, keys channels.msg.*) with its times in that zone.
//
//	slack     secrets.webhook_url
//	teams     secrets.webhook_url (a Workflows webhook)
//	discord   secrets.webhook_url
//	ntfy      settings.server (https://ntfy.sh without), settings.topic,
//	          settings.priority 1 to 5 (3), secrets.token (optional)
//	gotify    settings.server, settings.priority 0 to 10 (5), secrets.token
//	pushover  secrets.user_key, secrets.app_token, settings.priority -2 to 1 (0)
//
// The webhook addresses of Slack, Teams and Discord are credentials: who
// has one can post. They are secrets, like the tokens.
//
// # Recipients
//
// A channel gets the events it subscribes to. An alert also goes to the
// channels its rule names (table channel_rule_targets, SetRuleChannels),
// and the "Send alert" and "Send message" steps of a fleet workflow go to
// the channels the step names; Router tells the core about both, and a
// channel that is named and subscribes gets the event once.
//
// # Messages
//
// Compose makes the Message of an event: a title, the text, a few facts
// (device, severity, who), the time and a link back into the console.
// Each preset lays it out the way its service shows it best: blocks in
// Slack, an Adaptive Card in Teams, an embed in Discord, title, text and a
// click address for the push services.
package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// The kinds of channel.
const (
	KindSlack    = "slack"
	KindTeams    = "teams"
	KindDiscord  = "discord"
	KindNtfy     = "ntfy"
	KindGotify   = "gotify"
	KindPushover = "pushover"
)

// Kinds are the kinds of channel, in the order the console offers them.
var Kinds = []string{KindSlack, KindTeams, KindDiscord, KindNtfy, KindGotify, KindPushover}

// Options are what the presets need from the console.
type Options struct {
	// Texts are the console's language files; nil writes English.
	Texts func() *i18n.Bundle
	// Guard checks the addresses people enter; nil is the default guard.
	Guard func() *integrations.Guard
	// Local is the zone of a channel without its own; nil is the server's
	// time zone.
	Local *time.Location
}

func (o Options) guard() *integrations.Guard {
	if o.Guard != nil {
		if g := o.Guard(); g != nil {
			return g
		}
	}
	return integrations.DefaultGuard
}

// Presets are the six presets, for integrations.RegisterPreset.
func Presets(o Options) []integrations.Preset {
	return []integrations.Preset{
		slack{o}, teams{o}, discord{o}, ntfy{o}, gotify{o}, pushover{o},
	}
}

// Register registers the six presets.
func Register(o Options) {
	for _, p := range Presets(o) {
		integrations.RegisterPreset(p)
	}
}

func invalid(field, msg string) error {
	return &integrations.InvalidError{Field: field, Message: msg}
}

// common checks the settings every channel has and drops settings no
// channel knows, so the stored row holds what the form shows. keep names
// the kind's own settings.
func (o Options) common(t *integrations.Target, keep ...string) error {
	clean := map[string]any{}
	lang := strings.TrimSpace(text(t.Settings["language"]))
	if lang != "" {
		if !i18n.ValidCode(lang) || !o.hasLanguage(lang) {
			return invalid("settings.language", "Pick a language the console has.")
		}
		clean["language"] = lang
	}
	zone := strings.TrimSpace(text(t.Settings["time_zone"]))
	if zone != "" {
		if _, err := time.LoadLocation(zone); err != nil || strings.EqualFold(zone, "local") {
			return invalid("settings.time_zone", "Pick a time zone such as Europe/Berlin.")
		}
		clean["time_zone"] = zone
	}
	for _, k := range keep {
		if v, ok := t.Settings[k]; ok {
			clean[k] = v
		}
	}
	t.Settings = clean
	return nil
}

func (o Options) hasLanguage(lang string) bool {
	if o.Texts == nil {
		return true
	}
	b := o.Texts()
	return b == nil || b.Has(lang)
}

// text is a setting as text: a string as it is, a number as its digits.
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	}
	return ""
}

// priority reads settings.priority (a number or its digits) within min
// and max, def when it is missing, and stores it as a number.
func priority(t *integrations.Target, min, max, def int) (int, error) {
	raw := strings.TrimSpace(text(t.Settings["priority"]))
	if raw == "" {
		delete(t.Settings, "priority")
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, invalid("settings.priority", "The priority is a number from "+strconv.Itoa(min)+" to "+strconv.Itoa(max)+".")
	}
	t.Settings["priority"] = n
	return n, nil
}

// priorityOf is the stored priority, def when none is stored.
func priorityOf(t *integrations.Target, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(text(t.Settings["priority"]))); err == nil {
		return n
	}
	return def
}

// address checks an address a person entered: http or https, a host, and
// one the guard lets the server connect to.
func (o Options) address(field, raw, missing string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, invalid(field, missing)
	}
	if len(raw) > 2000 {
		return nil, invalid(field, "The address is too long.")
	}
	u, err := o.guard().CheckURL(raw)
	if err != nil {
		return nil, invalid(field, err.Error())
	}
	return u, nil
}

// token checks a token or key: one word without spaces or line breaks.
func token(field, v, missing string, required bool) error {
	if v == "" {
		if required {
			return invalid(field, missing)
		}
		return nil
	}
	if len(v) > 500 || strings.ContainsAny(v, " \t\r\n\x00") {
		return invalid(field, "A token is one word without spaces.")
	}
	return nil
}

// postJSON is a POST of v as JSON.
func postJSON(ctx context.Context, address string, v any) (*http.Request, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(bytes.TrimRight(buf.Bytes(), "\n")))
	if err != nil {
		// the error would name the address, which is or holds a secret
		return nil, errors.New("the channel's address can't be used")
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

// clip shortens s to at most n characters, the last one an ellipsis.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:n-1]), " ") + "…"
}

// clipBytes shortens s to at most n bytes, cut between characters.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " ") + "…"
}

// plain is a message as text for the services without a layout: the text,
// then one line per fact, then the server and the time.
func plain(m Message) string {
	var lines []string
	if m.Text != "" {
		lines = append(lines, m.Text)
	}
	for _, f := range m.Facts {
		lines = append(lines, f.Label+": "+f.Value)
	}
	lines = append(lines, m.Footer())
	return strings.Join(lines, "\n")
}
