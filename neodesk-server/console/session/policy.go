package session

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Policy is how long a session lives and how many an account may have. All
// times are in milliseconds. The JSON form is what the console's API hands
// to the web app.
type Policy struct {
	// IdleTimeoutMs ends a session that long after its last counted request.
	IdleTimeoutMs int64 `json:"idle_timeout_ms"`
	// MaxAgeMs ends a session that long after sign-in, whatever happens.
	MaxAgeMs int64 `json:"max_age_ms"`
	// WarnBeforeMs is how long before the idle end the web app warns.
	WarnBeforeMs int64 `json:"warn_before_ms"`
	// MaxSessionsPerUser is the number of sessions an account may have at
	// once. 0 means any number. Without SESSION_MAX_PER_USER it is the cap
	// of DefaultMaxPerUser, and the setting "One session per account"
	// (Manager.Limit) can make it 1.
	MaxSessionsPerUser int `json:"max_sessions_per_user"`
	// MaxPerUserEnv is SESSION_MAX_PER_USER as it was set, trimmed; "" when
	// it was not set or not a number. A value here decides over the
	// setting.
	MaxPerUserEnv string `json:"-"`
	// RememberMs is how long a session lasts after a sign-in with
	// "Remember me": its cookie outlives the browser, and the session ends
	// that long after sign-in instead of after the idle timeout and the
	// absolute lifetime. 0 turns "Remember me" off. It is never below
	// MaxAgeMs.
	RememberMs int64 `json:"-"`
}

// For is the policy of one session: the policy in force, or for a
// session signed in with "Remember me" one whose idle timeout and
// absolute lifetime are both RememberMs, while "Remember me" is on.
func (p Policy) For(remembered bool) Policy {
	if remembered && p.RememberMs > 0 {
		p.IdleTimeoutMs, p.MaxAgeMs = p.RememberMs, p.RememberMs
	}
	return p
}

const (
	minIdleMs       = 60 * 1000
	maxIdleMs       = 24 * 60 * 60 * 1000
	defaultIdleMs   = 30 * 60 * 1000
	minMaxAgeMs     = 5 * 60 * 1000
	maxMaxAgeMs     = 7 * 24 * 60 * 60 * 1000
	defaultMaxAgeMs = 24 * 60 * 60 * 1000
	defaultWarnMs   = 60 * 1000
	minWarnMs       = 15 * 1000
	maxWarnMs       = 10 * 60 * 1000
	maxMaxPerUser   = 1000
	// "Remember me": 30 days unless set, at most 90 days
	defaultRememberMs = 30 * 24 * 60 * 60 * 1000
	maxRememberMs     = 90 * 24 * 60 * 60 * 1000
)

// DefaultMaxPerUser is how many sessions an account may have at once when
// SESSION_MAX_PER_USER is not set and "One session per account" is off: a
// person's browsers and devices, with the least recently used one ended
// at a sign-in beyond it.
const DefaultMaxPerUser = 10

// PolicyFromEnv reads the policy from the environment:
//
//	SESSION_IDLE_TIMEOUT   default 30 minutes, 1 minute to 24 hours
//	SESSION_MAX_AGE        default 24 hours, 5 minutes to 7 days, never below the idle timeout
//	SESSION_IDLE_WARN_MS   default 1 minute, 15 seconds to the idle timeout or 10 minutes
//	SESSION_MAX_PER_USER   not set by default, 0 (no limit) to 1000
//	SESSION_REMEMBER_MAX_AGE  default 30 days, SESSION_MAX_AGE to 90 days; 0 turns "Remember me" off
//
// The first three and SESSION_REMEMBER_MAX_AGE take the leading whole
// number of the value, and a value without one, or one that is not above
// zero, gives the default; SESSION_REMEMBER_MAX_AGE=0 is off.
// SESSION_MAX_PER_USER must be digits only; empty or anything else counts
// as not set, and then the account's limit is DefaultMaxPerUser, or 1 with
// the setting "One session per account" (Manager.Limit).
func PolicyFromEnv(getenv func(string) string) Policy {
	idle := clamp(leadingInt(getenv("SESSION_IDLE_TIMEOUT"), defaultIdleMs), minIdleMs, maxIdleMs)
	maxAge := clamp(leadingInt(getenv("SESSION_MAX_AGE"), defaultMaxAgeMs), minMaxAgeMs, maxMaxAgeMs)
	if maxAge < idle {
		maxAge = idle
	}
	warn := clamp(leadingInt(getenv("SESSION_IDLE_WARN_MS"), defaultWarnMs), minWarnMs, min(idle, maxWarnMs))
	p := Policy{
		IdleTimeoutMs:      idle,
		MaxAgeMs:           maxAge,
		WarnBeforeMs:       warn,
		MaxSessionsPerUser: DefaultMaxPerUser,
		RememberMs:         rememberFromEnv(getenv("SESSION_REMEMBER_MAX_AGE"), maxAge),
	}
	raw := httpx.TrimJS(getenv("SESSION_MAX_PER_USER"))
	if n := digitsOnly(raw, -1); n >= 0 {
		p.MaxSessionsPerUser = int(min(maxMaxPerUser, n))
		p.MaxPerUserEnv = raw
	}
	return p
}

// rememberFromEnv reads SESSION_REMEMBER_MAX_AGE: 0 is off, anything else
// is read as the other lifetimes and kept between the absolute lifetime
// and 90 days.
func rememberFromEnv(raw string, maxAge int64) int64 {
	if digitsOnly(raw, -1) == 0 {
		return 0
	}
	return clamp(leadingInt(raw, defaultRememberMs), maxAge, max(maxAge, maxRememberMs))
}

// CleanupInterval is how often ended sessions are swept: the idle timeout,
// but not more often than every 5 minutes and at least once an hour.
func (p Policy) CleanupInterval() time.Duration {
	return time.Duration(max(5*60*1000, min(60*60*1000, p.IdleTimeoutMs))) * time.Millisecond
}

// ActivityWriteMs is how long the stored last activity may lag behind the
// session's last counted request: a minute, or a quarter of an idle
// timeout under four minutes. Within it a request does not write the
// session's row unless a handler changed the session, so a busy console
// commits one session write a minute instead of one a request. The web
// app's activity ping (Session.RecordActivity) is written every time.
func (p Policy) ActivityWriteMs() int64 {
	return max(1, min(60*1000, p.IdleTimeoutMs/4))
}

// normalized makes a policy given in the options usable: an idle timeout of
// at least a minute and an absolute lifetime of at least the idle timeout.
// The zero Policy becomes the defaults.
func (p Policy) normalized() Policy {
	def := PolicyFromEnv(func(string) string { return "" })
	if p == (Policy{}) {
		return def
	}
	if p.IdleTimeoutMs <= 0 {
		p.IdleTimeoutMs = def.IdleTimeoutMs
	}
	p.IdleTimeoutMs = max(minIdleMs, p.IdleTimeoutMs)
	if p.MaxAgeMs <= 0 {
		p.MaxAgeMs = def.MaxAgeMs
	}
	p.MaxAgeMs = max(p.IdleTimeoutMs, p.MaxAgeMs)
	if p.WarnBeforeMs <= 0 {
		p.WarnBeforeMs = def.WarnBeforeMs
	}
	if p.RememberMs > 0 {
		p.RememberMs = max(p.MaxAgeMs, p.RememberMs)
	}
	if p.MaxSessionsPerUser < 0 {
		p.MaxSessionsPerUser = def.MaxSessionsPerUser
		p.MaxPerUserEnv = ""
	}
	return p
}

func clamp(n, lo, hi int64) int64 {
	return min(hi, max(lo, n))
}

// leadingInt reads a value as JavaScript's parseInt(value, 10) does: white
// space, an optional sign, then digits, and whatever follows is ignored. It
// answers fallback unless the number is above zero.
func leadingInt(raw string, fallback int64) int64 {
	n, ok := httpx.ParseJSInt(raw)
	if !ok || n <= 0 || math.IsInf(n, 0) {
		return fallback
	}
	if n >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}

// digitsOnly reads a value that must be digits only after trimming.
func digitsOnly(raw string, fallback int64) int64 {
	s := httpx.TrimJS(raw)
	if s == "" {
		return fallback
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return fallback
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}

// The reasons a session ended, as stored in panel_sessions.end_reason.
const (
	ReasonLogout    = "logout"
	ReasonReplaced  = "replaced"
	ReasonIdle      = "idle"
	ReasonMaxAge    = "max_age"
	ReasonRevoked   = "revoked"
	ReasonDestroyed = "destroyed"
	// ReasonLimit ends the least recently used session when a sign-in
	// goes beyond the account's limit of several sessions; ReasonReplaced
	// is the same with a limit of one.
	ReasonLimit = "limit"
	// ReasonSignedOut ends a session the account signed out from another
	// browser (Signed-in devices).
	ReasonSignedOut = "signed_out"
	// ReasonEndedByAdmin ends a session someone who manages accounts
	// ended from the user's page.
	ReasonEndedByAdmin = "ended_by_admin"
	// ReasonUnreadable ends a row whose stored session is not one the
	// console can read.
	ReasonUnreadable = "unreadable"
	// ReasonOutsideNetwork ends a session whose request came from an
	// address outside the console network restriction (package
	// allowfrom, Manager.RestrictAddresses).
	ReasonOutsideNetwork = "outside_network"
)

// cleanIP trims an address, removes the ::ffff: prefix of an IPv4 address
// on an IPv6 socket and cuts it at 128 characters.
func cleanIP(ip string) string {
	s := httpx.TrimJS(ip)
	s = strings.TrimPrefix(s, "::ffff:")
	return cut(s, 128)
}

// cleanUserAgent trims a user agent and cuts it at 512 characters.
func cleanUserAgent(ua string) string {
	return cut(httpx.TrimJS(ua), 512)
}

var fingerprintPattern = regexp.MustCompile(`^[A-Za-z0-9_.=+/-]{8,128}$`)

// cleanFingerprint answers the browser's fingerprint if it is 8 to 128
// characters of letters, digits and _ . = + / -, and "" otherwise.
func cleanFingerprint(fp string) string {
	s := httpx.TrimJS(fp)
	if !fingerprintPattern.MatchString(s) {
		return ""
	}
	return s
}

// cut shortens s to n characters as JavaScript counts them (UTF-16 units).
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	units := utf16.Encode([]rune(s))
	if len(units) <= n {
		return s
	}
	return string(utf16.Decode(units[:n]))
}
