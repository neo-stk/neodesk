package ticketsync

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const (
	// SecretWebhook is the secret key name holding the incoming webhook
	// HMAC signing secret.
	SecretWebhook = "webhook_secret"

	defaultPollInterval = 300
	minPollInterval     = 60
	maxPollInterval     = 86400
	keepLogDuration     = 30 * 24 * time.Hour
	httpTimeout         = 30 * time.Second
	// maxPollPages bounds one poll; the next one goes on where it ended
	maxPollPages = 50
	// maxFetches bounds how many failed tickets one poll reads again,
	// maxFetchTries how often one is tried
	maxFetches = 50
	// webhookTime bounds the work of one webhook
	webhookTime   = 5 * time.Minute
	maxFetchTries = 20
	// minFetchTime is how long a failed ticket is tried at least, longer than
	// a weekend
	minFetchTime = 3 * 24 * time.Hour
)

// Logger receives the service's log lines.
type Logger interface {
	Info(args ...any)
	Warn(args ...any)
	Error(args ...any)
}

// Options configure a Service.
type Options struct {
	DB      *store.DB
	Box     *integrations.Box
	Guard   func() *integrations.Guard
	Tickets Tickets
	Queue   *integrations.Service
	BaseURL func() string
	Lease   func() bool
	Audit   func(ctx context.Context, action, details string)
	Logger  Logger
	Now     func() time.Time
	Tick    time.Duration
	// PerHour is what one connection takes in within an hour; a zero
	// member has its default (DefaultPerHour).
	PerHour PerHour
}

// Service manages ticket sync connections, outbound delivery, polling and
// incoming webhooks.
type Service struct {
	o Options

	mu      sync.Mutex
	polling map[string]bool
	locks   map[string]*refLock
	// noted is when firstInHour last said yes, by what and connection
	noted map[string]time.Time
	// downloads are the files taken in within the last hour, by connection
	downloads map[string][]download
	// pauses are the connections whose last polls failed on this instance
	pauses map[string]pause
}

// pause is how often in a row the polls of a connection failed, and when the
// timer tries again.
type pause struct {
	failed int
	began  time.Time
	until  time.Time
}

// maxPause is the longest pause between polls that fail, for an interval that
// isn't longer itself.
const maxPause = time.Hour

// polled notes how a poll went. After each failed one in a row the timer waits
// twice as long.
func (s *Service) polled(c *Connection, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.pauses, c.ID)
		return
	}
	p := s.pauses[c.ID]
	every := time.Duration(settingInt(c.Settings, "poll_interval_seconds", defaultPollInterval)) * time.Second
	if every <= 0 {
		every = defaultPollInterval * time.Second
	}
	wait := max(min(every<<min(p.failed, 10), maxPause), every)
	s.pauses[c.ID] = pause{failed: p.failed + 1, began: s.o.Now(), until: s.o.Now().Add(wait)}
}

type refLock struct {
	mu   sync.Mutex
	refs int
}

// New builds a Service. Call Ensure on DB before using it.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Tick <= 0 {
		o.Tick = time.Minute
	}
	if o.PerHour.Tickets <= 0 {
		o.PerHour.Tickets = DefaultPerHour.Tickets
	}
	if o.PerHour.Bytes <= 0 {
		o.PerHour.Bytes = DefaultPerHour.Bytes
	}
	if o.BaseURL == nil {
		o.BaseURL = func() string { return "" }
	}
	return &Service{
		o:       o,
		polling: map[string]bool{},
		locks:   map[string]*refLock{},
		noted:   map[string]time.Time{},

		downloads: map[string][]download{},
		pauses:    map[string]pause{},
	}
}

func (s *Service) guard() *integrations.Guard {
	if s.o.Guard != nil {
		if g := s.o.Guard(); g != nil {
			return g
		}
	}
	if s.o.Queue != nil {
		return s.o.Queue.Guard()
	}
	return integrations.DefaultGuard
}

func (s *Service) box() *integrations.Box {
	if s.o.Box != nil {
		return s.o.Box
	}
	if s.o.Queue != nil {
		return s.o.Queue.Box()
	}
	return nil
}

func (s *Service) logError(args ...any) {
	if s.o.Logger != nil {
		s.o.Logger.Error(args...)
	}
}

// refusedHook logs a delivery without a right signature, once an hour for
// each connection: the log says that it happens, not how often or from
// where.
func (s *Service) refusedHook(c *Connection) {
	if s.o.Logger != nil && s.firstInHour("signature", c.ID) {
		s.o.Logger.Warn("Ticket sync " + c.Name + " (" + c.ID + "): refused a webhook with a missing or wrong signature. More of them are not logged for an hour.")
	}
}

// firstInHour reports whether what happened to a connection for the first
// time within an hour, on this instance.
func (s *Service) firstInHour(what, connID string) bool { return s.firstIn(time.Hour, what, connID) }

// firstIn is firstInHour for another time.
func (s *Service) firstIn(period time.Duration, what, connID string) bool {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	key := what + ":" + connID
	if last, ok := s.noted[key]; ok && now.Sub(last) < period {
		return false
	}
	if len(s.noted) > 5000 {
		maps.DeleteFunc(s.noted, func(_ string, at time.Time) bool { return now.Sub(at) >= 24*time.Hour })
	}
	s.noted[key] = now
	return true
}

func (s *Service) logInfo(args ...any) {
	if s.o.Logger != nil {
		s.o.Logger.Info(args...)
	}
}

func (s *Service) lockKey(key string) func() {
	s.mu.Lock()
	rl, ok := s.locks[key]
	if !ok {
		rl = &refLock{}
		s.locks[key] = rl
	}
	rl.refs++
	s.mu.Unlock()

	rl.mu.Lock()
	return func() {
		rl.mu.Unlock()
		s.mu.Lock()
		rl.refs--
		if rl.refs == 0 {
			delete(s.locks, key)
		}
		s.mu.Unlock()
	}
}

// InvalidError reports a refused connection setting.
type InvalidError struct {
	Field   string
	Message string
}

func (e *InvalidError) Error() string { return e.Message }

// Invalid builds an InvalidError for field.
func Invalid(field, msg string) error { return &InvalidError{Field: field, Message: msg} }

// IsInvalid reports whether err is an InvalidError.
func IsInvalid(err error) (*InvalidError, bool) {
	var e *InvalidError
	ok := errors.As(err, &e)
	return e, ok
}

// Input creates or updates a connection. Nil pointers leave existing
// values unchanged (or use connector defaults on create).
type Input struct {
	Kind      string             `json:"kind"`
	Name      *string            `json:"name"`
	URL       *string            `json:"url"`
	ScopeType *string            `json:"scope_type"`
	ScopeID   *string            `json:"scope_id"`
	Settings  *map[string]any    `json:"settings"`
	Mapping   *Mapping           `json:"mapping"`
	Secrets   *map[string]string `json:"secrets"`
	Enabled   *bool              `json:"enabled"`
}

// View is a connection as returned by the API: secrets are masked and
// notice reports why the server switched it off.
type View struct {
	ID             string            `json:"id"`
	Kind           string            `json:"kind"`
	Name           string            `json:"name"`
	URL            string            `json:"url"`
	ScopeType      string            `json:"scope_type"`
	ScopeID        string            `json:"scope_id"`
	Settings       map[string]any    `json:"settings"`
	Mapping        Mapping           `json:"mapping"`
	Secrets        map[string]string `json:"secrets"`
	WebhookURL     string            `json:"webhook_url"`
	WebhookSecret  string            `json:"webhook_secret,omitempty"`
	Enabled        bool              `json:"enabled"`
	DisabledReason string            `json:"disabled_reason"`
	Notice         string            `json:"notice"`
	Failures       int               `json:"failures"`
	LastSyncAt     httpx.MilliTime   `json:"last_sync_at"`
	LastOKAt       httpx.MilliTime   `json:"last_ok_at"`
	LastError      string            `json:"last_error"`
	LastPollAt     httpx.MilliTime   `json:"last_poll_at"`
	CreatedBy      string            `json:"created_by"`
	CreatedAt      httpx.MilliTime   `json:"created_at"`
	UpdatedAt      httpx.MilliTime   `json:"updated_at"`
}

// ViewOf returns the masked API view of c.
func (s *Service) ViewOf(c *Connection) View {
	secrets := map[string]string{}
	if opened, err := s.openSecrets(c); err == nil {
		for k, v := range opened {
			if v != "" {
				secrets[k] = integrations.Mask
			}
		}
	}
	base := strings.TrimSuffix(s.o.BaseURL(), "/")
	webhookURL := "/api/integrations/ticket-sync/webhook/" + c.ID
	if base != "" {
		webhookURL = base + webhookURL
	}
	notice := ""
	if !c.Enabled && (c.DisabledReason == "failures" || c.DisabledReason == "gone") {
		notice = c.DisabledReason
	}
	return View{
		ID:             c.ID,
		Kind:           c.Kind,
		Name:           c.Name,
		URL:            c.URL,
		ScopeType:      c.ScopeType,
		ScopeID:        c.ScopeID,
		Settings:       cloneAnyMap(c.Settings),
		Mapping:        c.Mapping.clone(),
		Secrets:        secrets,
		WebhookURL:     webhookURL,
		Enabled:        c.Enabled,
		DisabledReason: c.DisabledReason,
		Notice:         notice,
		Failures:       c.Failures,
		LastSyncAt:     httpx.MilliTime(c.LastSyncMS),
		LastOKAt:       httpx.MilliTime(c.LastOKMS),
		LastError:      c.LastError,
		LastPollAt:     httpx.MilliTime(c.LastPollMS),
		CreatedBy:      c.CreatedBy,
		CreatedAt:      httpx.MilliTime(c.CreatedMS),
		UpdatedAt:      httpx.MilliTime(c.UpdatedMS),
	}
}

// unreadableSecrets is what a connection says whose credentials this server's
// key doesn't open.
const unreadableSecrets = "The stored credentials cannot be read. Enter the API token again and create a new webhook secret."

func (s *Service) openSecrets(c *Connection) (map[string]string, error) {
	if c.SecretsSealed == "" {
		return map[string]string{}, nil
	}
	box := s.box()
	if box == nil {
		return nil, integrations.ErrNoKey
	}
	raw, err := box.Open("ticketsync", c.ID, "secrets", c.SecretsSealed)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) sealSecrets(c *Connection, secrets map[string]string) error {
	clean := map[string]string{}
	for k, v := range secrets {
		if v != "" {
			clean[k] = v
		}
	}
	if len(clean) == 0 {
		c.SecretsSealed = ""
		return nil
	}
	box := s.box()
	if box == nil {
		return integrations.ErrNoKey
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	sealed, err := box.Seal("ticketsync", c.ID, "secrets", string(raw))
	if err != nil {
		return err
	}
	c.SecretsSealed = sealed
	return nil
}

func (s *Service) httpClient(c *Connection) *http.Client {
	client := s.guard().HTTPClient(httpTimeout)
	if !settingBool(c.Settings, "tls_verify", true) {
		if tr, ok := client.Transport.(*http.Transport); ok {
			clone := tr.Clone()
			if clone.TLSClientConfig == nil {
				clone.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			clone.TLSClientConfig.InsecureSkipVerify = true
			client.Transport = clone
		}
	}
	return client
}

func (s *Service) clientContext(c *Connection) (ClientContext, error) {
	secrets, err := s.openSecrets(c)
	if err != nil {
		return ClientContext{}, &ErrPermanent{Message: unreadableSecrets}
	}
	return ClientContext{
		Connection: c,
		Secrets:    secrets,
		HTTP:       s.httpClient(c),
	}, nil
}

// List returns all ticket sync connections.
func (s *Service) List(ctx context.Context) ([]*Connection, error) {
	return listConnections(ctx, s.o.DB)
}

// Get returns a connection by ID or ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (*Connection, error) {
	return loadConnection(ctx, s.o.DB, id)
}

// Create creates a connection and returns it along with the generated
// webhook signing secret (shown once).
func (s *Service) Create(ctx context.Context, in Input, by string) (*Connection, string, error) {
	conn := ConnectorFor(strings.TrimSpace(in.Kind))
	if conn == nil {
		return nil, "", Invalid("kind", "Unknown ticket sync connector.")
	}
	now := s.o.Now().UnixMilli()
	c := &Connection{
		ID:        "tsy_" + uuid.NewString(),
		Kind:      conn.Kind(),
		Settings:  cloneAnyMap(conn.DefaultSettings()),
		Mapping:   conn.DefaultMapping().clone(),
		Enabled:   true,
		CreatedBy: by,
		CreatedMS: now,
		UpdatedMS: now,
	}
	secrets := map[string]string{}
	if _, err := s.apply(ctx, c, in, secrets, conn, true); err != nil {
		return nil, "", err
	}
	shownWebhookSecret := ""
	if conn.SupportsWebhook() {
		if strings.TrimSpace(secrets[SecretWebhook]) == "" {
			secrets[SecretWebhook] = integrations.RandomSecret()
		}
		shownWebhookSecret = secrets[SecretWebhook]
	}
	if err := s.sealSecrets(c, secrets); err != nil {
		return nil, "", err
	}
	if err := insertConnection(ctx, s.o.DB, c); err != nil {
		return nil, "", err
	}
	return c, shownWebhookSecret, nil
}

// Update changes a connection and returns the changed field names for the
// audit log (never secret values).
func (s *Service) Update(ctx context.Context, id string, in Input) (*Connection, []string, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return nil, nil, Invalid("kind", "Unknown ticket sync connector.")
	}
	secrets, err := s.openSecrets(c)
	sealed := ""
	if err != nil {
		// The key of the server that sealed them is gone (a restore on a new
		// server). A new token makes the connection work again and keeps its
		// links; switching it off needs none.
		secrets = map[string]string{}
		if in.Secrets == nil || keeps((*in.Secrets)["api_token"]) || strings.TrimSpace((*in.Secrets)["api_token"]) == "" {
			if in.Enabled == nil || *in.Enabled {
				return nil, nil, Invalid("secrets.api_token", unreadableSecrets)
			}
			sealed = c.SecretsSealed
			secrets["api_token"] = integrations.Mask // stands for the kept one
		}
	}
	old := *c
	changed, err := s.apply(ctx, c, in, secrets, conn, false)
	if err != nil {
		return nil, nil, err
	}
	if in.Enabled != nil && *in.Enabled && !old.Enabled {
		c.DisabledReason, c.Failures, c.FailingSinceMS = "", 0, 0
	}
	if in.Enabled != nil && !*in.Enabled {
		c.DisabledReason = ""
	}
	if err := s.sealSecrets(c, secrets); err != nil {
		return nil, nil, err
	}
	if sealed != "" {
		c.SecretsSealed = sealed
	}
	if len(changed) == 0 {
		return c, nil, nil
	}
	c.UpdatedMS = s.o.Now().UnixMilli()
	if err := updateConnection(ctx, s.o.DB, c); err != nil {
		return nil, nil, err
	}
	// What was changed may be what it needed
	s.polled(c, nil)
	if err := retryNow(ctx, s.o.DB, c.ID, c.UpdatedMS); err != nil {
		s.logError("Reading failed tickets of "+c.Name+" again:", err)
	}
	if !c.Enabled && old.Enabled && s.o.Queue != nil {
		s.cancelPending(ctx, c.ID)
	}
	return c, changed, nil
}

// RotateWebhookSecret generates and stores a new webhook signing secret,
// returning it once.
func (s *Service) RotateWebhookSecret(ctx context.Context, id string) (string, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return "", err
	}
	secrets, err := s.openSecrets(c)
	if err != nil {
		return "", Invalid("secrets.api_token", unreadableSecrets)
	}
	next := integrations.RandomSecret()
	secrets[SecretWebhook] = next
	if err := s.sealSecrets(c, secrets); err != nil {
		return "", err
	}
	_, err = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET secrets_sealed = ?, updated_ms = ? WHERE id = ?`,
		c.SecretsSealed, s.o.Now().UnixMilli(), id)
	return next, err
}

// Delete removes a connection and its link/ledger rows. The NeoDesk
// tickets and external tickets themselves stay intact.
func (s *Service) Delete(ctx context.Context, id string) (*Connection, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	s.cancelPending(ctx, id)
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`DELETE FROM ticketsync_attachments WHERE connection_id = ?`,
			`DELETE FROM ticketsync_comments WHERE connection_id = ?`,
			`DELETE FROM ticketsync_links WHERE connection_id = ?`,
			`DELETE FROM ticketsync_pending WHERE connection_id = ?`,
			`DELETE FROM ticketsync_connections WHERE id = ?`,
		} {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ForgetTicket drops what the sync knows of a deleted NeoDesk ticket. The link
// stays as a marker, so the external ticket isn't imported as a new one.
func (s *Service) ForgetTicket(ctx context.Context, ticketID int64) {
	if s == nil || ticketID <= 0 {
		return
	}
	if err := forgetTicket(context.WithoutCancel(ctx), s.o.DB, ticketID); err != nil {
		s.logError("Forgetting deleted ticket #"+strconv.FormatInt(ticketID, 10)+":", err)
	}
}

// LinksForTicket returns external links for a NeoDesk ticket (nil when empty
// so API responses omit the field).
func (s *Service) LinksForTicket(ctx context.Context, ticketID int64) ([]ExternalLink, error) {
	if s == nil || ticketID <= 0 {
		return nil, nil
	}
	rows, err := s.o.DB.Query(ctx, `SELECT l.connection_id, c.name, c.kind, l.remote_id, l.remote_number, l.remote_url
		FROM ticketsync_links l JOIN ticketsync_connections c ON c.id = l.connection_id
		WHERE l.ticket_id = ? ORDER BY c.name, l.remote_id`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExternalLink
	for rows.Next() {
		var x ExternalLink
		if err := rows.Scan(&x.ConnectionID, &x.ConnectionName, &x.Kind, &x.RemoteID, &x.RemoteNumber, &x.RemoteURL); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Log returns the newest activity log entries for a connection.
func (s *Service) Log(ctx context.Context, connID string, limit int) ([]LogEntry, error) {
	return listLog(ctx, s.o.DB, connID, limit)
}

func (s *Service) recordLog(ctx context.Context, connID, direction, source, action string, ticketID int64, remoteID, outcome, detail string) {
	e := &LogEntry{
		ID:           "tsl_" + uuid.NewString(),
		ConnectionID: connID,
		Direction:    direction,
		Source:       source,
		Action:       action,
		TicketID:     ticketID,
		RemoteID:     remoteID,
		Outcome:      outcome,
		Detail:       detail,
		ms:           s.o.Now().UnixMilli(),
	}
	if err := insertLog(context.WithoutCancel(ctx), s.o.DB, e); err != nil {
		s.logError("Recording ticket sync log for "+connID+":", err)
	}
}

// keeps reports whether a secret sent in a change is the mask, also one with
// white space around it or with other dots, as a form or a person copies it.
func keeps(sent string) bool {
	sent = strings.TrimSpace(sent)
	return integrations.Keep(sent) || sent != "" && strings.Trim(sent, "*•●") == ""
}

func (s *Service) apply(ctx context.Context, c *Connection, in Input, secrets map[string]string, conn Connector, isNew bool) ([]string, error) {
	var changed []string
	oldOrigin := originOf(c.URL)
	oldVerify := settingBool(c.Settings, "tls_verify", true)
	hadToken := secrets["api_token"] != ""

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || strings.ContainsAny(name, "\r\n\x00") || len([]rune(name)) > 100 {
			return nil, Invalid("name", "Give the connection a name of 1 to 100 characters.")
		}
		if name != c.Name {
			c.Name = name
			changed = append(changed, "name")
		}
	} else if isNew && c.Name == "" {
		return nil, Invalid("name", "The name is required.")
	}

	if in.URL != nil {
		raw := strings.TrimSpace(*in.URL)
		if raw == "" || len(raw) > 2000 {
			return nil, Invalid("url", "Enter the address of the ticket system.")
		}
		u, err := s.guard().CheckURL(raw)
		if err != nil {
			return nil, Invalid("url", err.Error())
		}
		// The API's paths are put behind the address
		if strings.ContainsAny(raw, "?#") {
			return nil, Invalid("url", "Enter the address without ? or # and what follows them.")
		}
		norm := strings.TrimRight(u.String(), "/")
		if norm != c.URL {
			c.URL = norm
			changed = append(changed, "url")
		}
	} else if isNew && c.URL == "" {
		return nil, Invalid("url", "Enter the address of the ticket system.")
	}

	if in.ScopeType != nil || in.ScopeID != nil {
		scopeType := c.ScopeType
		scopeID := c.ScopeID
		if in.ScopeType != nil {
			scopeType = strings.TrimSpace(*in.ScopeType)
		}
		if in.ScopeID != nil {
			scopeID = strings.TrimSpace(*in.ScopeID)
		}
		switch scopeType {
		case integrations.ScopeAll:
			scopeID = ""
		case integrations.ScopeOrganization:
			var one int
			if scopeID == "" || s.o.DB.QueryRow(ctx, `SELECT 1 FROM organizations WHERE id = ?`, scopeID).Scan(&one) != nil {
				return nil, Invalid("scope_id", "Pick an organization that exists.")
			}
		case integrations.ScopeDeviceGroup:
			var one int
			if scopeID == "" || s.o.DB.QueryRow(ctx, `SELECT 1 FROM device_groups WHERE id = ?`, scopeID).Scan(&one) != nil {
				return nil, Invalid("scope_id", "Pick a device group that exists.")
			}
		default:
			return nil, Invalid("scope_type", "The scope is all tickets, an organization or a device group.")
		}
		if scopeType != c.ScopeType || scopeID != c.ScopeID {
			c.ScopeType, c.ScopeID = scopeType, scopeID
			changed = append(changed, "scope")
		}
	}

	if in.Settings != nil {
		if v, given := (*in.Settings)["tls_verify"]; given {
			if _, ok := v.(bool); !ok {
				return nil, Invalid("settings.tls_verify", "Certificate verification is true or false.")
			}
		}
		merged := cloneAnyMap(c.Settings)
		for k, v := range *in.Settings {
			if k != importSinceKey {
				merged[k] = v
			}
		}
		if settingBool(merged, "import_new", false) && (isNew || !settingBool(c.Settings, "import_new", false)) {
			merged[importSinceKey] = s.o.Now().UnixMilli()
		}
		beforeJSON, _ := json.Marshal(c.Settings)
		afterJSON, _ := json.Marshal(merged)
		if string(beforeJSON) != string(afterJSON) {
			c.Settings = merged
			changed = append(changed, "settings")
		}
	}

	pollInterval := settingInt(c.Settings, "poll_interval_seconds", defaultPollInterval)
	if pollInterval != 0 && (pollInterval < minPollInterval || pollInterval > maxPollInterval) {
		return nil, Invalid("settings.poll_interval_seconds", "The poll interval must be 0 (off) or between 60 and 86400 seconds.")
	}
	c.Settings["poll_interval_seconds"] = pollInterval

	if in.Mapping != nil {
		m := in.Mapping.clone()
		normalizeMappingMaps(&m)
		if err := validateMapping(m); err != nil {
			return nil, err
		}
		beforeJSON, _ := json.Marshal(c.Mapping)
		afterJSON, _ := json.Marshal(m)
		if string(beforeJSON) != string(afterJSON) {
			c.Mapping = m
			changed = append(changed, "mapping")
		}
	} else {
		normalizeMappingMaps(&c.Mapping)
		if err := validateMapping(c.Mapping); err != nil {
			return nil, err
		}
	}

	tokenReplaced := false
	if in.Secrets != nil {
		allowed := map[string]bool{SecretWebhook: true}
		for _, k := range conn.SecretKeys() {
			allowed[k] = true
		}
		for k, v := range *in.Secrets {
			if !allowed[k] {
				continue
			}
			if keeps(v) {
				continue
			}
			trimmed := strings.TrimSpace(v)
			if strings.ContainsAny(trimmed, "\r\n\x00") || len(trimmed) > 4096 {
				return nil, Invalid("secrets."+k, "This secret is not valid.")
			}
			if k == SecretWebhook && trimmed != "" && len(trimmed) < 16 {
				return nil, Invalid("secrets.webhook_secret", "A webhook secret has at least 16 characters.")
			}
			if trimmed == "" {
				delete(secrets, k)
			} else {
				secrets[k] = trimmed
				if k == "api_token" {
					tokenReplaced = true
				}
			}
			if !containsString(changed, "credentials") {
				changed = append(changed, "credentials")
			}
		}
	}

	newOrigin := originOf(c.URL)
	newVerify := settingBool(c.Settings, "tls_verify", true)
	if oldVerify != newVerify {
		// For the audit entry, next to "settings"
		word := "certificate verification on"
		if !newVerify {
			word = "certificate verification off"
		}
		changed = append(changed, word)
	}
	if !isNew && hadToken && !tokenReplaced {
		if newOrigin != oldOrigin {
			return nil, Invalid("secrets.api_token", "The address leads to another server: enter the API token again.")
		}
		if oldVerify && !newVerify {
			return nil, Invalid("secrets.api_token", "Certificate verification was turned off: enter the API token again.")
		}
	}

	if in.Enabled != nil && *in.Enabled != c.Enabled {
		c.Enabled = *in.Enabled
		changed = append(changed, "enabled")
	}

	// An imported ticket has no device, so it belongs to no organization and
	// no group: every account that sees tickets without a device would see it
	// (importsNew). One stored with both can still be changed and switched off.
	asked := containsString(changed, "scope")
	if in.Settings != nil {
		asked = asked || settingBool(*in.Settings, "import_new", false)
	}
	if asked && settingBool(c.Settings, "import_new", false) && !importsInScope(c) {
		return nil, Invalid("settings.import_new", "Only a connection for all devices can import tickets: an imported ticket has no device and belongs to no organization.")
	}

	if err := conn.Validate(c, secrets); err != nil {
		return nil, err
	}
	return changed, nil
}

// importSinceKey is the setting that says when importing was switched on: only
// tickets created after it are new. The server sets it.
const importSinceKey = "import_since_ms"

func importSince(c *Connection) time.Time {
	if v, ok := c.Settings[importSinceKey].(float64); ok {
		return time.UnixMilli(int64(v))
	}
	if v, ok := c.Settings[importSinceKey].(int64); ok {
		return time.UnixMilli(v)
	}
	return time.UnixMilli(c.CreatedMS)
}

func importsInScope(c *Connection) bool { return c.ScopeType == integrations.ScopeAll }

// importsNew reports whether new external tickets open in NeoDesk.
func importsNew(c *Connection) bool {
	return settingBool(c.Settings, "import_new", false) && importsInScope(c)
}

func validateMapping(m Mapping) error {
	if !containsString(InternalModes, m.InternalNotes) {
		return Invalid("mapping.internal_notes", "Internal notes must be internal or off.")
	}
	for remote, local := range m.StatusFromRemote {
		if local != "" && !containsString(LocalStatuses, local) {
			return Invalid("mapping.status_from_remote", "Unknown NeoDesk status for "+remote+": "+local)
		}
	}
	for local := range m.StatusToRemote {
		if !containsString(LocalStatuses, local) {
			return Invalid("mapping.status_to_remote", "Unknown NeoDesk status: "+local)
		}
	}
	for remote, local := range m.PriorityFromRemote {
		if local != "" && !containsString(LocalPriorities, local) {
			return Invalid("mapping.priority_from_remote", "Unknown NeoDesk priority for "+remote+": "+local)
		}
	}
	for local := range m.PriorityToRemote {
		if !containsString(LocalPriorities, local) {
			return Invalid("mapping.priority_to_remote", "Unknown NeoDesk priority: "+local)
		}
	}
	return nil
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func settingString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func settingBool(m map[string]any, key string, fallback bool) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return fallback
}

func settingInt(m map[string]any, key string, fallback int) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return fallback
}

// Test verifies the stored credentials and settings against the remote system.
func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return TestResult{}, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return TestResult{Error: "Unknown connector: " + c.Kind}, nil
	}
	secrets, err := s.openSecrets(c)
	if err != nil {
		return TestResult{Error: unreadableSecrets}, nil
	}
	return conn.Test(ctx, c, secrets, s.httpClient(c))
}

// Discover loads groups, states, priorities and agents from the remote system.
func (s *Service) Discover(ctx context.Context, id string) (Discovery, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return Discovery{}, err
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return Discovery{}, Invalid("kind", "Unknown connector: "+c.Kind)
	}
	secrets, err := s.openSecrets(c)
	if err != nil {
		return Discovery{}, err
	}
	return conn.Discover(ctx, c, secrets, s.httpClient(c))
}

// Run polls enabled connections on schedule and prunes old log rows hourly.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(s.o.Tick)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if s.o.Lease != nil && !s.o.Lease() {
				continue
			}
			s.pollDue(ctx)
		case <-prune.C:
			if s.o.Lease != nil && !s.o.Lease() {
				continue
			}
			s.Prune(ctx)
		}
	}
}

func (s *Service) pollDue(ctx context.Context) {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		s.logError("Listing ticket sync connections:", err)
		return
	}
	now := s.o.Now().UnixMilli()
	// A tick comes a little early or late: without the slack an interval as
	// long as a tick would take two
	slack := min(s.o.Tick, 10*time.Second) / 2
	for _, c := range conns {
		if !c.Enabled {
			continue
		}
		s.mu.Lock()
		p := s.pauses[c.ID]
		s.mu.Unlock()
		// What worked since, on any instance, or a change of the connection
		// ends the pause
		if s.o.Now().Add(slack).Before(p.until) && max(c.LastOKMS, c.UpdatedMS) <= p.began.UnixMilli() {
			continue
		}
		interval := settingInt(c.Settings, "poll_interval_seconds", defaultPollInterval)
		if interval <= 0 {
			// Webhooks only; what one of them couldn't finish is still read
			if refs, err := pendingFetches(ctx, s.o.DB, c.ID, false, 1, now); err == nil && len(refs) > 0 {
				s.fetchAgain(ctx, c)
			}
			continue
		}
		if c.LastPollMS > 0 && now-c.LastPollMS+slack.Milliseconds() < int64(interval)*1000 {
			continue
		}
		if _, err := s.PollNow(ctx, c.ID); err != nil && !errors.Is(err, ErrBusy) {
			s.logError("Polling ticket sync "+c.Name+":", err)
		}
	}
}

// Prune deletes ticketsync_log rows older than 30 days.
func (s *Service) Prune(ctx context.Context) {
	cut := s.o.Now().Add(-keepLogDuration).UnixMilli()
	found, err := s.o.DB.WorthWriting(ctx, `SELECT 1 FROM ticketsync_log WHERE created_ms < ? LIMIT 1`, cut)
	if err != nil || !found {
		return
	}
	if _, err := s.o.DB.Exec(ctx, `DELETE FROM ticketsync_log WHERE created_ms < ?`, cut); err != nil {
		s.logError("Pruning ticket sync log:", err)
	}
}

func (s *Service) cancelPending(ctx context.Context, connID string) {
	_, _ = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET status = 'cancelled', updated_ms = ? WHERE sink = ? AND target_id = ? AND status = 'pending'`,
		s.o.Now().UnixMilli(), SinkName, connID)
}

func (s *Service) noteOutcome(ctx context.Context, connID string, ok bool, errMsg string, disableReason string) {
	now := s.o.Now()
	nowMS := now.UnixMilli()
	ctx = context.WithoutCancel(ctx)
	if ok {
		_, _ = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET failures = 0, failing_since_ms = 0, last_sync_ms = ?, last_ok_ms = ?, last_error = '' WHERE id = ?`,
			nowMS, nowMS, connID)
		return
	}
	_, _ = s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET failures = failures + 1, last_sync_ms = ?, last_error = ?,
		failing_since_ms = CASE WHEN failing_since_ms = 0 THEN ? ELSE failing_since_ms END WHERE id = ?`,
		nowMS, clip(errMsg, 300), nowMS, connID)
	if disableReason != "" {
		s.switchOff(ctx, connID, disableReason)
		return
	}
	var failures int
	var since int64
	var enabled int64
	if err := s.o.DB.QueryRow(ctx, `SELECT failures, failing_since_ms, enabled FROM ticketsync_connections WHERE id = ?`, connID).Scan(&failures, &since, &enabled); err != nil {
		return
	}
	if enabled != 0 && failures >= integrations.DisableAfterFailures && since > 0 && now.Sub(time.UnixMilli(since)) >= integrations.DisableAfterTime {
		s.switchOff(ctx, connID, "failures")
	}
}

func (s *Service) switchOff(ctx context.Context, connID, reason string) {
	res, err := s.o.DB.Exec(ctx, `UPDATE ticketsync_connections SET enabled = 0, disabled_reason = ?, updated_ms = ? WHERE id = ? AND enabled = 1`,
		reason, s.o.Now().UnixMilli(), connID)
	if err != nil {
		s.logError("Switching off ticket sync "+connID+":", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	s.cancelPending(ctx, connID)
	var name, kind string
	_ = s.o.DB.QueryRow(ctx, `SELECT name, kind FROM ticketsync_connections WHERE id = ?`, connID).Scan(&name, &kind)
	s.logInfo("Ticket sync " + name + " (" + kind + ") switched off: " + reason)
	if s.o.Audit != nil {
		why := "repeated failed deliveries"
		if reason == "gone" {
			why = "the remote system answered 410 Gone"
		}
		s.o.Audit(ctx, "ticket_sync_disabled", kind+" "+connID+" ("+name+") switched off after "+why)
	}
}
