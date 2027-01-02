package console

import (
	"context"
	"database/sql"
	"errors"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/logging"
)

// decideTokenFullness marks the API tokens made before tokens were marked
// full or not (admintoken.Service.DecideFullness): a token that holds
// every permission its account holds, apart from the ones that came after
// 3.6.0, is full. A token whose account's permissions cannot be looked up
// stays unmarked, which counts as not full, and is looked at again at the
// next start.
func (s *Server) decideTokenFullness(ctx context.Context) {
	full, err := s.tokens.DecideFullness(ctx, s.accountHolds, auth.AllPermissions)
	if full > 0 {
		logging.Logf("console", "[API tokens] marked %d tokens from before 4.0 as full: they carry every permission their account had", full)
	}
	if err != nil {
		logging.Logf("console", "WARN: API tokens from before 4.0 not marked yet, they count as not full until the next start: %v", err)
	}
}

// accountHolds is what the account with the id holds now, by its role
// with the role's overrides, as a request of it would see. An account that
// is gone or has no role holds nothing.
func (s *Server) accountHolds(ctx context.Context, userID int64) (func(string) bool, error) {
	var role sql.NullString
	err := s.deps.Store.QueryRow(ctx, `SELECT role FROM users WHERE id = ?`, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && role.String == "" {
		return func(string) bool { return false }, nil
	}
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, p := range auth.AllPermissions {
		ok, err := s.deps.Access.RoleHasEffectivePermission(ctx, role.String, p)
		if err != nil {
			return nil, err
		}
		held[p] = ok
	}
	return func(p string) bool { return held[p] }, nil
}
