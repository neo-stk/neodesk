package listen

import (
	"os"
	"regexp"
	"runtime"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

// ResolvePort is the port a console listener uses: the configured one,
// unless it is not above zero (then fallback) or below 1024 while the
// process may not bind such ports (then fallback, with a warning). label
// names the listener in the warning ("HTTP", "HTTPS").
func ResolvePort(configured, fallback int, label string, canBindLow func() bool, logf func(format string, args ...any)) int {
	if configured <= 0 {
		return fallback
	}
	if configured <= 1023 && !canBindLow() {
		logf("WARNING: %s port %d requires root or CAP_NET_BIND_SERVICE; using %d instead", label, configured, fallback)
		logf("  → Set HTTPS_PORT=5443 (or CONSOLE_PORT=3375) in .env, use a reverse proxy on :443, or grant CAP_NET_BIND_SERVICE in the systemd unit")
		return fallback
	}
	return configured
}

// CanBindLowPorts reports whether the process counts as one that may
// bind ports below 1024: it runs as root, NEODESK_HAS_BIND_SERVICE is
// on (envvar.Switch), or (on Linux) it has CAP_NET_BIND_SERVICE among its
// effective capabilities.
func CanBindLowPorts(getenv func(string) string) bool {
	if os.Getuid() == 0 {
		return true
	}
	if envvar.SwitchOr(getenv("NEODESK_HAS_BIND_SERVICE"), false) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	return capabilityBit(string(status))
}

var capEffLine = regexp.MustCompile(`(?m)^CapEff:\s*([0-9a-fA-F]+)`)

// capNetBindService is the bit of CAP_NET_BIND_SERVICE in a capability
// set.
const capNetBindService = 10

// capabilityBit reads whether the CapEff line of /proc/self/status has
// CAP_NET_BIND_SERVICE.
func capabilityBit(status string) bool {
	m := capEffLine.FindStringSubmatch(status)
	if m == nil {
		return false
	}
	value, err := strconv.ParseUint(m[1], 16, 64)
	if err != nil {
		return false
	}
	return value&(1<<capNetBindService) != 0
}
