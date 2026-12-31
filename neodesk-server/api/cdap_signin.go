package api

import (
	"context"
	"errors"
	"log"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// cdapPasswordSignIn signs an account in with its password on the CDAP port
// (cdap.PasswordSignIn). It follows the rules of a sign-in at this API
// (POST /api/auth/login): the account's provider, password sign-in off, a
// second factor or a new password due, a passkey required. Wrong two-factor
// codes count with those of the server's other sign-ins (WrongCodes). wrong
// says the credentials were wrong, which counts toward the port's limit.
func (s *Server) cdapPasswordSignIn(ctx context.Context, username, password, code, clientIP string) (user *db.User, wrong bool, err error) {
	unread := errors.New("the server could not read its sign-in rules from the database, try again in a moment")
	login := s.authenticatePasswordLoginContext(ctx, username, password, clientIP)
	switch login.Status {
	case passwordLoginOK:
	case passwordLoginInvalid:
		return nil, true, errors.New("invalid credentials")
	case passwordLoginOIDC:
		return nil, true, errors.New("this account uses single sign-on, use an API key or a device token here")
	case passwordLoginDisabled:
		return nil, false, errors.New("this account is disabled")
	case passwordLoginOff:
		return nil, false, errors.New("password sign-in is turned off on this server, use an API key or a device token here")
	case passwordLoginRulesUnread:
		return nil, false, unread
	default:
		return nil, false, errors.New("the sign-in could not be checked, try again in a moment")
	}
	user = login.User
	for _, rule := range []struct {
		due  func(*db.User) (bool, error)
		text string
	}{
		{s.twoFactorSetupDue, "two-factor sign-in is required for this account, sign in to the web console once to set it up"},
		{s.passwordChangeDue, "this account must choose a new password, sign in to the web console once to set it"},
		{s.passkeyDue, "this account signs in with a passkey, use an API key or a device token here"},
	} {
		due, err := rule.due(user)
		if err != nil {
			log.Printf("[auth] Reading the sign-in rules of %s failed: %v", user.Username, err)
			return nil, false, unread
		}
		if due {
			return nil, false, errors.New(rule.text)
		}
	}
	if user.TOTPEnabled {
		if code == "" {
			return nil, false, errors.New("2fa_required")
		}
		if !auth.IsTOTPCode(code) {
			return nil, true, errors.New("invalid 2FA code")
		}
		try, err := s.wrongCodes.Try(ctx, user.ID)
		var refused *auth.TooManyCodes
		if errors.As(err, &refused) {
			return nil, false, errors.New("too many wrong two-factor codes for this account, try again later")
		} else if err != nil {
			log.Printf("[auth] two-factor code of %q not checked: %v", user.Username, err)
			return nil, false, errors.New("the code could not be checked, try again in a moment")
		}
		if !auth.ValidateTOTP(user.TOTPSecret, code) {
			return nil, true, errors.New("invalid 2FA code")
		}
		try.Right(ctx)
	}
	return user, false, nil
}
