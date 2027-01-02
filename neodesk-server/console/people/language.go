package people

import (
	"context"
	"fmt"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The language the browser of an account's person asked for at the last
// sign-in (i18n.Bundle.BrowserLanguage), kept in account_profile. Mails to
// an account that never picked a language are written in it (#389); once
// the person picks one, the picked one counts.

// SetBrowserLanguage keeps the language the browser asked for at a
// sign-in. An empty code changes nothing: the last one known stays.
func SetBrowserLanguage(ctx context.Context, q store.Querier, userID int64, code string) error {
	if code == "" {
		return nil
	}
	_, err := q.Exec(ctx, `INSERT INTO account_profile (user_id, browser_language) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET browser_language = excluded.browser_language`, userID, code)
	if err != nil {
		return fmt.Errorf("account profile: write the browser language of %d: %w", userID, err)
	}
	return nil
}

// BrowserLanguage is the language the account's browser asked for at the
// last sign-in, "" for none. A database without the table has none.
func BrowserLanguage(ctx context.Context, q store.Querier, userID int64) string {
	if q == nil {
		return ""
	}
	var code string
	if err := q.QueryRow(ctx, `SELECT browser_language FROM account_profile WHERE user_id = ?`, userID).Scan(&code); err != nil {
		return ""
	}
	return strings.TrimSpace(code)
}

// MailLanguage is the language to write a mail to the account in, before
// the caller checks that the console has it: the language the person
// picked (preferred, "" for none), else the one their browser asked for
// at the last sign-in, else "" for the console's default.
func MailLanguage(ctx context.Context, q store.Querier, userID int64, preferred string) string {
	if preferred = strings.TrimSpace(preferred); preferred != "" {
		return preferred
	}
	return BrowserLanguage(ctx, q, userID)
}
