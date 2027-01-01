package onboard

// The offer to keep NeoDesk Companion on the computer after quick support.
// An admin turns it on or off in the console (Settings, Quick support; on
// until changed); while it is on, the redeem answer of a quick support
// session carries a one-time admission the API server makes
// (api/companion_admission.go), with which the installed Companion
// enrolls in managed or locked mode without a join request. Wire format:
// routes/onboard/PROTOCOL.md.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// CompanionOfferKey is the settings row of the switch: "0" off, anything
// else (or no row) on. OldCompanionOfferKey is its name from before the
// rename of the app, read while the new row is not there.
const (
	CompanionOfferKey    = "quick_support_companion_offer"
	OldCompanionOfferKey = "quick_support_receiver_offer"
)

// LoadCompanionOffer reads whether quick support offers to keep the
// Companion; never saved, it does.
func LoadCompanionOffer(ctx context.Context, q store.Querier) (bool, error) {
	for _, key := range []string{CompanionOfferKey, OldCompanionOfferKey} {
		var raw sql.NullString
		err := q.QueryRow(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read the Companion offer: %w", err)
		}
		return !raw.Valid || raw.String != "0", nil
	}
	return true, nil
}

// SaveCompanionOffer stores the switch under the new name and drops the
// row of the old one in one transaction, so both changes commit together
// or neither does. A failed statement leaves the old value. When
// PostgreSQL loses the acknowledgement of the commit the result is
// unknown, and the route answers it as a server error, not as busy.
func SaveCompanionOffer(ctx context.Context, db *store.DB, on bool) error {
	value := "0"
	if on {
		value = "1"
	}
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if err := saveSetting(ctx, tx, CompanionOfferKey, value); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM settings WHERE key = ?`, OldCompanionOfferKey)
		return err
	})
	if err != nil {
		return fmt.Errorf("store the Companion offer: %w", err)
	}
	return nil
}

// Admission is a one-time admission of a quick support session and when
// it stops working (RFC 3339).
type Admission struct {
	Secret    string
	ExpiresAt string
}

// Admission asks the API server for an admission of the session.
func (c *Codes) Admission(ctx context.Context, sessionID string) (Admission, error) {
	resp, err := c.api.Request(ctx, http.MethodPost, "/onboard/admissions",
		goapi.Body(map[string]string{"session": sessionID}), goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return Admission{}, fmt.Errorf("make an admission: %w", err)
	}
	var out struct {
		Success   bool   `json:"success"`
		Admission string `json:"admission"`
		ExpiresAt string `json:"expires_at"`
		Error     string `json:"error"`
	}
	if err := resp.Decode(&out); err != nil {
		return Admission{}, fmt.Errorf("make an admission: answer %d is no JSON: %w", resp.Status, err)
	}
	if resp.Status != http.StatusOK || !out.Success || out.Admission == "" {
		return Admission{}, fmt.Errorf("make an admission: the API server answered %d %s", resp.Status, out.Error)
	}
	return Admission{Secret: out.Admission, ExpiresAt: out.ExpiresAt}, nil
}
