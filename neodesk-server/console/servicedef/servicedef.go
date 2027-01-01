// Package servicedef keeps the service definition of the NeoDesk
// server on Windows in shape for the console's settings (the part of
// services/updateService.js that sanitizeGoServerServiceConfig was): the
// server's API stays on plain HTTP, the mesh is on, and the billing clock
// keys of the console's .env are copied into the server's environment.
//
// That is for a server that NSSM runs. The native Windows service
// (NEODESK_SUPERVISOR=windows-service) and the scheduled task have no NSSM
// settings, and on Linux the installer writes the systemd unit and the
// server reads the .env file itself, so the check leaves them alone.
package servicedef

import (
	"context"
	"os"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Result is what a check did, as the console's answers show it:
//
//	{"changed": false, "changes": [], "error": null, "needsRestart": false}
type Result struct {
	Changed bool     `json:"changed"`
	Changes []string `json:"changes"`
	// Error is the message of what stopped the check, null without one.
	Error        *string `json:"error"`
	NeedsRestart bool    `json:"needsRestart"`
}

// Options are the settings of a Service.
type Options struct {
	// Windows says the console runs on Windows (process.platform ===
	// 'win32').
	Windows bool
	// ServerService and ConsoleService are the names of the two services:
	// neodesk-server and neodesk-console, on Windows NeoDeskServer
	// and NeoDeskConsole.
	ServerService, ConsoleService string
	// ConsoleEnvPath is the console's .env file (web-nodejs/.env).
	ConsoleEnvPath string
	// Supervisor is NEODESK_SUPERVISOR. On Windows only "nssm" and ""
	// (an install that named none) mean an NSSM service.
	Supervisor string
	// Shell runs a command line through the system's shell and returns
	// what it wrote to standard output (execSync, five seconds). Nil means
	// RunShell.
	Shell func(ctx context.Context, command string) (string, error)
	// Exec runs a program without a shell (execFileSync, five seconds).
	// Nil means RunFile.
	Exec func(ctx context.Context, name string, args ...string) error
	// Stat and ReadFile reach the files. Nil means the os package.
	Stat     func(string) (os.FileInfo, error)
	ReadFile func(string) ([]byte, error)
}

// Service checks the server's service definition.
type Service struct {
	opts Options
}

// New returns a Service.
func New(opts Options) *Service {
	if opts.Shell == nil {
		opts.Shell = RunShell
	}
	if opts.Exec == nil {
		opts.Exec = RunFile
	}
	if opts.Stat == nil {
		opts.Stat = os.Stat
	}
	if opts.ReadFile == nil {
		opts.ReadFile = os.ReadFile
	}
	return &Service{opts: opts}
}

// Check brings the service definition up to date and reports what it
// changed. It does not fail: what stops it is the result's error.
func (s *Service) Check(ctx context.Context) Result {
	result := Result{Changes: []string{}}
	if !s.opts.Windows {
		return result
	}
	if err := s.checkWindows(ctx, &result); err != nil {
		message := err.Error()
		result.Error = &message
	}
	return result
}

// checkWindows is the Windows side: the NSSM services. A server that
// NSSM does not run has none.
func (s *Service) checkWindows(ctx context.Context, result *Result) error {
	if supervisor := strings.ToLower(strings.TrimSpace(s.opts.Supervisor)); supervisor != "" && supervisor != "nssm" {
		return nil
	}
	server := s.opts.ServerService
	args, err := s.opts.Shell(ctx, `nssm get "`+server+`" AppParameters 2>nul`)
	if err != nil {
		return err
	}
	if clean := StripIncompatibleGoAPITLSArgs(args, true); clean != httpx.TrimJS(args) {
		if err := s.opts.Exec(ctx, "nssm", "set", server, "AppParameters", clean); err != nil {
			return err
		}
		result.Changed = true
		result.Changes = append(result.Changes, "removed Go API TLS flags from NSSM service parameters")
	}

	// The three steps below fail quietly: a service may not exist
	if env, err := s.opts.Shell(ctx, `nssm get "`+server+`" AppEnvironmentExtra 2>nul`); err == nil {
		if text, changed := EnsureMeshEnabledInServiceEnv(env); changed {
			if s.opts.Exec(ctx, "nssm", "set", server, "AppEnvironmentExtra", text) == nil {
				result.Changed, result.NeedsRestart = true, true
				result.Changes = append(result.Changes, "set MESH_ENABLED=Y on NeoDesk Go Server NSSM environment")
			}
		}
	}
	if changed, err := s.syncBillingEnv(ctx); err == nil && changed {
		result.Changed, result.NeedsRestart = true, true
		result.Changes = append(result.Changes, "synced billing/NTP env to NeoDesk Go Server NSSM environment")
	}
	console := s.opts.ConsoleService
	if env, err := s.opts.Shell(ctx, `nssm get "`+console+`" AppEnvironmentExtra 2>nul`); err == nil {
		clean := strings.ReplaceAll(env, "HBBS_API_URL=https://localhost", "HBBS_API_URL=http://localhost")
		clean = strings.ReplaceAll(clean, "NEODESK_API_URL=https://localhost", "NEODESK_API_URL=http://localhost")
		if clean != env && s.opts.Exec(ctx, "nssm", "set", console, "AppEnvironmentExtra", clean) == nil {
			result.Changed = true
			result.Changes = append(result.Changes, "kept console Go API URLs on HTTP in NSSM environment")
		}
	}
	return nil
}

// BillingEnvKeys are the keys of the console's .env file that the server
// needs on Windows.
var billingEnvKeys = []string{
	"NTP_SERVERS",
	"BILLING_MAX_CLOCK_SKEW_MS",
	"BILLING_REQUIRE_SYNCED_CLOCK",
	"BILLING_TRUST_OS_NTP",
	"SERVER_TIMEZONE",
}

// syncBillingEnv copies the billing clock keys of the console's .env
// file into the server service's environment block.
func (s *Service) syncBillingEnv(ctx context.Context) (bool, error) {
	if _, err := s.opts.Stat(s.opts.ConsoleEnvPath); err != nil {
		return false, nil
	}
	data, err := s.opts.ReadFile(s.opts.ConsoleEnvPath)
	if err != nil {
		return false, err
	}
	vars := ParseEnvFileKeys(httpx.DecodeUTF8(data), billingEnvKeys)
	if len(vars) == 0 {
		return false, nil
	}
	server := s.opts.ServerService
	existing, err := s.opts.Shell(ctx, `nssm get "`+server+`" AppEnvironmentExtra 2>nul`)
	if err != nil {
		return false, err
	}
	merged, changed := MergeBillingEnvIntoWindowsServiceExtra(existing, vars)
	if !changed {
		return false, nil
	}
	if err := s.opts.Exec(ctx, "nssm", "set", server, "AppEnvironmentExtra", merged); err != nil {
		return false, err
	}
	return true, nil
}

// ParseEnvFileKeys reads the wanted keys out of the text of a .env file,
// as KEY=value lines (see the console's .env rules); the last line of a
// key wins.
func ParseEnvFileKeys(content string, keys []string) map[string]string {
	out := map[string]string{}
	wanted := map[string]bool{}
	for _, key := range keys {
		wanted[key] = true
	}
	for _, line := range splitCRLF(content) {
		trimmed := httpx.TrimJS(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		if key := httpx.TrimJS(trimmed[:eq]); wanted[key] {
			out[key] = httpx.TrimJS(trimmed[eq+1:])
		}
	}
	return out
}

// MergeBillingEnvIntoWindowsServiceExtra sets the billing keys in an
// environment block of KEY=value lines. The block is written again, one
// line per key in the order the keys came first, only when a value
// changed.
func MergeBillingEnvIntoWindowsServiceExtra(existing string, vars map[string]string) (string, bool) {
	var order []string
	values := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n") {
		line = httpx.TrimJS(line)
		if line == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := line[:eq]
		if _, seen := values[key]; !seen {
			order = append(order, key)
		}
		values[key] = line[eq+1:]
	}
	changed := false
	for _, key := range billingEnvKeys {
		next, ok := vars[key]
		if !ok {
			continue
		}
		if current, seen := values[key]; !seen || current != next {
			if !seen {
				order = append(order, key)
			}
			values[key] = next
			changed = true
		}
	}
	if !changed {
		return existing, false
	}
	lines := make([]string, len(order))
	for i, key := range order {
		lines[i] = key + "=" + values[key]
	}
	return strings.Join(lines, "\n"), true
}

// splitCRLF is text.split(/\r?\n/).
func splitCRLF(text string) []string {
	lines := strings.Split(text, "\n")
	for i := range lines[:len(lines)-1] {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}
