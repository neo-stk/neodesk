package users

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// Provisioning is what SCIM provisioning (console/routes/scim) does to an
// account, with the users routes' own code, so an account a provider
// deactivates or deletes ends the same way as one an administrator
// disables or deletes on the Users page.
type Provisioning struct{ h *handlers }

// NewProvisioning returns the account steps for SCIM.
func NewProvisioning(d *kit.Deps) *Provisioning { return &Provisioning{h: newHandlers(d)} }

// ErrLastSuperAdmin refuses to deactivate or delete the last Super admin
// that can sign in.
var ErrLastSuperAdmin = errors.New("the last Super admin that can sign in stays")

// ErrNotYours refuses an account of a role the token's account may not
// change, as the Users page does.
var ErrNotYours = errors.New("the token's account may not change this account")

// ErrNoAccount is an id without an account.
var ErrNoAccount = errors.New("no such account")

func (p *Provisioning) load(r *http.Request, id int64) (*account, error) {
	user, err := accountByID(r.Context(), p.h.d.Store, float64(id))
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrNoAccount
	}
	// The rule of the Users page for the token's account, as its browser
	// session meets it: it may give the account's role. The stricter rule
	// for tokens that hold fewer permissions than their account is about
	// handing out roles, which SCIM never does, so the check runs without
	// the token
	ok, err := p.h.d.Access.MayChangeAccount(context.Background(), kit.UserID(r), kit.UserRole(r),
		access.PolicyUser{ID: user.ID.V, Role: user.role()})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotYours
	}
	return user, nil
}

// MayChange answers ErrNotYours for an account of a role the token's
// account may not change, and ErrNoAccount for an id without one: SCIM
// asks it before any change, its profile included.
func (p *Provisioning) MayChange(r *http.Request, id int64) error {
	_, err := p.load(r, id)
	return err
}

// MayChangeMembers answers ErrNotYours unless the token's account may
// change every one of the accounts, as the user groups page asks for the
// members of a group: a membership brings and lifts limits and opens
// folders, so nobody changes their own or that of an account of a role
// they may not give. The check runs without the token, as in load. An id
// without an account is left to SCIM's own check. names are the accounts'
// names, for the audit log.
func (p *Provisioning) MayChangeMembers(r *http.Request, ids []int64) (names []string, err error) {
	for _, id := range ids {
		user, err := accountByID(r.Context(), p.h.d.Store, float64(id))
		if err != nil {
			return nil, err
		}
		if user == nil {
			continue
		}
		ok, err := p.h.d.Access.MayGiveRole(context.Background(), kit.UserRole(r), user.role())
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotYours
		}
		names = append(names, user.username())
	}
	return names, nil
}

// SetActive enables or disables the account as Disable account does:
// disabling ends its console sessions and client sign-ins at once, and
// here also revokes its API tokens, so an account the provider turned
// off keeps no way in when it is turned on again. The audit entry is the
// usual user_disabled or user_enabled.
func (p *Provisioning) SetActive(r *http.Request, id int64, active bool) error {
	user, err := p.load(r, id)
	if err != nil {
		return err
	}
	if user.Disabled.True() == !active {
		return nil
	}
	if !active {
		last, err := isLastSuperAdmin(r.Context(), p.h.d.Store, id, user.role(), time.Now())
		if err != nil {
			return err
		}
		if last {
			return ErrLastSuperAdmin
		}
		if err := p.revokeTokens(r, id); err != nil {
			return err
		}
	}
	return p.h.setDisabled(r, user, !active)
}

// revokeTokens revokes the account's API tokens.
func (p *Provisioning) revokeTokens(r *http.Request, id int64) error {
	if p.h.d.AdminTokens == nil {
		return nil
	}
	tokens, err := p.h.d.AdminTokens.List(r.Context(), id)
	if err != nil {
		return err
	}
	for _, tok := range tokens {
		if tok.RevokedAt.IsZero() {
			if _, err := p.h.d.AdminTokens.Revoke(r.Context(), tok.ID, kit.UserName(r)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Delete deletes the account as Delete on the Users page does, without a
// hand-over: what points at it goes, its sessions and tokens end, and the
// audit log keeps its history (user_deleted).
func (p *Provisioning) Delete(r *http.Request, id int64) error {
	user, err := p.load(r, id)
	if err != nil {
		return err
	}
	last, err := isLastSuperAdmin(r.Context(), p.h.d.Store, id, user.role(), time.Now())
	if err != nil {
		return err
	}
	if last {
		return ErrLastSuperAdmin
	}
	return p.h.deleteChecked(r, user, nil)
}
