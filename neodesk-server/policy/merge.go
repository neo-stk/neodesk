package policy

import (
	"math"
	"net"
	"slices"
	"strings"
)

// A device can be in several organizations, each with its own policies.
// Merge makes the one policy that is in force on it: per setting the
// strictest value any of them set, so no organization's rule is undone by
// another's. A setting an organization left out asks for nothing.

// NoAddress is the ip_allowlist of a device whose organizations allow no
// address in common: an address nobody connects from. An empty list would
// allow every address.
const NoAddress = "0.0.0.0/32"

// pick chooses between two values of one setting; ok is false when one of
// them has the wrong type.
type pick func(a, b any) (v any, ok bool)

// strictest are the settings of the policy groups and which of two values
// is the stricter one.
var strictest = map[string]map[string]pick{
	"connection": {
		"mode":                         connectionMode,
		"max_session_duration_minutes": shorter,
		"idle_lock_timeout_minutes":    shorter,
		"wallpaper":                    firstOf("hide_always", "hide_during_session", "show"),
	},
	"features": {
		"allow_file_transfer": prefer(false),
		"allow_clipboard":     prefer(false),
		"allow_audio":         prefer(false),
		"allow_recording":     prefer(false),
		"allow_printing":      prefer(false),
	},
	"security": {
		"require_2fa":              prefer(true),
		"password_min_length":      larger,
		"password_require_special": prefer(true),
		"password_max_age_days":    shorter,
		"allowed_operators":        inBoth(sameText),
		"allow_uninstall":          prefer(false),
		"share_idle_time":          prefer(false),
		"allow_shell":              prefer(false),
		"allow_shell_signed_out":   prefer(false),
		"shell_login":              firstOf("device_password", "account"),
		"auto_update_headless":     prefer(false),

		"require_security_chip":      prefer(true),
		"refuse_unverified_sessions": prefer(true),
	},
	"network": {
		"block_direct_p2p":      prefer(true),
		"allowed_relay_servers": inBoth(narrowerRelay),
		"ip_allowlist":          inBoth(narrowerRange),
		"ip_blocklist":          inEither,
	},
	"update": {
		"auto_update": prefer(false),
		"channel":     firstOf("stable", "beta"),
	},
}

// needsAll are the switches that are off until somebody switches them on,
// and that open something or replace a server's program: on a device of
// several organizations every one of them has to, so none does it for
// another. Everywhere else a setting an organization left out asks for
// nothing.
var needsAll = map[string][]string{"security": {"allow_shell_signed_out", "auto_update_headless"}}

// SwitchedOn reports whether a policy switches such a setting on.
func SwitchedOn(policy map[string]any, group, setting string) bool {
	settings, _ := policy[group].(map[string]any)
	on, _ := settings[setting].(bool)
	return on
}

// Merges reports whether Merge knows the setting.
func Merges(group, setting string) bool { return strictest[group][setting] != nil }

// Merge is the policy of a device whose organizations have these policies,
// each as {group: {setting: value}}. A group or value of the wrong type
// stays as it is stored, so a caller that refuses a damaged policy still
// does. When the organizations' allowed operators have no account in
// common nobody may connect without asking, which is the mode ask_always;
// when their address ranges have none in common, ip_allowlist is
// NoAddress; when they have no relay server in common, the first
// organization's list stands, since a session needs one.
func Merge(policies []map[string]any) map[string]any {
	out := map[string]any{}
	if len(policies) == 1 {
		for group, v := range policies[0] {
			out[group] = v
		}
		return out
	}
	nobody := false
	for _, p := range policies {
		for group, raw := range p {
			next, isObject := raw.(map[string]any)
			have, seen := out[group]
			current, currentIsObject := have.(map[string]any)
			if seen && !currentIsObject {
				continue
			}
			if !isObject {
				out[group] = raw
				continue
			}
			if !seen {
				current = map[string]any{}
				out[group] = current
			}
			for setting, v := range next {
				before, set := current[setting]
				if !set || before == nil {
					current[setting] = v
					continue
				}
				choose := strictest[group][setting]
				if choose == nil || v == nil {
					continue
				}
				got, ok := choose(before, v)
				if !ok {
					if _, fits := choose(before, before); fits {
						got = v
					} else {
						got = before
					}
				} else if list, isList := got.([]any); isList && len(list) == 0 && len(before.([]any)) > 0 {
					switch setting {
					case "allowed_operators":
						nobody, got = true, before
					case "ip_allowlist":
						got = []any{NoAddress}
					default:
						got = before
					}
				}
				current[setting] = got
			}
		}
	}
	for group, settings := range needsAll {
		merged, isObject := out[group].(map[string]any)
		for _, setting := range settings {
			if _, set := merged[setting]; !isObject || !set {
				continue
			}
			for _, p := range policies {
				if !SwitchedOn(p, group, setting) {
					merged[setting] = false
				}
			}
		}
	}
	if nobody {
		connection, isObject := out["connection"].(map[string]any)
		if _, seen := out["connection"]; !seen {
			connection, isObject = map[string]any{}, true
			out["connection"] = connection
		}
		if _, isText := connection["mode"].(string); isObject && (isText || connection["mode"] == nil) {
			connection["mode"] = "ask_always"
		}
	}
	return out
}

func prefer(want bool) pick {
	return func(a, b any) (any, bool) {
		x, ok1 := a.(bool)
		y, ok2 := b.(bool)
		if x == want {
			return x, ok1 && ok2
		}
		return y, ok1 && ok2
	}
}

// firstOf takes the value that comes first in order; one that isn't in it
// comes last.
func firstOf(order ...string) pick {
	rank := func(s string) int {
		if i := slices.Index(order, strings.TrimSpace(s)); i >= 0 {
			return i
		}
		return len(order)
	}
	return func(a, b any) (any, bool) {
		x, ok1 := a.(string)
		y, ok2 := b.(string)
		if rank(y) < rank(x) {
			return y, ok1 && ok2
		}
		return x, ok1 && ok2
	}
}

// connectionMode takes ask_always before attended before unattended. A mode
// this server doesn't know counts as attended, as the unattended access
// rule reads it, and an empty one is none.
func connectionMode(a, b any) (any, bool) {
	rank := func(s string) int {
		switch strings.TrimSpace(s) {
		case "ask_always":
			return 0
		case "unattended":
			return 2
		case "":
			return 3
		}
		return 1
	}
	x, ok1 := a.(string)
	y, ok2 := b.(string)
	if rank(y) < rank(x) {
		return y, ok1 && ok2
	}
	return x, ok1 && ok2
}

// LeavesMode reports whether one of the organizations with these policies
// sets no connection mode, which leaves unattended access to the device's
// own access policy.
func LeavesMode(policies []map[string]any) bool {
	return slices.ContainsFunc(policies, func(p map[string]any) bool {
		connection, isObject := p["connection"].(map[string]any)
		mode, isText := connection["mode"].(string)
		return p["connection"] == nil || isObject && (connection["mode"] == nil || isText && strings.TrimSpace(mode) == "")
	})
}

func larger(a, b any) (any, bool) {
	x, ok1 := a.(float64)
	y, ok2 := b.(float64)
	return math.Max(x, y), ok1 && ok2
}

// shorter takes the smaller limit; 0 is no limit.
func shorter(a, b any) (any, bool) {
	x, ok1 := a.(float64)
	y, ok2 := b.(float64)
	if x == 0 || (y != 0 && y < x) {
		return y, ok1 && ok2
	}
	return x, ok1 && ok2
}

// inBoth keeps what both lists allow; an empty list allows everything.
// narrower is the entry both a and b allow, "" when they have nothing in
// common.
func inBoth(narrower func(a, b string) string) pick {
	return func(a, b any) (any, bool) {
		x, ok1 := texts(a)
		y, ok2 := texts(b)
		if !ok1 || !ok2 {
			return nil, false
		}
		if len(x) == 0 {
			return b, true
		}
		if len(y) == 0 {
			return a, true
		}
		out := []any{}
		for _, p := range x {
			for _, q := range y {
				if n := narrower(p, q); n != "" && !slices.Contains(out, any(n)) {
					out = append(out, n)
				}
			}
		}
		return out, true
	}
}

// inEither keeps what one of the lists blocks, sorted, so the order of the
// organizations changes nothing.
func inEither(a, b any) (any, bool) {
	x, ok1 := texts(a)
	y, ok2 := texts(b)
	if !ok1 || !ok2 {
		return nil, false
	}
	all := append(x, y...)
	slices.Sort(all)
	out := []any{}
	for _, entry := range slices.Compact(all) {
		out = append(out, entry)
	}
	return out, true
}

// texts are the entries of a list of texts without blank ones.
func texts(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, item := range list {
		text, isText := item.(string)
		if !isText {
			return nil, false
		}
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	return out, true
}

func sameText(a, b string) string {
	if a == b {
		return a
	}
	return ""
}

// narrowerRelay is the entry with the port when only one of two for the
// same host names one.
func narrowerRelay(a, b string) string {
	switch {
	case relayAllowed(a, b):
		return b
	case relayAllowed(b, a):
		return a
	}
	return ""
}

// narrowerRange is the smaller of two address ranges when one holds the
// other; ranges either nest or have nothing in common.
func narrowerRange(a, b string) string {
	x, y := addressRange(a), addressRange(b)
	if x == nil || y == nil {
		return ""
	}
	xOnes, xBits := x.Mask.Size()
	yOnes, yBits := y.Mask.Size()
	switch {
	case xBits != yBits:
		return ""
	case xOnes <= yOnes && x.Contains(y.IP):
		return b
	case yOnes < xOnes && y.Contains(x.IP):
		return a
	}
	return ""
}

func addressRange(text string) *net.IPNet {
	if _, n, err := net.ParseCIDR(text); err == nil {
		return n
	}
	ip := net.ParseIP(text)
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)}
	}
	return &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
}
