package config

import (
	"log"
	"net"
	"os"
	"strings"
	"testing"
)

func TestValidateAdminInterface(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		port      int
		password  string
		wantError bool
	}{
		{name: "disabled without password"},
		{name: "enabled with password", port: 21115, password: "correct horse battery staple"},
		{name: "enabled without password", port: 21115, wantError: true},
		{name: "enabled with whitespace password", port: 21115, password: " \t", wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.AdminPort = tt.port
			cfg.AdminPassword = tt.password

			err := cfg.ValidateAdminInterface()
			if (err != nil) != tt.wantError {
				t.Fatalf("ValidateAdminInterface() error = %v, wantError %v", err, tt.wantError)
			}
		})
	}
}

func TestLoadEnv_GOAPIPortPrecedenceOverAPIPort(t *testing.T) {
	t.Setenv("GO_API_PORT", "21114")
	t.Setenv("API_PORT", "21121")

	cfg := DefaultConfig()
	cfg.APIPort = 9999
	cfg.LoadEnv()

	if cfg.APIPort != 21114 {
		t.Fatalf("APIPort = %d, want 21114 (GO_API_PORT should win over API_PORT)", cfg.APIPort)
	}
}

func TestLoadEnv_APIPortLegacyFallback(t *testing.T) {
	t.Setenv("GO_API_PORT", "")
	os.Unsetenv("GO_API_PORT")
	t.Setenv("API_PORT", "21121")

	cfg := DefaultConfig()
	cfg.APIPort = 9999
	cfg.LoadEnv()

	if cfg.APIPort != 21121 {
		t.Fatalf("APIPort = %d, want 21121 (legacy API_PORT-only installs)", cfg.APIPort)
	}
}

// API_ALLOW_FROM takes IPs and CIDRs; a reload without it, or with a
// value that does not parse, leaves no address.
func TestLoadEnv_APIAllowFrom(t *testing.T) {
	t.Setenv("API_ALLOW_FROM", "192.0.2.7, 198.51.100.0/24,2001:db8::/32")
	cfg := DefaultConfig()
	cfg.LoadEnv()
	if len(cfg.APIAllowFrom) != 3 {
		t.Fatalf("APIAllowFrom = %v, want three entries", cfg.APIAllowFrom)
	}
	for _, ip := range []string{"192.0.2.7", "198.51.100.42", "2001:db8::1"} {
		found := false
		for _, n := range cfg.APIAllowFrom {
			found = found || n.Contains(net.ParseIP(ip))
		}
		if !found {
			t.Errorf("%s is not in APIAllowFrom %v", ip, cfg.APIAllowFrom)
		}
	}
	if cfg.APIAllowFrom[0].Contains(net.ParseIP("192.0.2.8")) {
		t.Errorf("the single address 192.0.2.7 took in 192.0.2.8")
	}

	t.Setenv("API_ALLOW_FROM", "")
	cfg.LoadEnv()
	if cfg.APIAllowFrom != nil {
		t.Fatalf("APIAllowFrom after a reload without the setting = %v", cfg.APIAllowFrom)
	}

	t.Setenv("API_ALLOW_FROM", "192.0.2.7,not-an-address")
	cfg.LoadEnv()
	if cfg.APIAllowFrom != nil {
		t.Fatalf("APIAllowFrom with an entry that does not parse = %v", cfg.APIAllowFrom)
	}
}

func TestDefaultConfig_LegacyOutboundIsSecureByDefault(t *testing.T) {
	if DefaultConfig().AllowLegacyOutbound {
		t.Fatal("AllowLegacyOutbound must be disabled by default")
	}
}

func TestConnectionSettingsSnapshotConcurrentApply(t *testing.T) {
	cfg := DefaultConfig()
	done := make(chan struct{})

	go func() {
		for i := 0; i < 1000; i++ {
			cfg.ApplyConnectionSettings(ConnectionSettings{
				Mode:           "relay_only",
				P2PFallbackMs:  3000,
				SameNATRelay:   false,
				P2PFirst:       false,
				AlwaysUseRelay: true,
			})
		}
		close(done)
	}()

	for i := 0; i < 1000; i++ {
		settings := cfg.ConnectionSettings()
		if settings.P2PFallbackMs < 0 {
			t.Fatalf("invalid snapshot: %+v", settings)
		}
	}
	<-done
}

// L35, L36: ENROLLMENT_MODE alone is the first default, not a value that
// replaces the console's at every start.
func TestLoadEnv_EnrollmentModeIsADefaultWithoutTheOverride(t *testing.T) {
	t.Setenv("ENROLLMENT_MODE", "open")
	t.Setenv("ENROLLMENT_MODE_ENV_OVERRIDE", "")

	cfg := DefaultConfig()
	cfg.LoadEnv()

	if cfg.EnrollmentMode != EnrollmentModeOpen || !cfg.EnrollmentModeFromEnv {
		t.Fatalf("EnrollmentMode = %q (from env %v), want %q from the environment",
			cfg.EnrollmentMode, cfg.EnrollmentModeFromEnv, EnrollmentModeOpen)
	}
	if cfg.EnrollmentModeEnvOverride {
		t.Fatal("ENROLLMENT_MODE without ENROLLMENT_MODE_ENV_OVERRIDE=Y must not override the console's mode")
	}
}

func TestLoadEnv_EnrollmentModeOverrideForcesTheEnvironment(t *testing.T) {
	for _, marker := range []string{"Y", "yes", "true", "1", "on", " ON "} {
		t.Setenv("ENROLLMENT_MODE", "locked")
		t.Setenv("ENROLLMENT_MODE_ENV_OVERRIDE", marker)

		cfg := DefaultConfig()
		cfg.LoadEnv()

		if cfg.EnrollmentMode != EnrollmentModeLocked || !cfg.EnrollmentModeEnvOverride {
			t.Fatalf("ENROLLMENT_MODE_ENV_OVERRIDE=%s: mode %q, override %v; want locked, forced",
				marker, cfg.EnrollmentMode, cfg.EnrollmentModeEnvOverride)
		}
	}
}

// A reload without ENROLLMENT_MODE drops what an earlier read of the
// environment said.
func TestLoadEnv_EnrollmentModeMarksClearWhenTheVariableIsGone(t *testing.T) {
	t.Setenv("ENROLLMENT_MODE", "locked")
	t.Setenv("ENROLLMENT_MODE_ENV_OVERRIDE", "Y")
	cfg := DefaultConfig()
	cfg.LoadEnv()

	t.Setenv("ENROLLMENT_MODE", "")
	cfg.LoadEnv()
	if cfg.EnrollmentModeFromEnv || cfg.EnrollmentModeEnvOverride {
		t.Fatalf("after the variable is gone: from env %v, override %v; want neither",
			cfg.EnrollmentModeFromEnv, cfg.EnrollmentModeEnvOverride)
	}
}

func TestLoadEnv_EntrypointDefaultIsNotExplicit(t *testing.T) {
	t.Setenv("ENROLLMENT_MODE", "managed")
	t.Setenv("ENROLLMENT_MODE_ENV_OVERRIDE", "N")

	cfg := DefaultConfig()
	cfg.LoadEnv()

	if cfg.EnrollmentMode != EnrollmentModeManaged {
		t.Fatalf("EnrollmentMode = %q, want %q", cfg.EnrollmentMode, EnrollmentModeManaged)
	}
	if cfg.EnrollmentModeEnvOverride {
		t.Fatal("entrypoint-generated enrollment mode must not override panel state")
	}
}

// TestUnusableValuesAreLogged: a value a setting can't take leaves the
// setting as it was, and the log names the variable.
func TestUnusableValuesAreLogged(t *testing.T) {
	for name, value := range map[string]string{
		"SIGNAL_PORT": "2111O", "GO_API_PORT": "x", "API_PORT": "21114/tcp",
		"LOG_FORMAT": "xml", "LOG_LEVEL": "loud", "ENROLLMENT_MODE": "manged",
	} {
		t.Run(name, func(t *testing.T) {
			for _, other := range []string{"SIGNAL_PORT", "PORT", "GO_API_PORT", "API_PORT", "LOG_FORMAT", "LOG_LEVEL", "ENROLLMENT_MODE"} {
				t.Setenv(other, "")
			}
			t.Setenv(name, value)
			var logged strings.Builder
			before := log.Writer()
			log.SetOutput(&logged)
			defer log.SetOutput(before)
			cfg, want := DefaultConfig(), DefaultConfig()
			cfg.LoadEnv()
			if cfg.SignalPort != want.SignalPort || cfg.APIPort != want.APIPort || cfg.LogFormat != want.LogFormat ||
				cfg.LogLevel != want.LogLevel || cfg.EnrollmentMode != want.EnrollmentMode || cfg.EnrollmentModeFromEnv {
				t.Errorf("%s=%s changed a setting: %+v", name, value, cfg)
			}
			if !strings.Contains(logged.String(), name+"=") {
				t.Errorf("the log doesn't name %s: %q", name, logged.String())
			}
		})
	}
}

// TestNumbersFromTheEnvironment: a number the setting takes counts, anything
// else leaves the value as it was.
func TestNumbersFromTheEnvironment(t *testing.T) {
	for _, c := range []struct {
		name, value string
		read        func(*Config) int
		want        int
	}{
		{"RELAY_PORT", " 31117 ", func(c *Config) int { return c.RelayPort }, 31117},
		{"RELAY_PORT", "-1", func(c *Config) int { return c.RelayPort }, DefaultConfig().RelayPort},
		{"SIGNAL_RATE_LIMIT_PER_IP", "0", func(c *Config) int { return c.SignalRateLimitPerIP }, 0},
		{"MESH_RATE_LIMIT", "0", func(c *Config) int { return c.MeshRateLimit }, DefaultConfig().MeshRateLimit},
		{"MESH_RATE_LIMIT", "many", func(c *Config) int { return c.MeshRateLimit }, DefaultConfig().MeshRateLimit},
		{"RELAY_MAX_CONNS_PER_IP", "-1", func(c *Config) int { return c.RelayMaxConnsIP }, -1},
	} {
		t.Run(c.name+"="+c.value, func(t *testing.T) {
			t.Setenv(c.name, c.value)
			cfg := DefaultConfig()
			cfg.LoadEnv()
			if got := c.read(cfg); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}
