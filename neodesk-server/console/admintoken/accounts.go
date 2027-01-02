package admintoken

// The accounts a token created: through the users API or SCIM, with the
// token. The console notes each under token_account_<token>_<user id> in
// server_config, as it notes the computers a token let in (admissions.go).
// The end of a token leaves them: whether they go with it is the admin's
// call, so the token list, the revoke dialog and the audit entry of the
// end name them.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

const accountPrefix = "token_account_"

// Account is an account a token created that the console still has.
type Account struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	At       string `json:"at"`
}

// NoteAccount records that the token created the account userID. A
// request without a token ("") records nothing.
func (s *Service) NoteAccount(ctx context.Context, token string, userID int64) error {
	if token == "" || userID <= 0 {
		return nil
	}
	if ok, err := hasTable(ctx, s.db, "server_config"); err != nil || !ok {
		return err
	}
	data, err := json.Marshal(notedAccount{Token: token, UserID: userID, At: httpx.ISOTime(s.now())})
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		accountPrefix+token+"_"+strconv.FormatInt(userID, 10), string(data)); err != nil {
		return fmt.Errorf("note an account made with a token: %w", err)
	}
	return nil
}

// notedAccount is an account as server_config keeps it.
type notedAccount struct {
	Token  string `json:"token"`
	UserID int64  `json:"user_id"`
	At     string `json:"at"`
}

// Accounts lists the accounts the tokens ids created that the console
// still has, by name.
func (s *Service) Accounts(ctx context.Context, ids []string) (map[string][]Account, error) {
	out := map[string][]Account{}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	if len(want) == 0 {
		return out, nil
	}
	if ok, err := hasTable(ctx, s.db, "server_config"); err != nil || !ok {
		return out, err
	}
	rows, err := s.db.Query(ctx, `SELECT value FROM server_config WHERE key LIKE 'token\_account\_%' ESCAPE '\'`)
	if err != nil {
		return nil, fmt.Errorf("read the accounts made with tokens: %w", err)
	}
	var found []notedAccount
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		var n notedAccount
		if json.Unmarshal([]byte(raw), &n) == nil && want[n.Token] && n.UserID > 0 {
			found = append(found, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// An account deleted since is no longer listed
	names, err := s.usernames(ctx, found)
	if err != nil {
		return nil, err
	}
	for _, n := range found {
		if name, ok := names[n.UserID]; ok {
			out[n.Token] = append(out[n.Token], Account{ID: n.UserID, Username: name, At: n.At})
		}
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool {
			if a, b := strings.ToLower(list[i].Username), strings.ToLower(list[j].Username); a != b {
				return a < b
			}
			return list[i].ID < list[j].ID
		})
	}
	return out, nil
}

// usernames looks up the names of the noted accounts the console still
// has, a few hundred ids per query.
func (s *Service) usernames(ctx context.Context, notes []notedAccount) (map[int64]string, error) {
	out := map[int64]string{}
	seen := map[int64]bool{}
	var ids []any
	for _, n := range notes {
		if !seen[n.UserID] {
			seen[n.UserID] = true
			ids = append(ids, n.UserID)
		}
	}
	for len(ids) > 0 {
		part := ids[:min(len(ids), 500)]
		ids = ids[len(part):]
		rows, err := s.db.Query(ctx, `SELECT id, username FROM users WHERE id IN (?`+strings.Repeat(", ?", len(part)-1)+`)`, part...)
		if err != nil {
			return nil, fmt.Errorf("read the accounts made with tokens: %w", err)
		}
		for rows.Next() {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = name
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ForgetAccount removes the notes of the account userID, which is being
// deleted: the notes don't pile up, and an id handed out again doesn't
// inherit them.
func (s *Service) ForgetAccount(ctx context.Context, userID int64) error {
	if userID <= 0 {
		return nil
	}
	if ok, err := hasTable(ctx, s.db, "server_config"); err != nil || !ok {
		return err
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM server_config WHERE key LIKE ? ESCAPE '\'`,
		`token\_account\_%\_`+strconv.FormatInt(userID, 10)); err != nil {
		return fmt.Errorf("forget the token of a deleted account: %w", err)
	}
	return nil
}

// accountNames is the accounts' names for the audit log: "alice, bob".
func accountNames(list []Account) string {
	names := make([]string, 0, len(list))
	for _, a := range list {
		names = append(names, a.Username)
	}
	return strings.Join(names, ", ")
}

// AccountToken is the token that created an account, as the account's page
// names it.
type AccountToken struct {
	// ID is the token's public id and Hint how lists show it ("ndt_<id>_…").
	ID   string `json:"id"`
	Hint string `json:"hint"`
	// Name is the token's name, "" when the token is deleted.
	Name string `json:"name"`
	// At is when the account was created with it (RFC 3339, UTC).
	At string `json:"at"`
	// State is "active", "expired", "revoked", or "deleted" when the
	// console no longer has the token.
	State string `json:"state"`
}

// CreatedBy is the token that created the account userID, nil when the
// console noted none.
func (s *Service) CreatedBy(ctx context.Context, userID int64) (*AccountToken, error) {
	if userID <= 0 {
		return nil, nil
	}
	if ok, err := hasTable(ctx, s.db, "server_config"); err != nil || !ok {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT value FROM server_config WHERE key LIKE ? ESCAPE '\'`,
		`token\_account\_%\_`+strconv.FormatInt(userID, 10))
	if err != nil {
		return nil, fmt.Errorf("read the token of an account: %w", err)
	}
	var found *notedAccount
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		var n notedAccount
		if json.Unmarshal([]byte(raw), &n) == nil && n.UserID == userID && n.Token != "" && (found == nil || n.At < found.At) {
			found = &n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if found == nil {
		return nil, nil
	}
	out := &AccountToken{ID: found.Token, Hint: Prefix + found.Token + "_…", At: found.At, State: "deleted"}
	tok, err := s.Get(ctx, found.Token)
	if err != nil {
		return nil, err
	}
	if tok != nil {
		out.Name, out.State = tok.Name, tok.State(s.now())
	}
	return out, nil
}
