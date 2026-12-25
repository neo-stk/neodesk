package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The tokens of the device registration (POST /api/nd/register). Once per
// installation a start in managed or locked mode ends those of computers
// without an approval (authn.EndRegistrationTokens); the computers and their
// join requests stay as they are. In open mode the tokens stay too. A computer
// whose token ended gets a new one once somebody approves its registration or
// with an enrollment token of an agent template.

// registrationTokensRetry is how long the check waits to ask again when it
// can't read the enrollment mode; after registrationTokensTries the next start
// tries again.
const (
	registrationTokensRetry = time.Minute
	registrationTokensTries = 5
	// registrationTokensNamed is how many devices the event names
	registrationTokensNamed = 50
)

// runRegistrationTokens is the job. data takes the server event, nil none.
func (s *Server) runRegistrationTokens(ctx context.Context, data db.Database) {
	for try := 1; ; try++ {
		err := s.endRegistrationTokens(ctx, data)
		if err == nil {
			return
		}
		logging.Logf("console", "WARN: the device registration's old tokens weren't checked: %v", err)
		if try == registrationTokensTries {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(registrationTokensRetry):
		}
	}
}

// endRegistrationTokens is one try. It changes nothing while the enrollment
// mode can't be read.
func (s *Server) endRegistrationTokens(ctx context.Context, data db.Database) error {
	mode, source, err := s.deps.GoAPI.EnrollmentModeSource(ctx)
	if err != nil {
		return err
	}
	// Only in the mode that is due: the saved one, the one the environment
	// forces, or the default when the saved one is none. Else a later try.
	var saved string
	if err := s.deps.Store.QueryRow(ctx, "SELECT value FROM server_config WHERE key = 'enrollment_mode'").Scan(&saved); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the saved enrollment mode: %w", err)
	}
	if due, _ := config.ResolveEnrollmentMode(mode, saved, source == config.EnrollmentSourceEnvironment); due != mode {
		return fmt.Errorf("the server runs in the enrollment mode %s and %s is saved", mode, saved)
	}
	devices, err := s.deps.Authn.EndRegistrationTokens(ctx, mode != "open")
	if err != nil || len(devices) == 0 {
		return err
	}
	named, more := devices, ""
	if len(named) > registrationTokensNamed {
		named, more = named[:registrationTokensNamed], fmt.Sprintf(" and %d more", len(devices)-registrationTokensNamed)
	}
	names := strings.Join(named, ", ") + more
	logging.Logf("console", "Revoked %d device tokens of computers whose registration was not approved: %s", len(devices), names)
	if data == nil {
		return nil
	}
	if err := data.AddServerEvents([]*db.ServerEvent{{Time: time.Now(), Action: "token_revoked", Actor: "system", Target: "device_tokens",
		Details: map[string]string{"count": strconv.Itoa(len(devices)), "devices": names, "reason": "the registration of these computers was not approved; the computers and their join requests stay, and each gets a new token after an approval or with an enrollment token"}}}); err != nil {
		logging.Logf("console", "WARN: the server event of the revoked device tokens: %v", err)
	}
	return nil
}
