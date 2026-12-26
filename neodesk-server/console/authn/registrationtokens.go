package authn

import (
	"context"
	"fmt"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// NoteRegistrationToken is the note of a device token the console's device
// registration (POST /api/nd/register) issued.
const NoteRegistrationToken = "Issued at the device registration"

// registrationTokensKey is the server setting that says when
// EndRegistrationTokens ran.
const registrationTokensKey = "registration_tokens_checked_at"

// unadmittedTokens are the live tokens of the device registration whose
// device has no admission: the server holds no key of it, no other token was
// ever made for it (a token of an administrator, an invite, an approval, an
// enrollment), no registration of it was approved and no agent template
// admitted it. An approved join request alone doesn't count.
const unadmittedTokens = `SELECT t.id, t.peer_id FROM device_tokens t
	WHERE t.created_by = ? AND t.note = ? AND t.status NOT IN ('revoked', 'expired')
	AND NOT EXISTS (SELECT 1 FROM peers p WHERE p.id = t.peer_id AND (length(p.pk) > 0
		OR EXISTS (SELECT 1 FROM server_config c WHERE c.key = 'device_public_key_' || p.id AND c.value <> '')))
	AND NOT EXISTS (SELECT 1 FROM device_tokens o WHERE o.peer_id IN (t.peer_id, 'deploy:' || t.peer_id)
		AND (COALESCE(o.created_by, '') <> t.created_by OR COALESCE(o.note, '') <> t.note))
	AND NOT EXISTS (SELECT 1 FROM pending_registrations r WHERE r.device_id = t.peer_id AND r.status = 'approved')
	AND NOT EXISTS (SELECT 1 FROM agent_templates a WHERE a.enrolled_device_id = t.peer_id)
	ORDER BY t.id`

// EndRegistrationTokens goes once per installation through the tokens of the
// device registration. With revoke it ends the unadmittedTokens and returns
// their devices; without, as in open mode, all stay. The first call that gets
// through notes that it ran, and every later one, also on another instance,
// does nothing.
func (s *Service) EndRegistrationTokens(ctx context.Context, revoke bool) ([]string, error) {
	// Read first: every later start finds the note and writes nothing
	if ran, err := s.db.Exists(ctx, `SELECT 1 FROM server_config WHERE key = ?`, registrationTokensKey); err != nil || ran {
		return nil, err
	}
	var devices []string
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`,
			registrationTokensKey, httpx.ISOTime(time.Now()))
		if err != nil {
			return fmt.Errorf("note the check of the registration's tokens: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 || !revoke {
			return err
		}
		type token struct {
			id     int64
			device string
		}
		var tokens []token
		rows, err := tx.Query(ctx, unadmittedTokens, ServerDeviceTokenCreator, NoteRegistrationToken)
		if err != nil {
			return fmt.Errorf("list the registration's tokens: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var t token
			if err := rows.Scan(&t.id, &t.device); err != nil {
				return fmt.Errorf("list the registration's tokens: %w", err)
			}
			tokens = append(tokens, t)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("list the registration's tokens: %w", err)
		}
		rows.Close()
		for _, t := range tokens {
			if _, err := tx.Exec(ctx, `UPDATE device_tokens SET status = 'revoked', revoked_at = `+store.NowSQL(tx.Dialect())+` WHERE id = ?`, t.id); err != nil {
				return fmt.Errorf("revoke a token of %s: %w", t.device, err)
			}
			devices = append(devices, t.device)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if f, _ := s.onDeviceTokensRevoked.Load().(func(string)); f != nil {
		for _, device := range devices {
			f(device)
		}
	}
	return devices, nil
}
