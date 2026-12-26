package api

import (
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// errSignOnAddress refuses a single sign-on until its account has a
// confirmed email address.
const errSignOnAddress = "oidc_address"

// signOnHelp is what the server log tells an administrator to do about a
// refused single sign-on. The command also helps a server without its
// console and one where nobody can sign in. It shows no name and address
// to fill in: they come from outside and don't belong in a line somebody
// copies into a shell.
const signOnHelp = `If it is this person's, enter the address on the account under People, ` +
	`or on the server with "neodesk-server signon-address ACCOUNT ADDRESS"`

// oidcAccount finds the account of a single sign-on, or the name a new one
// gets (the account is nil then). On failure it returns an error code and,
// when it is about an account, the name of that account.
//
// A name the provider gave is the account's. Without one the verified email
// address decides: the person's account is the single sign-on account that
// belongs to this address, whatever it is named; oidcAccountOfSeveral
// decides when there are more. A new account is named like the address.
func (s *Server) oidcAccount(result *auth.OIDCResult, signup bool) (user *db.User, username, errCode string) {
	s.noteSignOn(result)
	if !result.NameFromAddress {
		user, err := s.db.GetUser(result.Username)
		if err != nil {
			log.Printf("[OIDC] DB error looking up user %s: %v", result.Username, err)
			return nil, "", "oidc_error"
		}
		return user, result.Username, ""
	}

	address := strings.TrimSpace(result.Email)
	named, err := s.oidcAccountsOf(address)
	switch {
	case err != nil:
		log.Printf("[OIDC] DB error looking up the account of %s: %v", address, err)
		return nil, "", "oidc_error"
	case len(named) == 1:
		user, errCode := s.oidcAccountNamed(named[0])
		if errCode != "" {
			return nil, "", errCode
		}
		return user, user.Username, ""
	case len(named) > 1:
		return s.oidcAccountOfSeveral(named, address)
	}

	// Nobody has the address. An account named like it may be this person's
	// all the same: one without an address, or with the one from before
	var unknown, other, taken *db.User
	for _, name := range []string{result.Username, address} {
		users, err := s.db.UsersNamed(name)
		if err != nil {
			log.Printf("[OIDC] DB error looking up user %s: %v", name, err)
			return nil, "", "oidc_error"
		}
		for _, u := range users {
			if name == address {
				taken = u
			}
			if !signsInWithOIDC(u) {
				continue
			}
			owner, err := s.db.SignOnAddress(u.ID)
			switch {
			case err != nil:
				log.Printf("[OIDC] Reading the address of user %s: %v", u.Username, err)
				return nil, "", "oidc_error"
			case owner == "":
				unknown = u
			default:
				other = u
			}
		}
	}

	switch {
	case unknown != nil:
		return s.oidcAccountWithoutAddress(unknown, address)
	case taken != nil && !signsInWithOIDC(taken):
		log.Printf("[OIDC] Refused sign-on as %q: the account signs in with %q", taken.Username, taken.AuthProvider)
		return nil, taken.Username, "username_collision"
	case taken != nil, other != nil && !signup:
		log.Printf("[OIDC] Refused sign-on of %q: the account %q has another email address. %s", address, other.Username, signOnHelp)
		return nil, other.Username, errSignOnAddress
	case other != nil:
		log.Printf("[OIDC] %q gets an account of their own: %q has another email address", address, other.Username)
	}
	return nil, address, ""
}

// oidcAccountsOf returns the names of the single sign-on accounts that
// belong to the address, sorted.
func (s *Server) oidcAccountsOf(address string) ([]string, error) {
	owners, err := s.db.SignOnAddresses()
	if err != nil {
		return nil, err
	}
	var names []string
	for name, owner := range owners {
		if owner != "" && auth.SameAddress(owner, address) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// oidcAccountOfSeveral decides between accounts that all have the address.
// A person SCIM provisioning made an account for can have a second one from
// OpenID Connect; they sign in to that one. Without exactly one account
// from OpenID Connect the sign-on is refused, and also while one of the
// accounts is disabled.
func (s *Server) oidcAccountOfSeveral(names []string, address string) (*db.User, string, string) {
	var own []*db.User
	for _, name := range names {
		user, errCode := s.oidcAccountNamed(name)
		if errCode != "" {
			return nil, "", errCode
		}
		if user.Disabled {
			log.Printf("[OIDC] Refused sign-on of %q: the accounts %q have this email address, and %q is disabled. If this person may sign in, enable it under People", address, names, user.Username)
			return nil, user.Username, "account_disabled"
		}
		if user.AuthProvider == db.AuthProviderOIDC {
			own = append(own, user)
		}
	}
	if len(own) != 1 {
		log.Printf("[OIDC] Refused sign-on of %q: the accounts %q have this email address. Leave it only on this person's, under People", address, names)
		return nil, names[0], errSignOnAddress
	}
	log.Printf("[OIDC] Sign-on of %q as %q, the only account from OpenID Connect among %q, which all have this email address", address, own[0].Username, names)
	return own[0], own[0].Username, ""
}

// oidcAccountNamed reads a single sign-on account by its name.
func (s *Server) oidcAccountNamed(name string) (*db.User, string) {
	user, err := s.db.GetUser(name)
	if err != nil {
		log.Printf("[OIDC] DB error looking up user %s: %v", name, err)
		return nil, "oidc_error"
	}
	if user == nil || !signsInWithOIDC(user) {
		log.Printf("[OIDC] The account %s was removed or changed during the sign-on", name)
		return nil, "oidc_error"
	}
	return user, ""
}

// oidcAccountWithoutAddress decides about a sign-on whose only account by
// name has no address to compare: it is refused until an administrator
// enters the address.
func (s *Server) oidcAccountWithoutAddress(user *db.User, address string) (*db.User, string, string) {
	log.Printf("[OIDC] Refused sign-on of %q: the account %q has no confirmed email address. %s. For all accounts without one: \"neodesk-server signon-address --domain DOMAIN --dry-run\"", address, user.Username, signOnHelp)
	return nil, user.Username, errSignOnAddress
}

// oidcSignOn is ensureOIDCUser for a sign-on that arrived with r. It writes
// a refusal to the audit log; it is no wrong password, so nothing counts it
// towards a lock.
func (s *Server) oidcSignOn(r *http.Request, result *auth.OIDCResult, cfg *auth.OIDCConfig, method string) (*db.User, string) {
	user, errCode := s.ensureOIDCUser(result, cfg)
	if errCode != "" && errCode != "oidc_error" {
		details := map[string]string{"method": method, "reason": errCode}
		if result.Email != "" {
			details["email"] = strings.TrimSpace(result.Email)
		}
		s.noteFailedSignIn(r.Context(), s.signInIP(r), result.Account, details)
	}
	return user, errCode
}

// signsInWithOIDC reports whether OpenID Connect signs the account in: one
// it made, or one SCIM provisioning made.
func signsInWithOIDC(user *db.User) bool {
	return user.AuthProvider == db.AuthProviderOIDC || user.AuthProvider == db.AuthProviderSCIM
}
