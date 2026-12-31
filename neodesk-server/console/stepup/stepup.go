// Package stepup is the console's check for a sensitive action: the
// signed-in account proves again that it is itself before "Sign in as"
// and before a device password is shown. It asks for the password of a
// local account and the two-factor code when two-factor sign-in is on;
// an account of a directory or single sign-on has no console password.
//
// It is the one place that knows what counts as a second factor: callers
// ask Needs whether the account has one and Check whether the answer
// fits, and never look at the kind of factor themselves.
//
// A wrong password or code counts as a failed sign-in of the account at
// the client's address, and the lockout that refuses the account's
// sign-in there refuses this too.
package stepup

import (
	"context"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
)

// Needs is what Check asks of the account.
type Needs struct {
	Password bool `json:"password"`
	// Code is a second factor: the account has two-factor sign-in, with
	// the authenticator app or a passkey
	Code bool `json:"code"`
	// Passkey: the account has a passkey to confirm with; the page
	// confirms with it and sends the proof as the code
	// (authn.VerifyTOTPCode). App: the authenticator app's code counts.
	Passkey bool `json:"passkey"`
	App     bool `json:"app"`
}

// NeedsOf is what the account proves itself with.
func NeedsOf(ctx context.Context, svc *authn.Service, a *authn.Account) (Needs, error) {
	n := Needs{Password: !authn.IsExternalAccount(a)}
	factors, err := svc.SecondFactorsOf(ctx, a.ID.V)
	if err != nil {
		return n, err
	}
	n.Code = factors.Any()
	n.Passkey = factors.Passkeys > 0
	n.App = factors.TOTPAccepted()
	return n, nil
}

// Why a check failed.
const (
	PasswordRequired = "password_required"
	CodeRequired     = "code_required"
	WrongPassword    = "wrong_password"
	WrongCode        = "wrong_code"
	Locked           = "account_locked"
	// TooManyCodes: the account gave too many wrong codes, and no other is
	// checked for now. A passkey still counts
	TooManyCodes = "too_many_codes"
)

// Result is the outcome of a check: OK, or Reason with RetryAfter in
// seconds for Locked and TooManyCodes, and Until, when codes are checked
// again, for TooManyCodes.
type Result struct {
	OK         bool
	Reason     string
	RetryAfter int64
	Until      time.Time
}

// CodesRefused is the Result for an account with too many wrong codes
// (authn.TooManyCodes).
func CodesRefused(limit authn.BruteForce) Result {
	return Result{Reason: TooManyCodes, RetryAfter: limit.RetryAfter, Until: limit.Until}
}

// Check checks password and code for the account at the client's address ip.
func Check(ctx context.Context, svc *authn.Service, a *authn.Account, ip, password, code string) (Result, error) {
	needs, err := NeedsOf(ctx, svc, a)
	if err != nil {
		return Result{}, err
	}
	if needs.Password && password == "" {
		return Result{Reason: PasswordRequired}, nil
	}
	if needs.Code && code == "" {
		return Result{Reason: CodeRequired}, nil
	}
	lockout, err := svc.CheckBruteForce(ctx, a.Username, ip)
	if err != nil {
		return Result{}, err
	}
	if lockout.Blocked {
		return Result{Reason: Locked, RetryAfter: max(lockout.RetryAfter, 60)}, nil
	}
	if needs.Password {
		valid, err := svc.VerifyPassword(ctx, password, a.PasswordHash.String)
		if err != nil {
			return Result{}, err
		}
		if !valid {
			failed(ctx, svc, a, ip)
			return Result{Reason: WrongPassword}, nil
		}
	}
	if needs.Code {
		valid, err := svc.VerifyTOTPCode(ctx, a.ID.V, code)
		if limit := authn.TooManyCodes(err); limit.Blocked {
			return CodesRefused(limit), nil
		}
		if err != nil {
			return Result{}, err
		}
		if !valid {
			failed(ctx, svc, a, ip)
			return Result{Reason: WrongCode}, nil
		}
	}
	return Result{OK: true}, nil
}

// Reconfirm checks the lighter proof a change of the account's own
// sign-in asks for (removing a passkey, a new email address): the password
// of a local account, or a second factor in its place, a passkey proof or
// the authenticator app's code (authn.VerifyTOTPCode). An account of a
// directory or single sign-on has no console password and gives the code.
func Reconfirm(ctx context.Context, svc *authn.Service, a *authn.Account, ip, password, code string) (Result, error) {
	switch {
	case code == "" && authn.IsExternalAccount(a):
		return Result{Reason: CodeRequired}, nil
	case code == "" && password == "":
		return Result{Reason: PasswordRequired}, nil
	}
	lockout, err := svc.CheckBruteForce(ctx, a.Username, ip)
	if err != nil {
		return Result{}, err
	}
	if lockout.Blocked {
		return Result{Reason: Locked, RetryAfter: max(lockout.RetryAfter, 60)}, nil
	}
	if code != "" {
		valid, err := svc.VerifyTOTPCode(ctx, a.ID.V, code)
		if limit := authn.TooManyCodes(err); limit.Blocked {
			return CodesRefused(limit), nil
		}
		if err != nil {
			return Result{}, err
		}
		if !valid {
			failed(ctx, svc, a, ip)
			return Result{Reason: WrongCode}, nil
		}
		return Result{OK: true}, nil
	}
	valid, err := svc.VerifyPassword(ctx, password, a.PasswordHash.String)
	if err != nil {
		return Result{}, err
	}
	if !valid {
		failed(ctx, svc, a, ip)
		return Result{Reason: WrongPassword}, nil
	}
	return Result{OK: true}, nil
}

// failed counts a wrong password or code as a failed sign-in.
func failed(ctx context.Context, svc *authn.Service, a *authn.Account, ip string) {
	_ = svc.RecordAttempt(ctx, a.Username, ip, false)
}
