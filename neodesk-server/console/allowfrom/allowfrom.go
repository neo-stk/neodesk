// Package allowfrom is the console network restriction: the addresses and
// ranges that may sign in to the console and keep a console session.
//
// The list is CONSOLE_ALLOW_FROM when the console's environment sets it,
// else the list saved in Settings, Sign-in (server_config key
// console_allow_from). An empty list lets everyone in. Entries are single
// IPv4 and IPv6 addresses and CIDR ranges, separated by commas or new
// lines, as API_ALLOW_FROM takes them (config.ParseTrustedProxies).
//
// The client's address is the one the sign-in limits count (kit.ClientIP:
// the forwarded client behind a proxy TRUST_PROXY trusts, else the
// socket's address). This machine has no way around the list: behind a
// proxy the console does not trust, every request comes from the proxy.
//
// What checks it:
//
//   - every sign-in route of the console (password and directory, the
//     second factor, passkeys, OIDC, SAML), before any password or
//     directory check;
//   - the session store, at every request of a signed-in browser
//     session, which ends a session from outside the list
//     (session.ReasonOutsideNetwork).
//
// API tokens and the device and desktop APIs don't look at it:
// API_ALLOW_FROM covers those.
//
// CONSOLE_ALLOW_FROM with an entry that is not an address or range lets
// only this machine (loopback addresses) in, as API_ALLOW_FROM does, and
// says why in the log. "neodesk-server console-allow-from clear" empties
// the saved list on the server.
package allowfrom

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/logging"
)

const (
	// EnvVar is the environment key that sets the list and then decides
	// over the saved one.
	EnvVar = "CONSOLE_ALLOW_FROM"
	// SettingKey is the server_config key of the list saved in Settings,
	// Sign-in: the entries, one per line.
	SettingKey = "console_allow_from"
	// MaxEntries is how many entries a list may have.
	MaxEntries = 1000
)

// The sources of the list in force (Rule.Source).
const (
	// SourceEnv: CONSOLE_ALLOW_FROM sets it.
	SourceEnv = "env"
	// SourceSetting: the list saved in Settings, Sign-in.
	SourceSetting = "setting"
	// SourceNone: no list, everyone may sign in.
	SourceNone = "none"
)

// cacheFor is how long a read of the saved list counts. A save on this
// instance forgets it at once; the other instances of an installation and
// the server's command line take effect after it.
const cacheFor = 5 * time.Second

// EntryError is a list entry that is not an address or a range.
type EntryError struct {
	Entry string
}

func (e *EntryError) Error() string {
	return fmt.Sprintf("%q is not an IP address or a CIDR range", e.Entry)
}

// ErrTooMany refuses a list of more than MaxEntries entries.
var ErrTooMany = fmt.Errorf("the list has more than %d entries", MaxEntries)

// Entries splits a list into its entries, trimmed: commas, new lines and
// other white space separate them.
func Entries(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// Parse reads a list: its entries as written and their ranges. A bare
// address is a range of one. An empty list gives no entries.
func Parse(text string) (entries []string, nets []*net.IPNet, err error) {
	entries = Entries(text)
	if len(entries) > MaxEntries {
		return nil, nil, ErrTooMany
	}
	for _, entry := range entries {
		// One entry at a time, so the error names the entry; a comma
		// can't be in it, and the parser splits at commas only
		parsed, err := config.ParseTrustedProxies(entry)
		if err != nil || len(parsed) != 1 {
			return nil, nil, &EntryError{Entry: entry}
		}
		nets = append(nets, parsed[0])
	}
	return entries, nets, nil
}

// Rule is the list in force.
type Rule struct {
	// Source is SourceEnv, SourceSetting or SourceNone.
	Source string
	// Entries are the list's entries as written.
	Entries []string
	// EnvValue is CONSOLE_ALLOW_FROM as set, trimmed; "" when it is not.
	EnvValue string
	// EnvError says why CONSOLE_ALLOW_FROM can't be read; then only this
	// machine may sign in.
	EnvError string
	nets     []*net.IPNet
}

// Restricted reports whether the rule leaves anyone out.
func (r Rule) Restricted() bool { return r.Source != SourceNone }

// Allows reports whether the address may sign in. An address that can't
// be read is outside every list.
func (r Rule) Allows(addr string) bool {
	if !r.Restricted() {
		return true
	}
	ip := ParseIP(addr)
	if ip == nil {
		return false
	}
	if r.EnvError != "" {
		return ip.IsLoopback()
	}
	return Contains(r.nets, ip)
}

// ParseIP reads a client address: brackets, a zone and the ::ffff: form
// of an IPv4 address are allowed. nil for anything else.
func ParseIP(addr string) net.IP {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]")
	if i := strings.IndexByte(addr, '%'); i >= 0 {
		addr = addr[:i]
	}
	return net.ParseIP(addr)
}

// Contains reports whether ip is in one of nets.
func Contains(nets []*net.IPNet, ip net.IP) bool {
	for _, n := range nets {
		if n != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

// ListAllows reports whether a list as text lets the address in: what a
// save checks against the saving request's own address. An empty list
// lets everyone in.
func ListAllows(text, addr string) (bool, error) {
	entries, nets, err := Parse(text)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return true, nil
	}
	ip := ParseIP(addr)
	return ip != nil && Contains(nets, ip), nil
}

// Service reads and saves the list.
type Service struct {
	db     *store.DB
	getenv func(string) string
	now    func() time.Time

	mu       sync.Mutex
	saved    savedList
	readAt   time.Time
	haveRead bool
	// envWarned is the CONSOLE_ALLOW_FROM value whose error the log has
	envWarned string
}

type savedList struct {
	entries []string
	nets    []*net.IPNet
	stored  bool
}

// New is the service on the console's database. getenv reads the
// console's environment; nil reads none.
func New(db *store.DB, getenv func(string) string) *Service {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return &Service{db: db, getenv: getenv, now: time.Now}
}

// Rule is the list in force: CONSOLE_ALLOW_FROM when it is set, else the
// saved list. When the saved list can't be read, the last one read
// counts; err is set only when there is none.
func (s *Service) Rule(ctx context.Context) (Rule, error) {
	if s == nil {
		return Rule{Source: SourceNone}, nil
	}
	if env := strings.TrimSpace(s.getenv(EnvVar)); env != "" {
		rule := Rule{Source: SourceEnv, EnvValue: env}
		entries, nets, err := Parse(env)
		switch {
		case err != nil:
			rule.EnvError = err.Error()
			s.warnEnv(env, err)
		case len(entries) == 0:
			// Only separators: no list
			return Rule{Source: SourceNone, EnvValue: env}, nil
		default:
			rule.Entries, rule.nets = entries, nets
		}
		return rule, nil
	}
	saved, err := s.read(ctx)
	if err != nil {
		return Rule{}, err
	}
	if len(saved.entries) == 0 {
		return Rule{Source: SourceNone}, nil
	}
	return Rule{Source: SourceSetting, Entries: saved.entries, nets: saved.nets}, nil
}

func (s *Service) warnEnv(env string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.envWarned == env {
		return
	}
	s.envWarned = env
	logging.Logf("console", "ERROR: %s: %v; only this machine may sign in to the console", EnvVar, err)
}

// Saved is the list saved in Settings, Sign-in, whatever
// CONSOLE_ALLOW_FROM says, and whether one is saved at all.
func (s *Service) Saved(ctx context.Context) (entries []string, stored bool, err error) {
	saved, err := s.read(ctx)
	return saved.entries, saved.stored, err
}

// read is the saved list, read again once cacheFor is over.
func (s *Service) read(ctx context.Context) (savedList, error) {
	s.mu.Lock()
	if s.haveRead && s.now().Sub(s.readAt) < cacheFor {
		saved := s.saved
		s.mu.Unlock()
		return saved, nil
	}
	s.mu.Unlock()
	saved, err := s.load(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if s.haveRead {
			logging.Logf("console", "WARN: reading the console network restriction: %v; the list read before stays", err)
			return s.saved, nil
		}
		return savedList{}, err
	}
	s.saved, s.readAt, s.haveRead = saved, s.now(), true
	return saved, nil
}

func (s *Service) load(ctx context.Context) (savedList, error) {
	var value sql.NullString
	err := s.db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, SettingKey).Scan(&value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return savedList{}, nil
	case err != nil && strings.Contains(err.Error(), s.db.Pick("no such table", "does not exist")):
		return savedList{}, nil
	case err != nil:
		return savedList{}, fmt.Errorf("read %s: %w", SettingKey, err)
	}
	entries, nets, err := Parse(value.String)
	if err != nil {
		// Saves check every entry, so only a hand-edited row gets here:
		// nobody but this machine, as for CONSOLE_ALLOW_FROM
		logging.Logf("console", "ERROR: the saved console network restriction: %v; only this machine may sign in to the console", err)
		lo := []*net.IPNet{{IP: net.IPv4(127, 0, 0, 0), Mask: net.CIDRMask(8, 32)}, {IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)}}
		return savedList{entries: Entries(value.String), nets: lo, stored: true}, nil
	}
	return savedList{entries: entries, nets: nets, stored: true}, nil
}

// Save saves the list for Settings, Sign-in: its entries one per line, or
// an empty value for none. The list must parse.
func (s *Service) Save(ctx context.Context, text string) error {
	entries, _, err := Parse(text)
	if err != nil {
		return err
	}
	create := s.db.Pick(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '')`)
	if _, err := s.db.Exec(ctx, create); err != nil {
		return fmt.Errorf("save %s: %w", SettingKey, err)
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, SettingKey, strings.Join(entries, "\n")); err != nil {
		return fmt.Errorf("save %s: %w", SettingKey, err)
	}
	s.Forget()
	return nil
}

// Forget drops the saved list read last, so the next check reads it
// again.
func (s *Service) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.haveRead = false
}
