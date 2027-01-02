package authn

import "github.com/neo-stk/neodesk/neodesk-server/metrics"

// SetMetrics sets the recorder of the console's sign-ins (nil: none).
func (s *Service) SetMetrics(m *metrics.AuthMetrics) {
	s.metrics.Store(m)
}

// countSignIn counts the outcome of a password check: an account that
// still owes its second factor is counted by CountSecondFactor instead.
func (s *Service) countSignIn(o Outcome) {
	rec := s.metrics.Load()
	if rec == nil {
		return
	}
	switch {
	case o.User != nil && o.User.TOTPRequired:
	case o.User != nil:
		rec.Login(metrics.LoginSuccess)
	case o.Failure == FailureTooManyAttempts:
		rec.Login(metrics.LoginLocked)
	default:
		rec.Login(metrics.LoginFailure)
	}
}

// CountSecondFactor counts the second step of a sign-in: a right code
// finishes it, a wrong one is a failed sign-in and a 2FA failure. Only the
// sign-in routes call it, not the other checks of a code (setting up
// two-factor sign-in, "Sign in as").
func (s *Service) CountSecondFactor(ok bool) {
	rec := s.metrics.Load()
	if rec == nil {
		return
	}
	if ok {
		rec.Login(metrics.LoginSuccess)
		return
	}
	rec.Login(metrics.LoginFailure)
	rec.TwoFactorFailure()
}
