package authn

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"

	"github.com/google/uuid"
)

// AssignmentError is a reference to an account that names none; its text
// is what the client API answered.
type AssignmentError struct{ Text string }

func (e AssignmentError) Error() string { return e.Text }

// ResolveUserAssignmentKey is resolveUserAssignmentKey of the client API's
// strategies: the guid of the account whose guid, name or id is ref
// (trimmed), in this order. An account without a guid gets a random one.
func (s *Service) ResolveUserAssignmentKey(ctx context.Context, ref string) (string, error) {
	key := httpx.TrimJS(ref)
	if key == "" {
		return "", AssignmentError{Text: "empty user reference"}
	}
	id, guid, err := store.UserOfReference(ctx, s.db, key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", AssignmentError{Text: "user not found"}
	}
	if err != nil {
		return "", fmt.Errorf("resolve user %q: %w", key, err)
	}
	if guid != "" {
		return guid, nil
	}
	guid, err = randomUUID()
	if err != nil {
		return "", err
	}
	if _, err := s.db.Exec(ctx, `UPDATE users SET guid = ? WHERE id = ?`, guid, id); err != nil {
		return "", fmt.Errorf("give user %d a guid: %w", id, err)
	}
	return guid, nil
}

// randomUUID is crypto.randomUUID: a version 4 UUID in lower case.
func randomUUID() (string, error) {
	id, err := uuid.NewRandom()
	return id.String(), err
}
