package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/textproto"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// InvalidError is a refusal of a target's settings; the message is for
// the person who entered them.
type InvalidError struct {
	Field   string
	Message string
}

func (e *InvalidError) Error() string { return e.Message }

func invalid(field, msg string) error { return &InvalidError{Field: field, Message: msg} }

// Input is a new target or a change to one: every field that is nil stays
// as it is (for a new target: its default). A secret, header value or
// preset secret sent as Mask keeps the stored value.
type Input struct {
	Kind      string             `json:"kind"`
	Name      *string            `json:"name"`
	URL       *string            `json:"url"`
	Events    *[]Type            `json:"events"`
	ScopeType *string            `json:"scope_type"`
	ScopeID   *string            `json:"scope_id"`
	Headers   *map[string]string `json:"headers"`
	Secret    *string            `json:"secret"`
	Settings  *map[string]any    `json:"settings"`
	Secrets   *map[string]string `json:"secrets"`
	Enabled   *bool              `json:"enabled"`
}

// Validator is what a preset can add to the checks of a target: the
// settings and secrets it needs. It runs after the common checks, on the
// target as it will be stored, with the secrets opened.
type Validator interface {
	Validate(t *Target, o Opened) error
}

// MaxHeaders is how many custom headers a target may have.
const MaxHeaders = 20

// View is a target as the routes answer it: secrets masked, header
// values masked, the notice of a target the server switched off.
type View struct {
	*Target
	Headers map[string]string `json:"headers"`
	Secret  string            `json:"secret"`
	Secrets map[string]string `json:"secrets"`
	// Notice says why the server switched the target off, "" otherwise.
	Notice string `json:"notice"`
}

// ViewOf masks a target's secrets.
func (s *Service) ViewOf(t *Target) View {
	v := View{Target: t, Secret: Masked(t.SecretSealed), Headers: map[string]string{}, Secrets: map[string]string{}}
	if o, err := s.Open(t); err == nil {
		for k := range o.Headers {
			v.Headers[k] = Mask
		}
		for k, val := range o.Secrets {
			if val != "" {
				v.Secrets[k] = Mask
			}
		}
	}
	if !t.Enabled {
		switch t.DisabledReason {
		case "failures":
			v.Notice = "failures"
		case "gone":
			v.Notice = "gone"
		}
	}
	return v
}

// Target reads one target.
func (s *Service) Target(ctx context.Context, id string) (*Target, error) {
	return loadTarget(ctx, s.o.DB, id)
}

// Targets lists the targets of the given kinds (all for none).
func (s *Service) Targets(ctx context.Context, kinds ...string) ([]*Target, error) {
	return listTargets(ctx, s.o.DB, kinds)
}

// Create stores a new target. A webhook without a secret gets a random
// one; the returned secret is the only time it is shown.
func (s *Service) Create(ctx context.Context, in Input, by string) (*Target, string, error) {
	if PresetFor(in.Kind) == nil {
		return nil, "", invalid("kind", "Unknown kind of integration.")
	}
	now := ms(s.o.Now())
	t := &Target{ID: newID(), Kind: in.Kind, Events: []Type{}, Settings: map[string]any{}, Enabled: true,
		CreatedBy: by, Created: httpx.MilliTime(now), Updated: httpx.MilliTime(now)}
	if in.Kind == KindWebhook && (in.Secret == nil || *in.Secret == "" || Keep(*in.Secret)) {
		secret := RandomSecret()
		in.Secret = &secret
	}
	shown := ""
	if in.Secret != nil && !Keep(*in.Secret) {
		shown = *in.Secret
	}
	if err := s.apply(ctx, t, in, Opened{}); err != nil {
		return nil, "", err
	}
	if err := insertTarget(ctx, s.o.DB, t); err != nil {
		return nil, "", err
	}
	return t, shown, nil
}

// Update changes a target. It returns the target as stored and the
// fields that changed, for the audit entry.
func (s *Service) Update(ctx context.Context, id string, in Input) (*Target, []string, error) {
	t, err := loadTarget(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	old := *t
	opened, err := s.Open(t)
	if err != nil {
		return nil, nil, err
	}
	in.Kind = t.Kind
	if err := s.apply(ctx, t, in, cloneOpened(opened)); err != nil {
		return nil, nil, err
	}
	if in.Enabled != nil && *in.Enabled && !old.Enabled {
		// switched on again: a fresh start
		t.DisabledReason, t.Failures, t.FailingSince = "", 0, 0
	}
	if in.Enabled != nil && !*in.Enabled {
		t.DisabledReason = ""
	}
	t.Updated = httpx.MilliTime(ms(s.o.Now()))
	if err := updateTarget(ctx, s.o.DB, t); err != nil {
		return nil, nil, err
	}
	if !t.Enabled && old.Enabled {
		s.cancelPending(ctx, t.ID)
	}
	now, _ := s.Open(t)
	return t, Changes(&old, t, opened, now), nil
}

func cloneOpened(o Opened) Opened {
	c := Opened{Secret: o.Secret, Headers: map[string]string{}, Secrets: map[string]string{}}
	for k, v := range o.Headers {
		c.Headers[k] = v
	}
	for k, v := range o.Secrets {
		c.Secrets[k] = v
	}
	return c
}

// RotateSecret gives a webhook a new random signing secret and returns it;
// this is the only time it is shown.
func (s *Service) RotateSecret(ctx context.Context, id string) (string, error) {
	t, err := loadTarget(ctx, s.o.DB, id)
	if err != nil {
		return "", err
	}
	secret := RandomSecret()
	sealed, err := s.o.Box.Seal(t.Kind, t.ID, "secret", secret)
	if err != nil {
		return "", err
	}
	_, err = s.o.DB.Exec(ctx, `UPDATE integration_targets SET secret_sealed = ?, updated_ms = ? WHERE id = ?`, sealed, ms(s.o.Now()), id)
	return secret, err
}

// Delete removes a target; what still waits for it is cancelled. The
// delivery log stays until it ages out.
func (s *Service) Delete(ctx context.Context, id string) (*Target, error) {
	t, err := loadTarget(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	s.cancelPending(ctx, id)
	if _, err := s.o.DB.Exec(ctx, `DELETE FROM integration_targets WHERE id = ?`, id); err != nil {
		return nil, err
	}
	return t, nil
}

// apply checks in against t and writes it into t, sealing the secrets.
//
// A header value and a credential go only to the server they were given
// for: with another one they have to be given again.
func (s *Service) apply(ctx context.Context, t *Target, in Input, opened Opened) error {
	address, server := originOf(t.URL), originOf(t.Settings["server"])
	keptHeader, keptSecret := "", ""
	if in.Headers == nil {
		for name := range opened.Headers {
			keptHeader = name
		}
	}
	if in.Secrets == nil {
		for name := range opened.Secrets {
			keptSecret = name
		}
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || utf8.RuneCountInString(name) > 80 {
			return invalid("name", "Give the integration a name of 1 to 80 characters.")
		}
		t.Name = name
	} else if t.Name == "" {
		return invalid("name", "Give the integration a name of 1 to 80 characters.")
	}
	if in.URL != nil {
		raw := strings.TrimSpace(*in.URL)
		if raw == "" && t.Kind != KindWebhook {
			t.URL = ""
		} else {
			if len(raw) > 2000 {
				return invalid("url", "The address is too long.")
			}
			if c, ok := PresetFor(t.Kind).(AddressChecker); ok {
				addr, err := c.CheckAddress(s.o.Guard, raw)
				if err != nil {
					return invalid("url", err.Error())
				}
				t.URL = addr
			} else {
				u, err := s.o.Guard.CheckURL(raw)
				if err != nil {
					return invalid("url", err.Error())
				}
				t.URL = u.String()
			}
		}
	}
	if (t.Kind == KindWebhook || t.Kind == KindSyslog) && t.URL == "" {
		return invalid("url", "Enter the address the events are sent to.")
	}
	if in.Events != nil {
		seen := map[Type]bool{}
		events := []Type{}
		for _, e := range *in.Events {
			if !KnownType(e) {
				return invalid("events", "Unknown event: "+string(e))
			}
			if !seen[e] {
				seen[e] = true
				events = append(events, e)
			}
		}
		t.Events = events
	}
	// A channel may subscribe to nothing: it then gets only what names
	// it (an alert rule's recipients, a workflow step).
	if len(t.Events) == 0 && t.Kind == KindWebhook {
		return invalid("events", "Pick at least one event.")
	}
	if in.ScopeType != nil {
		t.ScopeType = *in.ScopeType
	}
	if in.ScopeID != nil {
		t.ScopeID = strings.TrimSpace(*in.ScopeID)
	}
	switch t.ScopeType {
	case ScopeAll:
		t.ScopeID = ""
	case ScopeOrganization:
		var one int
		if t.ScopeID == "" || s.o.DB.QueryRow(ctx, `SELECT 1 FROM organizations WHERE id = ?`, t.ScopeID).Scan(&one) != nil {
			return invalid("scope_id", "Pick an organization that exists.")
		}
	case ScopeDeviceGroup:
		var one int
		if t.ScopeID == "" || s.o.DB.QueryRow(ctx, `SELECT 1 FROM device_groups WHERE id = ?`, t.ScopeID).Scan(&one) != nil {
			return invalid("scope_id", "Pick a device group that exists.")
		}
	default:
		return invalid("scope_type", "The scope is all events, an organization or a device group.")
	}
	if in.Headers != nil {
		headers := map[string]string{}
		if len(*in.Headers) > MaxHeaders {
			return invalid("headers", "At most 20 headers.")
		}
		for name, value := range *in.Headers {
			name = strings.TrimSpace(name)
			if err := CheckHeaderName(name); err != nil {
				return invalid("headers", err.Error())
			}
			canon := textproto.CanonicalMIMEHeaderKey(name)
			if Keep(value) {
				old, ok := lookupHeader(opened.Headers, canon)
				if !ok {
					return invalid("headers", "Enter a value for the header "+name+".")
				}
				value, keptHeader = old, canon
			}
			if err := CheckHeaderValue(value); err != nil {
				return invalid("headers", err.Error())
			}
			if len(value) > 4096 {
				return invalid("headers", "The value of "+name+" is too long.")
			}
			headers[canon] = value
		}
		opened.Headers = headers
	}
	if in.Secret != nil && !Keep(*in.Secret) {
		secret := strings.TrimSpace(*in.Secret)
		if t.Kind == KindWebhook && len(secret) < 16 {
			return invalid("secret", "A signing secret has at least 16 characters.")
		}
		opened.Secret = secret
	}
	if in.Settings != nil {
		t.Settings = *in.Settings
		if t.Settings == nil {
			t.Settings = map[string]any{}
		}
	}
	if in.Secrets != nil {
		secrets := map[string]string{}
		for k, v := range *in.Secrets {
			if Keep(v) {
				if v = opened.Secrets[k]; v != "" {
					keptSecret = k
				}
			}
			if v != "" {
				secrets[k] = v
			}
		}
		opened.Secrets = secrets
	}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	if v, ok := t.Settings[IncludeFileNames]; ok && v != nil {
		if _, isBool := v.(bool); !isBool {
			return invalid("settings", "include_file_names is true or false.")
		}
		if t.Kind != KindWebhook && t.Kind != KindSyslog {
			return invalid("settings", "Only webhooks and syslog targets send file names.")
		}
	}
	if v, ok := PresetFor(t.Kind).(Validator); ok {
		if err := v.Validate(t, opened); err != nil {
			return err
		}
	}
	if keptHeader != "" && originOf(t.URL) != address {
		return invalid("headers", "The address leads to another server: enter the value of the header "+keptHeader+" again.")
	}
	if keptSecret != "" && originOf(t.Settings["server"]) != server {
		return invalid("secrets."+keptSecret, "The address leads to another server: enter the token again.")
	}
	if _, stored := t.Settings["framing"]; stored && t.Kind == KindSyslog && strings.HasPrefix(t.URL, "udp://") {
		t.Settings = maps.Clone(t.Settings)
		delete(t.Settings, "framing")
	}
	return s.seal(t, opened)
}

// originOf is the server an address leads to: scheme, host and port, "" for
// no address.
func originOf(address any) string {
	raw, _ := address.(string)
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func lookupHeader(h map[string]string, canon string) (string, bool) {
	for k, v := range h {
		if textproto.CanonicalMIMEHeaderKey(k) == canon {
			return v, true
		}
	}
	return "", false
}

func (s *Service) seal(t *Target, o Opened) error {
	var err error
	if t.SecretSealed, err = s.o.Box.Seal(t.Kind, t.ID, "secret", o.Secret); err != nil {
		return err
	}
	t.HeadersSealed = ""
	if len(o.Headers) > 0 {
		b, _ := json.Marshal(o.Headers)
		if t.HeadersSealed, err = s.o.Box.Seal(t.Kind, t.ID, "headers", string(b)); err != nil {
			return err
		}
	}
	t.SecretsSealed = ""
	if len(o.Secrets) > 0 {
		b, _ := json.Marshal(o.Secrets)
		if t.SecretsSealed, err = s.o.Box.Seal(t.Kind, t.ID, "secrets", string(b)); err != nil {
			return err
		}
	}
	return nil
}

// Changes names the fields a change touched, for the audit entry. Secret
// values are never named, only that they changed.
func Changes(before, after *Target, ob, oa Opened) []string {
	var out []string
	if before.Name != after.Name {
		out = append(out, "name")
	}
	if before.URL != after.URL {
		out = append(out, "address")
	}
	if strings.Join(typeStrings(before.Events), ",") != strings.Join(typeStrings(after.Events), ",") {
		out = append(out, "events")
	}
	if before.ScopeType != after.ScopeType || before.ScopeID != after.ScopeID {
		out = append(out, "scope")
	}
	if !sameMap(ob.Headers, oa.Headers) {
		out = append(out, "headers")
	}
	if ob.Secret != oa.Secret {
		out = append(out, "secret")
	}
	if !sameMap(ob.Secrets, oa.Secrets) {
		out = append(out, "credentials")
	}
	b, _ := json.Marshal(before.Settings)
	a, _ := json.Marshal(after.Settings)
	if string(a) != string(b) {
		out = append(out, "settings")
	}
	if before.Enabled != after.Enabled {
		if after.Enabled {
			out = append(out, "switched on")
		} else {
			out = append(out, "switched off")
		}
	}
	return out
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func typeStrings(ts []Type) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = string(t)
	}
	sort.Strings(out)
	return out
}

// IsInvalid reports whether err is a refusal of the settings.
func IsInvalid(err error) (*InvalidError, bool) {
	var e *InvalidError
	ok := errors.As(err, &e)
	return e, ok
}
