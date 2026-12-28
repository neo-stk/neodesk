package db

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SignOnLink says which person at which provider a single sign-on account
// belongs to (users.sso_issuer and users.sso_subject, NULL for an account
// that has not signed in since the columns came). A person has one account,
// and an account one person. The name and the address of either can change.
type SignOnLink struct {
	// Provider names the provider as it is set up here: the protocol, the
	// issuer and this server's client there (auth.OIDCResult.Provider,
	// saml.Identity.Provider). A provider set up anew is another one, whose
	// links start over: it can know its people by other subjects.
	Provider string
	// Subject is the provider's own id of the person.
	Subject string
}

// signOnLinkIndex keeps one account per person. Accounts without a link are
// NULL in both columns, which the index leaves alone.
const signOnLinkIndex = `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_sso ON users(sso_issuer, sso_subject)`

// maxSignOnLink is the longest link that is stored. OpenID Connect allows a
// subject 255 characters, and an index entry has its limit.
const maxSignOnLink = 1000

// Usable reports whether the link names a person.
func (l SignOnLink) Usable() bool {
	return l.Provider != "" && l.Subject != "" && len(l.Provider)+len(l.Subject) <= maxSignOnLink
}

// OfAnother reports whether the account with this link belongs to somebody
// else than the person of other, at the same provider. A link to another
// provider says nothing about them.
func (l SignOnLink) OfAnother(other SignOnLink) bool {
	return l.Usable() && other.Usable() && l.Provider == other.Provider && l.Subject != other.Subject
}

// columns are the values of the two columns.
func (l SignOnLink) columns() (issuer, subject any) {
	if l == (SignOnLink{}) {
		return nil, nil
	}
	return l.Provider, l.Subject
}

// UserBySignOn returns the account of the person, nil when none is linked
// to them.
func (s *SQLiteDB) UserBySignOn(link SignOnLink) (*User, error) {
	if !link.Usable() {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, err := scanUserSQLite(s.db.QueryRow(`SELECT `+userSelectCols+` FROM users WHERE sso_issuer = ? AND sso_subject = ?`, link.Provider, link.Subject))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("db: UserBySignOn: %w", err)
	}
	return u, nil
}

// UserBySignOn returns the account of the person, nil when none is linked
// to them.
func (pg *PostgresDB) UserBySignOn(link SignOnLink) (*User, error) {
	if !link.Usable() {
		return nil, nil
	}
	u, err := scanUser(pg.pool.QueryRow(pg.ctx, `SELECT `+userSelectColsPG+` FROM users WHERE sso_issuer = $1 AND sso_subject = $2`, link.Provider, link.Subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("db: UserBySignOn: %w", err)
	}
	return u, nil
}

// LinkSignOn gives the account the link in place of the one it was read
// with, and reports whether it still had that one.
func (s *SQLiteDB) LinkSignOn(id int64, was, link SignOnLink) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	issuer, subject := link.columns()
	res, err := s.db.Exec(`UPDATE users SET sso_issuer = ?, sso_subject = ?
		WHERE id = ? AND COALESCE(sso_issuer, '') = ? AND COALESCE(sso_subject, '') = ?`, issuer, subject, id, was.Provider, was.Subject)
	if err != nil {
		return false, fmt.Errorf("db: LinkSignOn: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// LinkSignOn gives the account the link in place of the one it was read
// with, and reports whether it still had that one.
func (pg *PostgresDB) LinkSignOn(id int64, was, link SignOnLink) (bool, error) {
	issuer, subject := link.columns()
	tag, err := pg.pool.Exec(pg.ctx, `UPDATE users SET sso_issuer = $1, sso_subject = $2
		WHERE id = $3 AND COALESCE(sso_issuer, '') = $4 AND COALESCE(sso_subject, '') = $5`, issuer, subject, id, was.Provider, was.Subject)
	if err != nil {
		return false, fmt.Errorf("db: LinkSignOn: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
