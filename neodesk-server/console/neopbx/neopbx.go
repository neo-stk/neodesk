// Package neopbx links the console to a NeoPBX phone system
// (neo-stk/neopbx). The two products stay separate and neither needs
// the other; the link is built from generic parts on both sides:
//
//   - NeoPBX's lookup provider "NeoDesk" asks this console who a phone
//     number belongs to (Contacts): the people with that phone number and
//     their computers, each with a link that opens a remote session here.
//   - Click to call: the console asks NeoPBX's call control API to make a
//     call for the signed-in person's extension (Client.Call).
//   - An incoming call: the console follows NeoPBX's events socket, or
//     reads its live call state every few seconds without one (StateCache);
//     the person whose phones a call rings at sees the caller and their
//     computers.
//
// The settings (the server's address and an API token of NeoPBX, sealed
// with the integrations' box and bound to the address's host) are one
// row of the settings table. Nothing here logs the token.
package neopbx

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// settingsKey is the settings row of the link.
const settingsKey = "neopbx_link"

// sealKind names the link's sealed values in the integrations' box.
const sealKind = "neopbx"

// Settings are the link's settings as stored.
type Settings struct {
	Enabled bool `json:"enabled"`
	// URL is the NeoPBX console's address, such as https://pbx.example.com.
	URL string `json:"url"`
	// Token is NeoPBX's API token, sealed.
	Token string `json:"token"`
	// Extensions maps a console account's id to an extension number at
	// NeoPBX.
	Extensions map[string]string `json:"extensions"`
	// MatchEmail lets an account without an entry in Extensions take the
	// extension of the NeoPBX account with its e-mail address (MatchEmail
	// in match.go). Off by default: it trusts everyone who may set an
	// account's address here, and the identity provider.
	MatchEmail bool `json:"match_email"`
}

// View is what the routes answer: the secrets only as set or not.
type View struct {
	Enabled    bool              `json:"enabled"`
	URL        string            `json:"url"`
	TokenSet   bool              `json:"token_set"`
	Extensions map[string]string `json:"extensions"`
	MatchEmail bool              `json:"match_email"`
}

// ViewOf is the answer for s.
func ViewOf(s Settings) View {
	ext := s.Extensions
	if ext == nil {
		ext = map[string]string{}
	}
	return View{Enabled: s.Enabled, URL: s.URL, TokenSet: s.Token != "", Extensions: ext, MatchEmail: s.MatchEmail}
}

// Load reads the settings; a server without them has the zero value.
func Load(ctx context.Context, db *store.DB) (Settings, error) {
	var raw sql.NullString
	err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", settingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !raw.Valid) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("neopbx: read settings: %w", err)
	}
	var s Settings
	if err := json.Unmarshal([]byte(raw.String), &s); err != nil {
		return Settings{}, fmt.Errorf("neopbx: settings: %w", err)
	}
	return s, nil
}

// Save stores the settings.
func Save(ctx context.Context, db *store.DB, s Settings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	now := db.Pick("datetime('now')", "NOW()")
	_, err = db.Exec(ctx, "INSERT INTO settings (key, value, updated_at) VALUES (?, ?, "+now+") "+
		"ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = "+now, settingsKey, string(b))
	if err != nil {
		return fmt.Errorf("neopbx: write settings: %w", err)
	}
	return nil
}

// Seal seals the link's token for its field, bound to the server's
// host: a token sealed for one address does not open for another.
func Seal(box *integrations.Box, field, host, value string) (string, error) {
	if box == nil {
		return "", integrations.ErrNoKey
	}
	return box.Seal(sealKind, strings.ToLower(host), field, value)
}

// Open opens a sealed secret of the link; "" for none.
func Open(box *integrations.Box, field, host, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if box == nil {
		return "", integrations.ErrNoKey
	}
	return box.Open(sealKind, strings.ToLower(host), field, sealed)
}

// Host is the host (with its port) of an address, in lower case; "" when
// it does not read.
func Host(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// SameServer reports whether two addresses lead to the same server: the
// same scheme, host and port.
func SameServer(a, b string) bool {
	scheme := func(raw string) string {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
			return u.Scheme
		}
		return ""
	}
	return Host(a) == Host(b) && scheme(a) == scheme(b)
}

// ErrAddress is an address that is not http or https with a host.
var ErrAddress = errors.New("neopbx: the address must be http or https with a host")

// CheckURL reads a NeoPBX console address: http or https, a host, no
// user, query or fragment. It answers it without a trailing slash.
func CheckURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", ErrAddress
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// ValidExtension reports whether an extension number reads: 1 to 15
// digits.
func ValidExtension(s string) bool {
	if s == "" || len(s) > 15 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
