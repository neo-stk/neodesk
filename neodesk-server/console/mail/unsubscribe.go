package mail

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The notifications a reader can turn off from the mail itself: each
// recurring notification mail carries List-Unsubscribe with a link that
// works without signing in (RFC 8058 one-click), and the footer names it.
const (
	NotifyChat  = "chat"  // someone waits in the chat
	NotifyAlert = "alert" // an alert rule fired
	NotifyHelp  = "help"  // a device asked for help
)

// notifyKinds are the kinds a link may name.
var notifyKinds = map[string]bool{NotifyChat: true, NotifyAlert: true, NotifyHelp: true}

// The settings rows: the key the links are signed with, made on first
// use, and the addresses that turned a kind off.
const (
	unsubscribeKeyRow = "mail_unsubscribe_key"
	unsubscribedRow   = "mail_unsubscribed"
)

// UnsubscribePath is the route of the links, below the console's address.
const UnsubscribePath = "/mail/unsubscribe"

var errNoDatabase = errors.New("no database")

// unsubscribeKey is the signing key, made and stored when there is none.
// The key is always the stored one: of two consoles that make one at the
// same moment, both sign with the first.
func (s *Service) unsubscribeKey(ctx context.Context) ([]byte, error) {
	if s.opts.DB == nil {
		return nil, errNoDatabase
	}
	raw, _, err := getSetting(ctx, s.opts.DB, unsubscribeKeyRow)
	if err != nil {
		return nil, err
	}
	if key, ok := signingKey(raw); ok {
		return key, nil
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	// A value that is no key gives way, another console's key does not
	if _, err := s.opts.DB.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value WHERE settings.value = ?`,
		unsubscribeKeyRow, hex.EncodeToString(fresh), raw); err != nil {
		return nil, fmt.Errorf("write setting %s: %w", unsubscribeKeyRow, err)
	}
	if raw, _, err = getSetting(ctx, s.opts.DB, unsubscribeKeyRow); err != nil {
		return nil, err
	}
	key, ok := signingKey(raw)
	if !ok {
		return nil, fmt.Errorf("setting %s holds no key", unsubscribeKeyRow)
	}
	return key, nil
}

// signingKey reads a stored key; ok is false for a value that is none.
func signingKey(raw string) (key []byte, ok bool) {
	key, err := hex.DecodeString(raw)
	return key, err == nil && len(key) == 32
}

func normalAddress(addr string) string { return strings.ToLower(strings.TrimSpace(addr)) }

func sign(key []byte, payload string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// UnsubscribeToken is the token of a link that turns the kind off for
// the address: the kind and the address, signed.
func (s *Service) UnsubscribeToken(ctx context.Context, kind, addr string) (string, error) {
	if !notifyKinds[kind] {
		return "", ErrUnknownNotification
	}
	key, err := s.unsubscribeKey(ctx)
	if err != nil {
		return "", err
	}
	payload := kind + ":" + normalAddress(addr)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sign(key, payload), nil
}

// UnsubscribeURL is the link for the address, "" without the console's
// public address or a database.
func (s *Service) UnsubscribeURL(ctx context.Context, kind, addr string) string {
	base := s.GetPanelBaseURL()
	if base == "" {
		return ""
	}
	token, err := s.UnsubscribeToken(ctx, kind, addr)
	if err != nil {
		return ""
	}
	return base + UnsubscribePath + "?t=" + token
}

// ReadUnsubscribeToken checks a token and says what it turns off.
func (s *Service) ReadUnsubscribeToken(ctx context.Context, token string) (kind, addr string, ok bool) {
	body, mac, found := strings.Cut(token, ".")
	if !found {
		return "", "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", "", false
	}
	key, err := s.unsubscribeKey(ctx)
	if err != nil || !hmac.Equal([]byte(sign(key, string(payload))), []byte(mac)) {
		return "", "", false
	}
	kind, addr, found = strings.Cut(string(payload), ":")
	if !found || !notifyKinds[kind] || addr == "" {
		return "", "", false
	}
	return kind, addr, true
}

// unsubscribed reads the addresses that turned each kind off.
func (s *Service) unsubscribed(ctx context.Context) (map[string][]string, error) {
	if s.opts.DB == nil {
		return map[string][]string{}, nil
	}
	raw, ok, err := getSetting(ctx, s.opts.DB, unsubscribedRow)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string][]string{}, nil
	}
	return parseUnsubscribed(raw)
}

func parseUnsubscribed(raw string) (map[string][]string, error) {
	out := map[string][]string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("read setting %s: %w", unsubscribedRow, err)
	}
	return out, nil
}

// Unsubscribed reports whether the address turned the kind off. The error
// is a list that can't be read: nobody may be mailed on it.
func (s *Service) Unsubscribed(ctx context.Context, kind, addr string) (bool, error) {
	all, err := s.unsubscribed(ctx)
	return slices.Contains(all[kind], normalAddress(addr)), err
}

// ErrUnknownNotification refuses a kind of notification there is none of.
var ErrUnknownNotification = errors.New("unknown notification")

// SetUnsubscribed turns the kind off (off true) or on again for the
// address. The list is read and written in one transaction that holds its
// row, so of two changes at once, also on two consoles, none is lost.
func (s *Service) SetUnsubscribed(ctx context.Context, kind, addr string, off bool) error {
	if !notifyKinds[kind] {
		return ErrUnknownNotification
	}
	if s.opts.DB == nil {
		return errNoDatabase
	}
	return s.opts.DB.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, '{}') ON CONFLICT(key) DO NOTHING", unsubscribedRow); err != nil {
			return fmt.Errorf("write setting %s: %w", unsubscribedRow, err)
		}
		var raw string
		if err := tx.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?"+tx.Pick("", " FOR UPDATE"), unsubscribedRow).Scan(&raw); err != nil {
			return fmt.Errorf("read setting %s: %w", unsubscribedRow, err)
		}
		all, err := parseUnsubscribed(raw)
		if err != nil {
			return err
		}
		addr := normalAddress(addr)
		list := slices.DeleteFunc(all[kind], func(a string) bool { return a == addr })
		if off {
			list = append(list, addr)
			slices.Sort(list)
		}
		all[kind] = list
		text, err := json.Marshal(all)
		if err != nil {
			return err
		}
		return store.SetSetting(ctx, tx, unsubscribedRow, string(text))
	})
}

// UnsubscribedList is every address that turned a kind off, by kind.
func (s *Service) UnsubscribedList(ctx context.Context) (map[string][]string, error) {
	all, err := s.unsubscribed(ctx)
	if err != nil {
		return nil, err
	}
	for kind := range notifyKinds {
		if all[kind] == nil {
			all[kind] = []string{}
		}
	}
	return all, nil
}
