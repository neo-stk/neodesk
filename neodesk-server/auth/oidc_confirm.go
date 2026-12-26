package auth

import (
	"fmt"
	"time"
)

// A desktop client's sign-in ends with a question to the person in the
// browser: the identity provider said who they are, and the page after its
// callback shows which app asks. The question waits in the provider's KV
// under a secret that only that page holds. It is answered once.

const (
	oidcConfirmKey = "oidc:confirm:"
	// oidcConfirmLifetime is how long the question can be answered. The
	// sign-in it is about ends oidcClientLifetime after its start, also
	// when that is earlier.
	oidcConfirmLifetime = 5 * time.Minute
)

// ClientConfirm is a desktop client's sign-in that waits for the answer
// of the person the identity provider signed in.
type ClientConfirm struct {
	// Code is the poll code of the sign-in (ClientOIDCPending)
	Code      string
	UserID    int64
	Username  string
	Role      string
	CreatedAt time.Time
}

// AskClientPending keeps the account of the sign-in with this poll code
// until the person answers, and returns the secret the answer has to
// name. The app gets nothing before (CompleteClientPending).
func (p *OIDCProvider) AskClientPending(code string, userID int64, username, role string) (string, error) {
	secret, err := generateRandomString(32)
	if err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	if err := p.putJSON(oidcConfirmKey+secret, &ClientConfirm{
		Code: code, UserID: userID, Username: username, Role: role, CreatedAt: p.now(),
	}, oidcConfirmLifetime); err != nil {
		return "", fmt.Errorf("store the question: %w", err)
	}
	return secret, nil
}

// TakeClientConfirm returns the question with this secret and removes it:
// of two answers on any instances, one gets it. It is nil for a secret
// that is unknown, used or too old.
func (p *OIDCProvider) TakeClientConfirm(secret string) *ClientConfirm {
	var c ClientConfirm
	if secret == "" || !p.readJSON(oidcConfirmKey+secret, &c, true) {
		return nil
	}
	if p.now().Sub(c.CreatedAt) >= oidcConfirmLifetime {
		return nil
	}
	return &c
}
