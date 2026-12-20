package authn

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// Errors returned by first-run appliance setup.
var (
	ErrSetupNotEnabled  = errors.New("first-run setup is not enabled")
	ErrAlreadySetup     = errors.New("an account already exists")
	ErrInvalidSetupCode = errors.New("invalid setup code")
)

// SetupCodeFile returns the configured first-run setup code file path, or ""
// when first-run code setup is not enabled.
func (s *Service) SetupCodeFile() string {
	return s.set.SetupCodeFile
}

// HasUsers reports whether at least one user account exists.
func (s *Service) HasUsers(ctx context.Context) (bool, error) {
	return hasUsers(ctx, s.db)
}

// SetupNeeded reports whether first-run browser setup is active:
// NEODESK_SETUP_CODE_FILE is configured and no user account exists yet.
func (s *Service) SetupNeeded(ctx context.Context) (bool, error) {
	if s.set.SetupCodeFile == "" {
		return false, nil
	}
	exist, err := hasUsers(ctx, s.db)
	if err != nil {
		return false, err
	}
	return !exist, nil
}

// NormalizeSetupCode uppercases a setup code and strips hyphens and whitespace
// so users can type or paste codes with or without separators.
func NormalizeSetupCode(code string) string {
	var b strings.Builder
	b.Grow(len(code))
	for _, r := range strings.ToUpper(code) {
		if r == '-' || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// VerifySetupCode checks candidate against the setup code stored in
// Settings.SetupCodeFile using constant-time comparison after normalizing
// case, hyphens, and whitespace.
func (s *Service) VerifySetupCode(candidate string) (bool, error) {
	if s.set.SetupCodeFile == "" {
		return false, ErrSetupNotEnabled
	}
	raw, err := s.fs.ReadFile(s.set.SetupCodeFile)
	if err != nil {
		return false, err
	}
	want := NormalizeSetupCode(string(raw))
	got := NormalizeSetupCode(candidate)
	if len(want) < 4 || len(got) == 0 {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1, nil
}

// CreateFirstAdmin validates the setup code and atomically creates the first
// admin account when no users exist. Concurrent calls are serialized so at
// most one initial admin can be created.
func (s *Service) CreateFirstAdmin(ctx context.Context, username, password, setupCode string) (*Account, error) {
	if s.set.SetupCodeFile == "" {
		return nil, ErrSetupNotEnabled
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()

	exist, err := hasUsers(ctx, s.db)
	if err != nil {
		return nil, err
	}
	if exist {
		return nil, ErrAlreadySetup
	}
	ok, err := s.VerifySetupCode(setupCode)
	if err != nil {
		return nil, fmt.Errorf("read setup code: %w", err)
	}
	if !ok {
		return nil, ErrInvalidSetupCode
	}
	if err := auth.CheckNewPassword(password); err != nil {
		return nil, err
	}
	hash, err := s.HashPassword(ctx, password)
	if err != nil {
		return nil, err
	}
	if err := createUser(ctx, s.db, username, hash, "admin", providerLocal); err != nil {
		return nil, err
	}
	created, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		return nil, err
	}
	if created == nil {
		return nil, errors.New("created admin account not found")
	}
	s.log.Info("[AUTH] First admin account created via first-run setup: " + username)
	return created, nil
}
