package wazuh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
)

// Wazuh gives a request up after its own 10 seconds (error 3021) and does
// it all the same once the ones before it are through (timedOut). An agent
// registered like that belongs to NeoDesk, which has no answer that says so
// (seen on 4.10.5 and 4.14.11: registered 51 seconds after the error).
//
// NeoDesk therefore makes the agent's key itself and remembers the key's
// fingerprint until Wazuh has answered. When the name is taken at a later
// try, the agent is NeoDesk's if Wazuh has it with such a key, and the
// install goes on with it. The name and the registration time alone prove
// nothing: somebody else can register the same name at the same moment. An
// agent without that proof is left alone.
//
// A restart of NeoDesk forgets the fingerprints, and a one-group role can't
// read a new agent (group_wait.go). Both end in NameTakenError.

// maxUnanswered is how many unanswered requests NeoDesk remembers of a name.
const maxUnanswered = 8

// RegistrationUnfinishedError is a registration Wazuh didn't finish in time
// and may still do. It is an ErrRegistrationPending: the rollout tries again
// at its next run.
type RegistrationUnfinishedError struct{ Name string }

func (e *RegistrationUnfinishedError) Error() string {
	return "wazuh: the registration of " + e.Name + " wasn't finished in time"
}

func (e *RegistrationUnfinishedError) Is(target error) bool { return target == ErrRegistrationPending }

// registerNamed registers an agent under name, or gives the one an earlier
// unanswered request of NeoDesk's made.
func (s *Service) registerNamed(ctx context.Context, c *Connection, cl Client, name string) (*Registration, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	key := hex.EncodeToString(raw)
	fp, at := KeyFingerprint(key), c.ID+"/"+name
	s.mu.Lock()
	if s.unanswered == nil {
		s.unanswered = map[string][]string{}
	}
	earlier := slices.Clone(s.unanswered[at])
	s.unanswered[at] = append(earlier[max(0, len(earlier)-maxUnanswered+1):len(earlier):len(earlier)], fp)
	s.mu.Unlock()

	reg, err := cl.RegisterAgent(ctx, name, key)
	switch {
	case err == nil:
		s.answered(at, "")
		return reg, nil
	case timedOut(err):
		return nil, &RegistrationUnfinishedError{Name: name}
	case !errors.Is(err, ErrAgentNameTaken):
		return nil, err
	}
	s.answered(at, fp)
	if len(earlier) == 0 {
		return nil, err
	}
	reg, lookErr := registeredWith(ctx, cl, name, earlier)
	switch {
	case timedOut(lookErr) || passing(lookErr):
		return nil, &RegistrationUnfinishedError{Name: name}
	case lookErr != nil || reg == nil:
		return nil, err
	}
	s.answered(at, "")
	return reg, nil
}

// answered forgets one fingerprint of a connection's agent name, or all of
// them with fp "".
func (s *Service) answered(at, fp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := slices.DeleteFunc(slices.Clone(s.unanswered[at]), func(f string) bool { return fp == "" || f == fp })
	if len(left) == 0 {
		delete(s.unanswered, at)
		return
	}
	s.unanswered[at] = left
}

// registeredWith gives the agent of exactly this name when its key has one
// of the fingerprints, else nil.
func registeredWith(ctx context.Context, cl Client, name string, fps []string) (*Registration, error) {
	page, err := cl.Agents(ctx, AgentQuery{Name: name, Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, a := range page.Agents {
		if a.Name != name {
			continue
		}
		reg, err := cl.AgentKey(ctx, a.ID, name)
		if err != nil {
			return nil, err
		}
		if slices.Contains(fps, KeyFingerprint(reg.Key)) {
			return reg, nil
		}
		reg.Key = ""
	}
	return nil, nil
}
