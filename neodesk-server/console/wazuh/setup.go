package wazuh

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/wait"
)

// A setup works for at most setupDeadline, on a context of its own: a
// request that is cancelled half way doesn't leave Wazuh with a password
// NeoDesk never stored. Its claim lasts longer, by the database's clock,
// so it never runs out while the setup still works.
const (
	setupDeadline = 2 * time.Minute
	setupClaim    = setupDeadline + 3*time.Minute
)

// setupTries is how often a setup is tried when Wazuh doesn't get to its
// requests (v4PassingCodes), setupPause the wait between two tries and
// setupReserve what must be left of setupDeadline for another one.
const (
	setupTries   = 6
	setupPause   = 5 * time.Second
	setupReserve = 30 * time.Second
)

// suffixTries is how often a first setup picks a new suffix when objects
// of its names exist already.
const suffixTries = 3

// SetupResult is what a setup did.
type SetupResult struct {
	OK    bool        `json:"ok"`
	Steps []SetupStep `json:"steps"`
	// Error is why it stopped, "" when every step went through.
	Error string `json:"error"`
	// Collision is true when it stopped before writing anything because
	// an object of the connection's names belongs to someone else.
	Collision bool `json:"collision"`
}

// SetUp makes NeoDesk's users for the connection on its Wazuh server
// with an admin login that is used for this and kept nowhere: on the API
// the policies, the role and the user, on the indexer the role, the user
// and its mapping, all named neodesk-<suffix> with a random suffix of the
// connection's own. Each user gets a new random password. A half of the
// login that is empty leaves that side alone; a half given in part is
// refused.
//
// Before every change in Wazuh the setup saves what it is about to do:
// an object to be made is recorded as pending, a new password is saved as
// pending; after Wazuh confirmed, it saves the result. A later setup
// adopts an object of a name recorded as pending and first tries a
// pending password, so a setup that stopped half way (a crash, a lost
// save) loses nothing. Running it again repairs exactly the recorded
// objects; an object of the same name that it did not make stops it
// before the first write. A first setup that meets such an object while
// it owns nothing picks a new suffix and tries again.
//
// The error is for a setup that could not start (not found, refused
// settings, busy, no key); once it started, the result tells how it went.
func (s *Service) SetUp(ctx context.Context, id string, admin AdminLogin) (*SetupResult, error) {
	admin.APIUser, admin.IndexerUser = strings.TrimSpace(admin.APIUser), strings.TrimSpace(admin.IndexerUser)
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	switch {
	case admin.Empty():
		return nil, invalid("api_user", "Give the admin login of Wazuh's API, of its indexer, or both.")
	case admin.Half() != "":
		return nil, invalid(admin.Half(), "Give the admin's user and password together, or neither.")
	case admin.IndexerUser != "" && c.IndexerURL == "":
		return nil, invalid("indexer_url", "The connection has no indexer address.")
	}
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return nil, err
	}
	// Without its group the role would reach every agent of the manager
	if groupMissing(c) {
		return nil, groupRefusal(c)
	}

	token, err := newToken()
	if err != nil {
		return nil, err
	}
	// No setup while a run of the content pack left files to put back:
	// the claim's own write checks it
	if err := claimClean(ctx, s.o.DB, id, token, setupClaim); err != nil {
		return nil, err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupDeadline)
	defer cancel()
	defer releaseSetup(work, s.o.DB, id, token)
	// The row as the claim found it
	if c, err = loadConnection(work, s.o.DB, id); err != nil {
		return nil, err
	}
	save := func() error { return saveSetup(work, s.o.DB, c, token, s.o.Now().UnixMilli()) }

	// Seal both new passwords before anything is written to Wazuh: a
	// server that can't store secrets stops here
	plan := SetupPlan{Group: RoleGroup(c)}
	plan.Version, _ = ParseVersion(c.Version)
	var apiSealed, indexerSealed string
	if admin.APIUser != "" {
		if plan.APIPassword, err = password(); err != nil {
			return nil, err
		}
		if apiSealed, err = s.seal(c, "api_password", plan.APIPassword); err != nil {
			return nil, err
		}
	}
	if admin.IndexerUser != "" {
		if plan.IndexerPassword, err = password(); err != nil {
			return nil, err
		}
		if indexerSealed, err = s.seal(c, "indexer_password", plan.IndexerPassword); err != nil {
			return nil, err
		}
	}
	if why := s.setupRefusal(work, c, admin); why != "" {
		return &SetupResult{Steps: []SetupStep{{Target: TargetAPI, What: "version", Error: why}}, Error: why}, nil
	}
	// A pending password a stopped setup left: a sign-in tells whether
	// Wazuh took it
	if err := s.settlePending(work, c); err != nil {
		return nil, err
	}
	if err := save(); err != nil {
		return nil, err
	}

	record := func(owned Owned, user *SetupUser) error {
		c.Owned = owned
		if user != nil {
			switch {
			case user.Target == TargetAPI && user.Pending:
				c.APIPasswordPending = apiSealed
			case user.Target == TargetAPI:
				c.APIUser, c.APIPasswordSealed, c.APIPasswordPending = user.Name, apiSealed, ""
			case user.Target == TargetIndexer && user.Pending:
				c.IndexerPasswordPending = indexerSealed
			case user.Target == TargetIndexer:
				c.IndexerUser, c.IndexerPasswordSealed, c.IndexerPasswordPending = user.Name, indexerSealed, ""
			}
		}
		return save()
	}
	var res *SetupResult
	busy := 0
	for try := 0; try < suffixTries; try++ {
		fresh := c.Owned.IsEmpty()
		if c.SetupSuffix == "" || (try > 0 && fresh) {
			if c.SetupSuffix, err = newSuffix(); err != nil {
				return nil, err
			}
			if err := save(); err != nil {
				return nil, err
			}
		}
		base, err := s.privateClient(c)
		if err != nil {
			return nil, err
		}
		plan.Suffix, plan.Owned = c.SetupSuffix, c.Owned
		steps, serr := chooseClient(plan.Version, base).SetUp(work, admin, plan, record)
		res = &SetupResult{OK: serr == nil, Steps: steps}
		if res.Steps == nil {
			res.Steps = []SetupStep{}
		}
		if serr != nil {
			res.Error = serr.Error()
			res.Collision = errors.Is(serr, ErrCollision)
		}
		// Wazuh was busy or had just started. The setup starts over: it
		// adopts what the stopped try made. What that try left running in
		// Wazuh is done by then, because the new one's first list waits
		// behind it in the same worker
		if wazuhBusy(serr, res.Steps) {
			if busy++; busy < setupTries && s.setupMayWait(work) {
				try--
				continue
			}
			res.Error += fmt.Sprintf(" NeoDesk tried %s. Run the setup again in a few minutes: it goes on with what it has made.", times(busy))
			break
		}
		// Someone else's objects carry the names of a connection that
		// owns nothing yet: another suffix
		if !res.Collision || !fresh {
			break
		}
	}
	return res, nil
}

// wazuhBusy reports whether a setup stopped because Wazuh didn't get to its
// request. An address that gives no answer to the admin's sign-in may just
// be wrong, and nobody should wait for that several times.
func wazuhBusy(err error, steps []SetupStep) bool {
	return passing(err) || timedOut(err) && len(steps) > 0 && steps[len(steps)-1].What != adminSignIn
}

// setupMayWait waits before a setup's next try, and reports whether there
// is time for one.
func (s *Service) setupMayWait(ctx context.Context) bool {
	pause := cmp.Or(s.setupPause, setupPause)
	if end, ok := ctx.Deadline(); ok && time.Until(end) < pause+setupReserve {
		return false
	}
	return wait.Sleep(ctx, pause) == nil
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return strconv.Itoa(n) + " times"
}

// setupRefusal says why a setup that leaves the API alone can't run: it
// reads the version with the connection's own API user (or takes the one
// the last test stored) and refuses a version NeoDesk doesn't support
// (Wazuh 5), or one it can't tell. Only the sign-in and the API's root
// reach Wazuh. A setup with the API's admin login reads the version with
// that login itself (v4.SetUp), so the admin signs in once.
func (s *Service) setupRefusal(ctx context.Context, c *Connection, admin AdminLogin) string {
	if admin.APIUser != "" {
		return ""
	}
	base, err := s.privateClient(c)
	if err != nil {
		return err.Error()
	}
	v, _, err := base.apiVersion(ctx)
	if err != nil {
		if v = storedVersion(c); v.IsZero() {
			return "NeoDesk could not read Wazuh's version: give the admin login of Wazuh's API too, or test the connection first."
		}
	}
	return chooseClient(v, base).Supported(v)
}

// settlePending decides a pending password a stopped setup left: when
// the user signs in with it, Wazuh took it and it becomes the password;
// otherwise it is dropped and the stored one stays.
func (s *Service) settlePending(ctx context.Context, c *Connection) error {
	if c.APIPasswordPending == "" && c.IndexerPasswordPending == "" {
		return nil
	}
	if c.APIPasswordPending != "" {
		try := *c
		try.APIPasswordSealed = c.APIPasswordPending
		if c.Owned.API != nil && c.Owned.API.User != nil {
			try.APIUser = c.Owned.API.User.Name
		}
		if cl, err := s.privateClient(&try); err == nil && cl.Login(ctx) == nil {
			c.APIUser, c.APIPasswordSealed = try.APIUser, c.APIPasswordPending
		}
		c.APIPasswordPending = ""
	}
	if c.IndexerPasswordPending != "" {
		try := *c
		try.IndexerPasswordSealed = c.IndexerPasswordPending
		if c.Owned.Indexer != nil && c.Owned.Indexer.User != nil {
			try.IndexerUser = c.Owned.Indexer.User.Name
		}
		if cl, err := s.privateClient(&try); err == nil {
			if _, err := cl.IndexerLogin(ctx); err == nil {
				c.IndexerUser, c.IndexerPasswordSealed = try.IndexerUser, c.IndexerPasswordPending
			}
		}
		c.IndexerPasswordPending = ""
	}
	return nil
}
