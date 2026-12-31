package authn

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A single sign-on account belongs to one person at the provider
// (db.SignOnLink). The API server keeps the links of OpenID Connect, the
// console those of SAML.

// ErrLinkedToAnother is the error of a single sign-on whose account belongs
// to another person at the provider.
var ErrLinkedToAnother = errors.New("the account is linked to another id at the provider")

// linkedAccount returns the account of the person, nil when none is linked
// to them.
func linkedAccount(ctx context.Context, q store.Querier, link db.SignOnLink) (*Account, error) {
	if !link.Usable() {
		return nil, nil
	}
	a, err := scanAccount(store.SelectRow(ctx, q, `SELECT `+accountColumns+` FROM users WHERE sso_issuer = ? AND sso_subject = ?`, link.Provider, link.Subject))
	if err != nil {
		return nil, fmt.Errorf("load user by single sign-on: %w", err)
	}
	return a, nil
}

// SignOnLinkOf returns the link of an account, the zero one when it has
// none.
func SignOnLinkOf(ctx context.Context, q store.Querier, id int64) (link db.SignOnLink, err error) {
	err = q.QueryRow(ctx, `SELECT COALESCE(sso_issuer, ''), COALESCE(sso_subject, '') FROM users WHERE id = ?`, id).Scan(&link.Provider, &link.Subject)
	if err != nil {
		return db.SignOnLink{}, fmt.Errorf("load the single sign-on link of user %d: %w", id, err)
	}
	return link, nil
}

// linkSAML links the account a SAML sign-in found to its person. An account
// of somebody else is ErrLinkedToAnother. The link of an OpenID Connect
// sign-in to an account SCIM made stays. The sign-in goes on without a link
// when it can't be stored.
func (s *Service) linkSAML(ctx context.Context, user *Account, link db.SignOnLink) error {
	if !link.Usable() {
		return nil
	}
	was, err := SignOnLinkOf(ctx, s.db, user.ID.V)
	if err != nil {
		return err
	}
	if was == link || was.Usable() && !strings.HasPrefix(was.Provider, "saml ") {
		return nil
	}
	if !was.OfAnother(link) {
		res, err := s.db.Exec(ctx, `UPDATE users SET sso_issuer = ?, sso_subject = ? WHERE id = ? AND COALESCE(sso_issuer, '') = ? AND COALESCE(sso_subject, '') = ?`,
			link.Provider, link.Subject, user.ID.V, was.Provider, was.Subject)
		var n int64
		if err == nil {
			n, err = res.RowsAffected()
		}
		if err != nil {
			s.log.Warn("[SAML] The account is not linked to its person at the provider:", err.Error())
			return nil
		}
		if n > 0 {
			return nil
		}
		// Another sign-in linked it meanwhile
		if was, err = SignOnLinkOf(ctx, s.db, user.ID.V); err != nil {
			return err
		}
		if !was.OfAnother(link) {
			return nil
		}
	}
	s.log.Warn(fmt.Sprintf("[SAML] Sign-in refused: '%s' is linked to another id at the provider. If the account is this person's, clear its link under People, "+
		"or on the server with \"neodesk-server signon-address --clear-link ACCOUNT\"", logName(user.Username)))
	return ErrLinkedToAnother
}
