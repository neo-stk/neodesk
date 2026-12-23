package console

import (
	"context"

	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
)

// SignInWithoutPassword reports whether the sign-in page has a way in while
// password sign-in is off, next to the OIDC provider the API server knows:
// SAML, or a passkey of an account that may sign in. NeoDesk Desktop offers
// "Sign in with NeoDesk" by it. An error counts as yes: the page then tells
// the person what is wrong.
func (s *Server) SignInWithoutPassword(ctx context.Context) bool {
	d := s.deps
	c, err := saml.New(d.Store, d.KV, nil).Load(ctx)
	if err != nil || (c.Enabled && c.MetadataXML != "") {
		return true
	}
	allowed, err := d.Authn.PasskeySignInAllowed(ctx)
	if err != nil {
		return true
	}
	if !allowed {
		return false
	}
	accounts, err := passkeys.New(d.Store, nil).PasswordlessAccounts(ctx)
	if err != nil {
		return true
	}
	for _, id := range accounts {
		user, err := d.Authn.UserByID(ctx, id)
		if err != nil {
			return true
		}
		// The same accounts passkeySignIn (routes/auth) refuses
		if user != nil && !user.Disabled.True() && !d.Authn.AccountEnded(ctx, user) && user.Role.String != "pro" {
			return true
		}
	}
	return false
}
