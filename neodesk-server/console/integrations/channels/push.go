package channels

import (
	"context"
	"net/http"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// ── ntfy ──

// NtfyDefaultServer is where a ntfy channel without a server publishes.
const NtfyDefaultServer = "https://ntfy.sh"

// ntfy publishes to a topic of ntfy.sh or a server of one's own, as JSON
// to the server's root. https://docs.ntfy.sh/publish/#publish-as-json
type ntfy struct{ o Options }

func (ntfy) Kind() string { return KindNtfy }

func (s ntfy) Validate(t *integrations.Target, opened integrations.Opened) error {
	if err := s.o.common(t, "server", "topic", "priority"); err != nil {
		return err
	}
	server := strings.TrimSpace(text(t.Settings["server"]))
	if server == "" {
		delete(t.Settings, "server")
	} else {
		u, err := s.o.address("settings.server", server, "")
		if err != nil {
			return err
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return invalid("settings.server", "Enter the server's address without a topic, such as https://ntfy.example.com.")
		}
		t.Settings["server"] = strings.TrimRight(u.String(), "/")
	}
	topic := strings.TrimSpace(text(t.Settings["topic"]))
	// ntfy's own rule for a topic's name
	if topic == "" || len(topic) > 64 || strings.IndexFunc(topic, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) >= 0 {
		return invalid("settings.topic", "A topic has 1 to 64 letters, digits, - and _.")
	}
	t.Settings["topic"] = topic
	if _, err := priority(t, 1, 5, 3); err != nil {
		return err
	}
	return token("secrets.token", opened.Secrets["token"], "", false)
}

func (s ntfy) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	server := strings.TrimSpace(text(t.Settings["server"]))
	if server == "" {
		server = NtfyDefaultServer
	}
	body := map[string]any{
		"topic":    text(t.Settings["topic"]),
		"title":    clip(m.Title, 250),
		"message":  clipBytes(plain(m), 3800), // ntfy turns more than 4096 bytes into an attachment
		"priority": priorityOf(t, 3),
	}
	switch m.Severity {
	case SeverityCritical:
		body["tags"] = []string{"rotating_light"}
	case SeverityWarning:
		body["tags"] = []string{"warning"}
	}
	if m.Link != "" {
		body["click"] = m.Link
		body["actions"] = []map[string]any{{"action": "view", "label": clip(m.LinkLabel, 60), "url": m.Link}}
	}
	req, err := postJSON(ctx, strings.TrimRight(server, "/")+"/", body)
	if err != nil {
		return nil, err
	}
	if tok := opened.Secrets["token"]; tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

// ── Gotify ──

// gotify creates a message on a Gotify server with an application's
// token. https://gotify.net/docs/pushmsg
type gotify struct{ o Options }

func (gotify) Kind() string { return KindGotify }

func (s gotify) Validate(t *integrations.Target, opened integrations.Opened) error {
	if err := s.o.common(t, "server", "priority"); err != nil {
		return err
	}
	u, err := s.o.address("settings.server", text(t.Settings["server"]), "Enter the address of your Gotify server.")
	if err != nil {
		return err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return invalid("settings.server", "Enter the server's address without a token, such as https://gotify.example.com.")
	}
	t.Settings["server"] = strings.TrimRight(u.String(), "/")
	if _, err := priority(t, 0, 10, 5); err != nil {
		return err
	}
	return token("secrets.token", opened.Secrets["token"], "Paste the token of an application on your Gotify server.", true)
}

func (s gotify) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	body := map[string]any{
		"title":    clip(m.Title, 250),
		"message":  clip(plain(m), 4000),
		"priority": priorityOf(t, 5),
	}
	extras := map[string]any{"client::display": map[string]any{"contentType": "text/plain"}}
	if m.Link != "" {
		extras["client::notification"] = map[string]any{"click": map[string]any{"url": m.Link}}
	}
	body["extras"] = extras
	req, err := postJSON(ctx, strings.TrimRight(text(t.Settings["server"]), "/")+"/message", body)
	if err != nil {
		return nil, err
	}
	// the token as a header, so it isn't part of an address a proxy logs
	req.Header.Set("X-Gotify-Key", opened.Secrets["token"])
	return req, nil
}

// ── Pushover ──

// PushoverURL is Pushover's message API. A test points it at its own
// server.
var PushoverURL = "https://api.pushover.net/1/messages.json"

// pushover sends a message to a user or group key through an application
// token. https://pushover.net/api
type pushover struct{ o Options }

func (pushover) Kind() string { return KindPushover }

// pushoverKey is the form of Pushover's user keys and application tokens.
func pushoverKey(v string) bool {
	return len(v) == 30 && strings.IndexFunc(v, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) < 0
}

func (s pushover) Validate(t *integrations.Target, opened integrations.Opened) error {
	if err := s.o.common(t, "priority"); err != nil {
		return err
	}
	if !pushoverKey(opened.Secrets["user_key"]) {
		return invalid("secrets.user_key", "Paste your Pushover user key or a group key: 30 letters and digits.")
	}
	if !pushoverKey(opened.Secrets["app_token"]) {
		return invalid("secrets.app_token", "Paste the API token of your Pushover application: 30 letters and digits.")
	}
	// 2 (emergency) needs retry and expire and repeats until someone
	// confirms; it isn't offered
	_, err := priority(t, -2, 1, 0)
	return err
}

func (s pushover) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	body := map[string]any{
		"token":     opened.Secrets["app_token"],
		"user":      opened.Secrets["user_key"],
		"title":     clip(m.Title, 250),
		"message":   clip(plain(m), 1024),
		"priority":  priorityOf(t, 0),
		"timestamp": p.Event.OccurredAt.Unix(),
	}
	if m.Link != "" && len(m.Link) <= 512 {
		body["url"] = m.Link
		body["url_title"] = clip(m.LinkLabel, 100)
	}
	return postJSON(ctx, PushoverURL, body)
}
