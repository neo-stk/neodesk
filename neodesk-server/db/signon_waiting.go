package db

// SignOnByAddressKey is the server_config key of the note that the identity
// provider sends no user name, so a single sign-on goes by the email
// address.
const SignOnByAddressKey = "signon_by_address"

// NoteSignOnByAddress notes whether a single sign-on just came without a
// user name. It writes only when that changed since the one before.
func NoteSignOnByAddress(d Database, byAddress bool) error {
	note, err := d.GetConfig(SignOnByAddressKey)
	switch {
	case err != nil || (note == "true") == byAddress:
		return err
	case byAddress:
		return d.SetConfig(SignOnByAddressKey, "true")
	default:
		return d.DeleteConfig(SignOnByAddressKey)
	}
}

// SignOnWaiting returns the accounts that need an email address before they
// can sign in with single sign-on: those of OpenID Connect and SCIM that
// have no confirmed one and aren't disabled. There are none while OpenID
// Connect is off or its provider sends user names (NoteSignOnByAddress).
func SignOnWaiting(d Database) ([]*User, error) {
	for _, key := range []string{SignOnByAddressKey, "oidc.enabled"} {
		if value, err := d.GetConfig(key); err != nil || value != "true" {
			return nil, err
		}
	}
	addresses, err := d.SignOnAddresses()
	if err != nil {
		return nil, err
	}
	users, err := d.ListUsers()
	if err != nil {
		return nil, err
	}
	var waiting []*User
	for _, u := range users {
		if address, signsOn := addresses[u.Username]; signsOn && address == "" && !u.Disabled {
			waiting = append(waiting, u)
		}
	}
	return waiting, nil
}
