package mail

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

// settingKey is the row of the settings table with the SMTP configuration.
const settingKey = "smtp_config"

// MaskedPass stands for a stored password in every answer of the settings
// routes. A save that sends it back keeps the stored password.
const MaskedPass = "********"

// defaultFrom is the sender when the configuration names none.
const defaultFrom = "neodesk@localhost"

// Config is an SMTP configuration: the stored one, or the one made from
// the environment. Its members are JavaScript values, as the console had
// them.
//
// As JSON it is what the settings page gets: the password is never in it,
// only "********" when one is set.
type Config struct {
	doc jsjson.Value
}

func (c *Config) get(name string) jsjson.Value { return c.doc.Get(name) }

// signature is JSON.stringify(config): two configurations with the same
// signature were the same configuration to the console.
func (c *Config) signature() string { return stringify(c.doc) }

// MarshalJSON writes the configuration as GET .../smtp answers it:
// configured, host, port, secure, user, pass ("********" or ""), from,
// alert_email and, when the configuration holds it as a flag, tls_verify.
// A port the configuration does not have is left out. (No configuration at all is
// {"configured":false}; GetSMTPSettings answers that for a nil *Config,
// which encoding/json would write as null.)
func (c *Config) MarshalJSON() ([]byte, error) {
	if c == nil || !c.get("host").Truthy() {
		return []byte(`{"configured":false}`), nil
	}
	or := func(name string) jsjson.Value {
		if v := c.get(name); v.Truthy() {
			return v
		}
		return jsjson.OfText("")
	}
	pass := ""
	if c.get("pass").Truthy() {
		pass = MaskedPass
	}
	out := jsjson.Value{}.With("configured", jsjson.OfBool(true)).With("host", c.get("host")).With("port", c.get("port")).
		With("secure", jsjson.OfBool(c.get("secure").Truthy())).With("user", or("user")).With("pass", jsjson.OfText(pass)).
		With("from", or("from")).With("alert_email", or("alert_email"))
	if v := c.get(tlsVerifyMember); v.Kind() == jsjson.Bool {
		out = out.With(tlsVerifyMember, v)
	}
	return out.MarshalJSON()
}

// configFromText reads the stored row: a configuration when the text is a
// JSON object whose host is set, nil for everything else.
func configFromText(text string) *Config {
	if text == "" {
		return nil
	}
	doc, err := parseJSON(text)
	if err != nil || !doc.Get("host").Truthy() {
		return nil
	}
	return &Config{doc: doc}
}

// Ready reports whether the console can send mail: there is a mail service
// and it has SMTP settings.
func (s *Service) Ready(ctx context.Context) bool {
	return s != nil && s.LoadSMTPConfig(ctx) != nil
}

// LoadSMTPConfig returns the SMTP configuration in use, or nil when there
// is none: the stored one when the row holds a JSON object whose host is
// set, else the one of the environment when SMTP_HOST is set. A row that
// cannot be read or is no such object counts as missing.
func (s *Service) LoadSMTPConfig(ctx context.Context) *Config {
	cfg, _, _ := s.loadSMTP(ctx)
	return cfg
}

// Where the SMTP configuration in use comes from (SMTPSource).
const (
	SMTPFromStore = "stored"      // saved in the console
	SMTPFromEnv   = "environment" // SMTP_HOST and the other SMTP_ variables
	SMTPNone      = ""            // there is none
)

// SMTPEnvVars are the variables an SMTP configuration from the
// environment is read from, by the configuration's field.
var SMTPEnvVars = map[string]string{
	"host": "SMTP_HOST", "port": "SMTP_PORT", "secure": "SMTP_SECURE", "user": "SMTP_USER",
	"pass": "SMTP_PASS", "from": "SMTP_FROM", "alert_email": "SMTP_ALERT_EMAIL",
}

// The defaults of an SMTP configuration from the environment, by field.
const (
	DefaultSMTPPort   = 587
	DefaultSMTPSecure = false
	DefaultSMTPFrom   = defaultFrom
)

// SMTPSource says where the SMTP configuration in use comes from, as
// LoadSMTPConfig picks it: the stored one wins over the environment.
func (s *Service) SMTPSource(ctx context.Context) string {
	_, source, _ := s.loadSMTP(ctx)
	return source
}

// loadSMTP is LoadSMTPConfig with where the configuration came from, and
// the error when the stored one could not be read.
func (s *Service) loadSMTP(ctx context.Context) (*Config, string, error) {
	text, ok, err := getSetting(ctx, s.opts.DB, settingKey)
	if err == nil && ok {
		if cfg := configFromText(text); cfg != nil {
			return cfg, SMTPFromStore, nil
		}
	}
	host := s.getenv(SMTPEnvVars["host"])
	if host == "" {
		return nil, SMTPNone, err
	}
	orDefault := func(name, fallback string) string {
		if v := s.getenv(name); v != "" {
			return v
		}
		return fallback
	}
	port, _ := httpx.ParseJSInt(orDefault("SMTP_PORT", strconv.Itoa(DefaultSMTPPort)))
	doc := jsjson.Value{}.With("host", jsjson.OfText(host)).With("port", jsjson.OfNumber(port)).
		With("secure", jsjson.OfBool(envvar.SwitchOr(s.getenv("SMTP_SECURE"), DefaultSMTPSecure))).
		With("user", jsjson.OfText(s.getenv("SMTP_USER"))).With("pass", jsjson.OfText(s.getenv("SMTP_PASS"))).
		With("from", jsjson.OfText(orDefault("SMTP_FROM", defaultFrom))).With("alert_email", jsjson.OfText(s.getenv("SMTP_ALERT_EMAIL"))).
		With(tlsVerifyMember, jsjson.OfBool(s.opts.TLSVerify))
	return &Config{doc: doc}, SMTPFromEnv, err
}

// GetAlertEmail returns the address alerts and warnings go to when nothing
// else names one: the configuration's alert_email without the white space
// around it, or "" when there is none. The error is the TypeError the
// console threw for a stored value it could not make text of.
func (s *Service) GetAlertEmail(ctx context.Context) (string, error) {
	cfg := s.LoadSMTPConfig(ctx)
	if cfg == nil || !cfg.get("alert_email").Truthy() {
		return "", nil
	}
	text, err := cfg.get("alert_email").Text()
	if err != nil {
		return "", err
	}
	return jsjson.WellFormed(jsbind.Trim(text)), nil
}

// transporter is a configuration made ready for sending: what
// nodemailer.createTransport was given, and what nodemailer did with it.
type transporter struct {
	config    *Config
	signature string
	settings  Settings
	// refusal is set when no connection is opened with these options:
	// errInvalidConfig, or the error nodemailer failed with for
	// credentials it could not make text of. The Transport is not called
	// then.
	refusal error
}

// tlsVerify is options.tls.rejectUnauthorized: the configuration's
// tls_verify when it is true or false, else the console's default. A value
// of another type (null, a number, text) was never written by a save and
// does not turn the check off.
func (s *Service) tlsVerify(cfg *Config) bool {
	if v := cfg.get(tlsVerifyMember); v.Kind() == jsjson.Bool {
		return v.Truthy()
	}
	return s.opts.TLSVerify
}

// errInvalidConfig is what sending and the connection test fail with for
// a stored configuration whose host is no text or whose port is no whole
// number from 1 to 65535: a row edited by hand or written by another
// version, which no save stores.
var errInvalidConfig = errors.New("Invalid SMTP configuration")

// newTransporter works out what nodemailer makes of the configuration.
//
// The host has to be text and the port a number, or text of one, that is
// whole and from 1 to 65535; a port that is not set (missing, null, 0,
// false, the empty text, NaN) is 587. Anything else makes the
// configuration invalid. nodemailer connects with TLS for any
// options.secure that is truthy (also the text "false"), and signs in
// with user and pass as text.
func (s *Service) newTransporter(cfg *Config) *transporter {
	t := &transporter{config: cfg, signature: cfg.signature()}
	t.settings.Secure = cfg.get("secure").Truthy()
	t.settings.TLSVerify = s.tlsVerify(cfg)
	t.settings.RequireTLS = s.opts.RequireTLS

	port := 587.0
	if p := cfg.get("port"); p.Truthy() {
		n := math.NaN()
		if p.Kind() == jsjson.Number || p.Kind() == jsjson.String {
			n, _ = p.Num()
		}
		if n != math.Trunc(n) || n < 1 || n > 65535 {
			t.refusal = errInvalidConfig
			return t
		}
		port = n
	}
	host := cfg.get("host")
	if host.Kind() != jsjson.String {
		t.refusal = errInvalidConfig
		return t
	}
	t.settings.Host = jsjson.WellFormed(host.Str())
	t.settings.Port = int(port)

	if user, pass := cfg.get("user"), cfg.get("pass"); user.Truthy() && pass.Truthy() {
		userText, err := user.Text()
		if err != nil {
			t.refusal = err
			return t
		}
		passText, err := pass.Text()
		if err != nil {
			t.refusal = err
			return t
		}
		t.settings.User, t.settings.Pass = jsjson.WellFormed(userText), jsjson.WellFormed(passText)
	}
	return t
}

// transporterFor is getTransporter: the transporter of the configuration
// in use, nil when there is no configuration or mail is off.
//
// The service remembers the configuration it last set a transporter up
// for and logs "SMTP transporter configured" with its host and port when
// another one comes along; an invalid configuration is not logged.
func (s *Service) transporterFor(ctx context.Context) *transporter {
	if s.opts.Transport == nil {
		s.log.Warn("nodemailer not installed — email disabled")
		return nil
	}
	cfg := s.LoadSMTPConfig(ctx)
	if cfg == nil {
		return nil
	}
	signature := cfg.signature()

	s.mu.Lock()
	if s.current != nil && s.current.signature == signature {
		t := s.current
		s.mu.Unlock()
		return t
	}
	t := s.newTransporter(cfg)
	s.current = t
	s.mu.Unlock()

	if t.refusal != errInvalidConfig {
		// A valid port is a number, text or not set, so it makes text
		port, _ := cfg.get("port").Text()
		s.log.Info("SMTP transporter configured: " + t.settings.Host + ":" + jsjson.WellFormed(port))
	}
	return t
}
