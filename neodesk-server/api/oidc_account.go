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

// errSignOnLinked refuses a single sign-on whose account belongs to another
// person at the provider.
const errSignOnLinked = "sso_linked"

// signOnHelp is what the server log tells an administrator to do about a
// refused single sign-on. The command also helps a server without its
// console and one where nobody can sign in. It shows no name and address
// to fill in: they come from outside and don't belong in a line somebody
// copies into a shell.
const signOnHelp = `If it is this person's, enter the address on the account under People, ` +
	`or on the server with "neodesk-server signon-address ACCOUNT ADDRESS"`

// unlinkHelp is what the log tells an administrator to do when an account
// is linked to another id of the provider than the person's.
const unlinkHelp = `If the account is this person's, clear its link under People, ` +
	`or on the server with "neodesk-server signon-address --clear-link ACCOUNT"`

// linkOf is the person of a single sign-on.
func linkOf(result *auth.OIDCResult) db.SignOnLink {
	return db.SignOnLink{Provider: result.Provider, Subject: result.Subject}
}

// refuseLinked refuses a single sign-on whose account belongs to another
// person.
func refuseLinked(result *auth.OIDCResult, account string) (*db.User, string, string) {
	log.Printf("[OIDC] Refused sign-on of %q as %q: the account is linked to another id at the provider. %s", signOnName(result), account, unlinkHelp)
	return nil, account, errSignOnLinked
}

// signOnName is what the log calls a person: the address when that found
// the account, else the name the provider gave.
func signOnName(result *auth.OIDCResult) string {
	if result.NameFromAddress {
		return strings.TrimSpace(result.Email)
	}
	return result.Username
}

// linkSignOn links the account a single sign-on found to its person, so the
// next one finds it whatever its name or address is by then. A link to
// another provider goes: only one is set up. The link of a SAML sign-in to
// an account SCIM made stays. The sign-on goes on without a link when it
// can't be stored; an account that got another person meanwhile is refused.
func (s *Server) linkSignOn(user *db.User, result *auth.OIDCResult) string {
	link := linkOf(result)
	if !link.Usable() || user.Link == link || user.Link.Usable() && !strings.HasPrefix(user.Link.Provider, "oidc ") {
		return ""
	}
	linked, err := s.db.LinkSignOn(user.ID, user.Link, link)
	if err == nil && !linked {
		var now *db.User
		if now, err = s.db.GetUserByID(user.ID); err == nil && (now == nil || now.Link.OfAnother(link)) {
			_, _, errCode := refuseLinked(result, user.Username)
			return errCode
		}
	}
	if err != nil {
		log.Printf("[OIDC] Linking the account %s to its person at the provider failed: %v", user.Username, err)
		return ""
	}
	user.Link = link
	log.Printf("[OIDC] The account %s is linked to its person at the provider", user.Username)
	return ""
}

// oidcAccount finds the account of a single sign-on, or the name a new one
// gets (the account is nil then). On failure it returns an error code and,
// when it is about an account, the name of that account.
//
// The account linked to the person is theirs, whatever its name and address
// are. Without one the name and the address find it, as follows, and an
// account linked to somebody else is not this person's.
//
// A name the provider gave is the account's. Without one the verified email
// address decides: the person's account is the single sign-on account that
// belongs to this address, whatever it is named; oidcAccountOfSeveral
// decides when there are more. A new account is named like the address.
func (s *Server) oidcAccount(result *auth.OIDCResult, signup bool) (user *db.User, username, errCode string) {
	s.noteSignOn(result)
	link := linkOf(result)
	switch user, err := s.db.UserBySignOn(link); {
	case err != nil:
		log.Printf("[OIDC] DB error looking up the account of %q: %v", signOnName(result), err)
		return nil, "", "oidc_error"
	case user != nil:
		if disabled, errCode := s.disabledBeside(user, result); errCode != "" {
			return nil, disabled, errCode
		}
		return user, user.Username, ""
	}
	if !result.NameFromAddress {
		user, err := s.db.GetUser(result.Username)
		if err != nil {
			log.Printf("[OIDC] DB error looking up user %s: %v", result.Username, err)
			return nil, "", "oidc_error"
		}
		if user != nil && user.Link.OfAnother(link) {
			return refuseLinked(result, user.Username)
		}
		return user, result.Username, ""
	}

	address := strings.TrimSpace(result.Email)
	named, err := s.oidcAccountsOf(address)
	if err != nil {
		log.Printf("[OIDC] DB error looking up the account of %s: %v", address, err)
		return nil, "", "oidc_error"
	}
	var found []*db.User
	for _, name := range named {
		user, errCode := s.oidcAccountNamed(name)
		if errCode != "" {
			return nil, "", errCode
		}
		if !user.Link.OfAnother(link) {
			found = append(found, user)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], found[0].Username, ""
	case len(found) > 1:
		return s.oidcAccountOfSeveral(found, address)
	case len(named) > 0:
		return refuseLinked(result, named[0])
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
			case owner == "" && !u.Link.OfAnother(link):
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
	case taken != nil && taken.Link.OfAnother(link):
		return refuseLinked(result, taken.Username)
	case taken != nil, other != nil && !signup:
		log.Printf("[OIDC] Refused sign-on of %q: the account %q has another email address. %s", address, other.Username, signOnHelp)
		return nil, other.Username, errSignOnAddress
	case other != nil:
		log.Printf("[OIDC] %q gets an account of their own: %q has another email address", address, other.Username)
	}
	return nil, address, ""
}

// disabledBeside refuses a sign-on to a linked account while another account
// of the person is disabled, as oidcAccountOfSeveral does: SCIM disables
// only the account it knows. The person's are those with the address of the
// linked account or of the sign-on, but not one linked to somebody else.
// Where the provider gives a name, the name decides alone, linked or not.
func (s *Server) disabledBeside(user *db.User, result *auth.OIDCResult) (account, errCode string) {
	if !result.NameFromAddress {
		return "", ""
	}
	own, err := s.db.SignOnAddress(user.ID)
	var names []string
	if err == nil {
		names, err = s.oidcAccountsOf(result.Email, own)
	}
	if err != nil {
		log.Printf("[OIDC] DB error looking up the accounts of %q: %v", signOnName(result), err)
		return "", "oidc_error"
	}
	for _, name := range names {
		if name == user.Username {
			continue
		}
		other, errCode := s.oidcAccountNamed(name)
		if errCode != "" {
			return "", errCode
		}
		if other.Disabled && !other.Link.OfAnother(linkOf(result)) {
			refuseDisabledOne(signOnName(result), names, name)
			return name, "account_disabled"
		}
	}
	return "", ""
}

// refuseDisabledOne logs a sign-on refused because one of the person's
// accounts is disabled.
func refuseDisabledOne(address string, names []string, disabled string) {
	log.Printf("[OIDC] Refused sign-on of %q: the accounts %q have this email address, and %q is disabled. If this person may sign in, enable it under People", address, names, disabled)
}

// oidcAccountsOf returns the names of the single sign-on accounts that
// belong to one of the addresses, sorted.
func (s *Server) oidcAccountsOf(addresses ...string) ([]string, error) {
	owners, err := s.db.SignOnAddresses()
	if err != nil {
		return nil, err
	}
	var names []string
	for name, owner := range owners {
		if owner != "" && slices.ContainsFunc(addresses, func(address string) bool { return auth.SameAddress(owner, address) }) {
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
func (s *Server) oidcAccountOfSeveral(users []*db.User, address string) (*db.User, string, string) {
	var own []*db.User
	names := make([]string, len(users))
	for i, user := range users {
		names[i] = user.Username
	}
	for _, user := range users {
		if user.Disabled {
			refuseDisabledOne(address, names, user.Username)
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
