package securityalerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// DepsMailer is the console's Mailer: the mail service, the languages and
// the accounts of d, read at every mail as the security notices read them.
func DepsMailer(d *kit.Deps) Mailer { return depsMailer{d} }

type depsMailer struct{ d *kit.Deps }

func (m depsMailer) Ready(ctx context.Context) bool {
	return m.d.Mail != nil && m.d.Mail.LoadSMTPConfig(ctx) != nil
}

func (m depsMailer) Send(ctx context.Context, to string, msg brandmail.Mail) error {
	_, err := m.d.Mail.SendEmail(ctx, mail.Email{To: []string{to}, Mail: msg})
	return err
}

func (m depsMailer) BaseURL() string {
	return strings.TrimRight(m.d.Mail.GetPanelBaseURL(), "/")
}

func (m depsMailer) ServerName(ctx context.Context) string {
	return m.d.Mail.Branding(ctx).Name()
}

func (m depsMailer) AlertEmail(ctx context.Context) string {
	address, err := m.d.Mail.GetAlertEmail(ctx)
	if err != nil {
		return ""
	}
	return address
}

func (m depsMailer) Reader(ctx context.Context, userID int64) (brandmail.Translate, string) {
	if userID == 0 {
		return DefaultTexts(m.d)()
	}
	t, lang, _ := securitymail.ReaderOf(ctx, m.d, userID)
	return t, lang
}

// DefaultTexts gives the texts of the console's default language.
func DefaultTexts(d *kit.Deps) func() (brandmail.Translate, string) {
	return func() (brandmail.Translate, string) {
		lang := ""
		if d.I18n != nil && d.I18n.Bundle != nil {
			lang = d.I18n.Bundle.DefaultLang
		}
		return securitymail.Translator(d, lang), lang
	}
}

// PeersSince returns the devices of the server's peers table registered
// since a time, not deleted and not a quick support session's temporary
// device: the label is the device's name, the detail its ID, and the key
// its ID and the time it registered, so a device that is removed and
// registers again later is new again.
func PeersSince(db *store.DB) func(ctx context.Context, since time.Time) ([]Item, error) {
	return func(ctx context.Context, since time.Time) ([]Item, error) {
		query := db.Pick(
			`SELECT id, COALESCE(hostname, ''), datetime(created_at) FROM peers
				WHERE COALESCE(soft_deleted, 0) = 0 AND COALESCE(device_type, '') <> '`+quickSupportType+`'
				AND datetime(created_at) >= ? ORDER BY datetime(created_at), id`,
			`SELECT id, hostname, to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS') FROM peers
				WHERE NOT soft_deleted AND COALESCE(device_type, '') <> '`+quickSupportType+`'
				AND created_at >= CAST(? AS TIMESTAMPTZ) ORDER BY created_at, id`)
		param := since.UTC().Format("2006-01-02 15:04:05")
		if db.IsPostgres() {
			param += "+00"
		}
		rows, err := db.Query(ctx, query, param)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Item
		for rows.Next() {
			var id, hostname string
			var created sql.NullString
			if err := rows.Scan(&id, &hostname, &created); err != nil {
				return nil, err
			}
			out = append(out, Item{Key: id + "@" + created.String, Label: strings.TrimSpace(hostname), Detail: id})
		}
		return out, rows.Err()
	}
}

// quickSupportType is the device_type of a quick support session's
// temporary device (api: onboardDeviceType).
const quickSupportType = "quick_support"

// ApprovedJoins reports whether an admin approved the device's join
// request: the enrollment queue's decision (server_config
// enrollment_decision_<id>, status approved), or an approved LAN
// registration. A table that is missing approves nothing.
func ApprovedJoins(db *store.DB) func(ctx context.Context, deviceID string) bool {
	return func(ctx context.Context, deviceID string) bool {
		var raw string
		if err := db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, "enrollment_decision_"+deviceID).Scan(&raw); err == nil {
			var decision struct {
				Status string `json:"status"`
			}
			if json.Unmarshal([]byte(raw), &decision) == nil && decision.Status == "approved" {
				return true
			}
		}
		var n int64
		err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pending_registrations WHERE device_id = ? AND status = 'approved'`, deviceID).Scan(&n)
		return err == nil && n > 0
	}
}

// JoinRequestsOf turns the entries of the Join requests list
// (registrations.Service.Notifications) into items: the label is the
// device's name, the detail its ID, the key the entry's id, and the time
// its created_at.
func JoinRequestsOf(list func(ctx context.Context) []*goapi.Object) func(ctx context.Context) ([]Item, error) {
	return func(ctx context.Context) ([]Item, error) {
		var out []Item
		for _, entry := range list(ctx) {
			id, _ := entry.Get("id").(string)
			device, _ := entry.Get("device_id").(string)
			if id == "" || device == "" {
				continue
			}
			name, _ := entry.Get("hostname").(string)
			it := Item{Key: id, Label: strings.TrimSpace(name), Detail: device}
			if created, ok := entry.Get("created_at").(string); ok {
				if at, err := time.Parse(time.RFC3339Nano, created); err == nil {
					it.At = at
				}
			}
			out = append(out, it)
		}
		return out, nil
	}
}
