package channels

import (
	"context"
	"net/http"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// webhookURL is the check the three chat services share: the address of
// the incoming webhook, kept as a secret.
func (o Options) webhookURL(t *integrations.Target, opened integrations.Opened, missing string) error {
	if err := o.common(t); err != nil {
		return err
	}
	_, err := o.address("secrets.webhook_url", opened.Secrets["webhook_url"], missing)
	return err
}

// ── Slack ──

// slack posts to an incoming webhook of a Slack app: a text for the
// notification and blocks for the message.
// https://docs.slack.dev/messaging/sending-messages-using-incoming-webhooks
type slack struct{ o Options }

func (slack) Kind() string { return KindSlack }

func (s slack) Validate(t *integrations.Target, opened integrations.Opened) error {
	return s.o.webhookURL(t, opened, "Paste the webhook URL of your Slack app.")
}

// slackEscape keeps a text from being read as Slack markup: &, < and >
// are the three characters Slack asks to escape, and they are what
// mentions and links are made of.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func (s slack) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	type obj = map[string]any
	head := "*" + slackEscape(clip(m.Title, 250)) + "*"
	if m.Text != "" {
		head += "\n" + slackEscape(clip(m.Text, 2500))
	}
	blocks := []obj{{"type": "section", "text": obj{"type": "mrkdwn", "text": head}}}
	if len(m.Facts) > 0 {
		fields := []obj{}
		for _, f := range m.Facts {
			if len(fields) == 10 { // Slack's limit for one section
				break
			}
			fields = append(fields, obj{"type": "mrkdwn", "text": "*" + slackEscape(f.Label) + "*\n" + slackEscape(clip(f.Value, 500))})
		}
		blocks = append(blocks, obj{"type": "section", "fields": fields})
	}
	blocks = append(blocks, obj{"type": "context", "elements": []obj{{"type": "mrkdwn", "text": slackEscape(m.Footer())}}})
	if m.Link != "" {
		blocks = append(blocks, obj{"type": "actions", "elements": []obj{{
			"type": "button", "text": obj{"type": "plain_text", "text": clip(m.LinkLabel, 75)}, "url": m.Link,
		}}})
	}
	fallback := m.Title
	if m.Text != "" {
		fallback += ": " + oneLine(m.Text)
	}
	return postJSON(ctx, opened.Secrets["webhook_url"], obj{"text": slackEscape(clip(fallback, 300)), "blocks": blocks})
}

// ── Microsoft Teams ──

// teams posts an Adaptive Card to a Workflows webhook (the trigger "When
// a Teams webhook request is received"). The Office 365 connector
// addresses of old are retired.
// https://learn.microsoft.com/microsoftteams/platform/webhooks-and-connectors/how-to/add-incoming-webhook
type teams struct{ o Options }

func (teams) Kind() string { return KindTeams }

func (s teams) Validate(t *integrations.Target, opened integrations.Opened) error {
	return s.o.webhookURL(t, opened, "Paste the webhook URL of the workflow in Teams.")
}

// teamsEscape keeps a text from being read as the Markdown the text
// blocks of a card understand.
func teamsEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "`", "\\`", "#", `\#`).Replace(s)
}

func (s teams) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	type obj = map[string]any
	title := obj{"type": "TextBlock", "text": teamsEscape(clip(m.Title, 250)), "weight": "Bolder", "size": "Medium", "wrap": true}
	switch m.Severity {
	case SeverityCritical:
		title["color"] = "Attention"
	case SeverityWarning:
		title["color"] = "Warning"
	}
	body := []obj{title}
	if m.Text != "" {
		body = append(body, obj{"type": "TextBlock", "text": teamsEscape(clip(m.Text, 2500)), "wrap": true})
	}
	if len(m.Facts) > 0 {
		facts := []obj{}
		for _, f := range m.Facts {
			facts = append(facts, obj{"title": f.Label, "value": teamsEscape(clip(f.Value, 500))})
		}
		body = append(body, obj{"type": "FactSet", "facts": facts})
	}
	body = append(body, obj{"type": "TextBlock", "text": teamsEscape(m.Footer()), "isSubtle": true, "size": "Small", "wrap": true})
	card := obj{
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"type":    "AdaptiveCard", "version": "1.4", "body": body,
	}
	if m.Link != "" {
		card["actions"] = []obj{{"type": "Action.OpenUrl", "title": m.LinkLabel, "url": m.Link}}
	}
	return postJSON(ctx, opened.Secrets["webhook_url"], obj{
		"type": "message",
		"attachments": []obj{{
			"contentType": "application/vnd.microsoft.card.adaptive", "contentUrl": nil, "content": card,
		}},
	})
}

// ── Discord ──

// discord posts an embed to a channel's webhook. Mentions in the text
// ping nobody (allowed_mentions).
// https://discord.com/developers/docs/resources/webhook#execute-webhook
type discord struct{ o Options }

func (discord) Kind() string { return KindDiscord }

func (s discord) Validate(t *integrations.Target, opened integrations.Opened) error {
	return s.o.webhookURL(t, opened, "Paste the webhook URL of the Discord channel.")
}

// discordEscape keeps a text from being read as Discord's Markdown.
func discordEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`, "[", `\[`, "]", `\]`, "#", `\#`).Replace(s)
}

// Colours of an embed's bar.
const (
	discordBlue   = 0x2563EB
	discordAmber  = 0xD97706
	discordRed    = 0xDC2626
	discordFields = 25
)

func (s discord) Request(ctx context.Context, t *integrations.Target, opened integrations.Opened, p integrations.Payload, _ []byte) (*http.Request, error) {
	m := s.o.Compose(t, p)
	type obj = map[string]any
	embed := obj{
		"title":     clip(m.Title, 256),
		"color":     discordBlue,
		"footer":    obj{"text": clip(m.Footer(), 2048)},
		"timestamp": p.Event.OccurredAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	switch m.Severity {
	case SeverityCritical:
		embed["color"] = discordRed
	case SeverityWarning:
		embed["color"] = discordAmber
	}
	if m.Text != "" {
		embed["description"] = clip(discordEscape(m.Text), 4096)
	}
	if m.Link != "" {
		embed["url"] = m.Link
	}
	if len(m.Facts) > 0 {
		fields := []obj{}
		for _, f := range m.Facts {
			if len(fields) == discordFields {
				break
			}
			fields = append(fields, obj{"name": clip(f.Label, 256), "value": clip(discordEscape(f.Value), 1024), "inline": true})
		}
		embed["fields"] = fields
	}
	return postJSON(ctx, opened.Secrets["webhook_url"], obj{
		"embeds":           []obj{embed},
		"allowed_mentions": obj{"parse": []string{}},
	})
}
