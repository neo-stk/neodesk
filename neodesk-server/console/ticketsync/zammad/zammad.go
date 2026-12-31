// Package zammad implements the Zammad two-way ticket sync connector
// using Zammad's REST API v1 and HMAC-signed webhooks.
package zammad

import (
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// Kind is the connector kind identifier for Zammad.
const Kind = "zammad"

var linkFieldPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

// Connector implements ticketsync.Connector for Zammad.
type Connector struct{}

// Register registers the Zammad connector with ticketsync.
func Register() {
	ticketsync.RegisterConnector(&Connector{})
}

func (c *Connector) Kind() string          { return Kind }
func (c *Connector) Label() string         { return "Zammad" }
func (c *Connector) SecretKeys() []string  { return []string{"api_token"} }
func (c *Connector) SupportsWebhook() bool { return true }

func (c *Connector) DefaultMapping() ticketsync.Mapping {
	return ticketsync.Mapping{
		StatusToRemote: map[string]string{
			"open":        "open",
			"in_progress": "open",
			"resolved":    "closed",
			"closed":      "closed",
		},
		StatusFromRemote: map[string]string{
			"new":              "open",
			"open":             "open",
			"pending reminder": "in_progress",
			"pending close":    "resolved",
			"closed":           "closed",
			"merged":           "closed",
		},
		PriorityToRemote: map[string]string{
			"low":      "1 low",
			"medium":   "2 normal",
			"high":     "3 high",
			"critical": "3 high",
		},
		PriorityFromRemote: map[string]string{
			"1 low":    "low",
			"2 normal": "medium",
			"3 high":   "high",
		},
		AssigneeMap:          map[string]string{},
		MatchAssigneeByEmail: true,
		InternalNotes:        ticketsync.InternalKeep,
	}
}

func (c *Connector) DefaultSettings() map[string]any {
	return map[string]any{
		"group":                 "Users",
		"default_customer":      "",
		"link_field":            "",
		"sync_attachments":      true,
		"import_new":            false,
		"poll_interval_seconds": 300,
		"tls_verify":            true,
	}
}

func (c *Connector) Validate(conn *ticketsync.Connection, secrets map[string]string) error {
	if strings.TrimSpace(secrets["api_token"]) == "" {
		return ticketsync.Invalid("secrets.api_token", "Enter a Zammad API token.")
	}
	group := settingString(conn.Settings, "group")
	if group == "" {
		return ticketsync.Invalid("settings.group", "Enter the Zammad group name for synced tickets.")
	}
	if len([]rune(group)) > 120 || strings.ContainsAny(group, "\r\n\x00") {
		return ticketsync.Invalid("settings.group", "The Zammad group name is not valid.")
	}
	if cust := settingString(conn.Settings, "default_customer"); cust != "" {
		if a, err := mail.ParseAddress(cust); err != nil || a.Name != "" || !strings.EqualFold(a.Address, cust) {
			return ticketsync.Invalid("settings.default_customer", "Enter a valid email address for the default customer.")
		}
	}
	if field := settingString(conn.Settings, "link_field"); field != "" && !linkFieldPattern.MatchString(field) {
		return ticketsync.Invalid("settings.link_field", "Use only letters, digits and underscores for the custom link field name.")
	}
	return nil
}

func (c *Connector) TicketURL(conn *ticketsync.Connection, remoteID string) string {
	return strings.TrimRight(conn.URL, "/") + "/#ticket/zoom/" + url.PathEscape(remoteID)
}

func settingString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func settingBool(m map[string]any, key string, fallback bool) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return fallback
}
