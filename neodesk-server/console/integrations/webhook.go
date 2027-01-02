package integrations

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// endpointsSink is the sink of the targets table: webhooks and the
// notification channels.
const endpointsSink = "endpoints"

// Webhook request headers.
const (
	HeaderSignature = "X-NeoDesk-Signature"
	HeaderTimestamp = "X-NeoDesk-Timestamp"
	HeaderDelivery  = "X-NeoDesk-Delivery"
	HeaderEvent     = "X-NeoDesk-Event"
	userAgent       = "NeoDesk-Webhooks/1"
)

// RequestTimeout is how long one attempt may take.
const RequestTimeout = 15 * time.Second

// Sign is the signature of a delivery: "sha256=" and the hex HMAC-SHA256,
// keyed with the webhook's secret, of the timestamp (Unix seconds as
// text), a dot and the body. A receiver recomputes it over the
// X-NeoDesk-Timestamp header and the raw body, compares in constant time
// and refuses timestamps older than a few minutes.
func Sign(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Opened are a target's secrets, opened for one request.
type Opened struct {
	// Secret is the webhook's signing secret.
	Secret string
	// Headers are the custom headers.
	Headers map[string]string
	// Secrets are a preset's own secrets (a token, a key).
	Secrets map[string]string
}

// Preset turns a payload into the request a kind of target wants: the
// signed JSON of a webhook here, a chat message for the notification
// channels (part 2). Presets register with RegisterPreset.
type Preset interface {
	Kind() string
	Request(ctx context.Context, t *Target, o Opened, p Payload, body []byte) (*http.Request, error)
}

// Sender is a preset that speaks something other than HTTP: it sends the
// event itself (the test button, Test). A preset that is a Sender has a
// sink of its own (OwnSink), and the webhooks' sink leaves its targets
// alone.
type Sender interface {
	Send(ctx context.Context, s *Service, t *Target, o Opened, deliveryID string, ev Event) Attempt
}

// OwnSink is a preset whose targets a sink of their own delivers to.
type OwnSink interface {
	SinkName() string
}

// AddressChecker is a preset whose address isn't an http or https URL: it
// checks the address people typed and returns it as stored.
type AddressChecker interface {
	CheckAddress(g *Guard, raw string) (string, error)
}

var (
	presetsMu sync.RWMutex
	presets   = map[string]Preset{KindWebhook: webhookPreset{}}
)

// RegisterPreset adds a kind of target. A kind registered twice keeps the
// last.
func RegisterPreset(p Preset) {
	presetsMu.Lock()
	defer presetsMu.Unlock()
	presets[p.Kind()] = p
}

// PresetFor is the preset of a kind, nil for none.
func PresetFor(kind string) Preset {
	presetsMu.RLock()
	defer presetsMu.RUnlock()
	return presets[kind]
}

type webhookPreset struct{}

func (webhookPreset) Kind() string { return KindWebhook }

func (webhookPreset) Request(ctx context.Context, t *Target, o Opened, p Payload, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range o.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	ts := time.Now().Unix()
	if at, ok := ctx.Value(timestampKey{}).(int64); ok {
		ts = at
	}
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, Sign(o.Secret, ts, body))
	return req, nil
}

type timestampKey struct{}

// reservedHeaders can't be set as custom headers.
var reservedHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Content-Type": true, "Transfer-Encoding": true,
	"Connection": true, "Te": true, "Upgrade": true, "Trailer": true, "Expect": true,
	"Proxy-Authorization": true, "Keep-Alive": true, "User-Agent": true,
}

// CheckHeaderName refuses a custom header name that isn't a valid token or
// that the delivery sets itself.
func CheckHeaderName(name string) error {
	if name == "" || strings.IndexFunc(name, func(r rune) bool {
		return r <= ' ' || r >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", r)
	}) >= 0 {
		return errors.New("A header name may hold letters, digits and - only.")
	}
	canon := textproto.CanonicalMIMEHeaderKey(name)
	if reservedHeaders[canon] || strings.HasPrefix(canon, "X-Neodesk-") {
		return errors.New("The header " + name + " is set by NeoDesk and can't be changed.")
	}
	return nil
}

// CheckHeaderValue refuses a header value with line breaks.
func CheckHeaderValue(value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("A header value can't hold line breaks.")
	}
	return nil
}

// endpoints is the sink of webhooks and notification channels.
type endpoints struct{ s *Service }

func (e *endpoints) Name() string { return endpointsSink }

// routeWait is how long an event waits for the channels it names (Router)
// while they can't be read: about six tries, one each claimStale. Then it
// goes to the targets that subscribe to it.
const routeWait = 30 * time.Minute

// waitedForRoutes reports whether an event is in the queue for routeWait.
func (e *endpoints) waitedForRoutes(ctx context.Context, id string) bool {
	var queued int64
	err := e.s.o.DB.QueryRow(ctx, `SELECT created_ms FROM integration_events WHERE id = ?`, id).Scan(&queued)
	return err == nil && e.s.o.Now().Sub(time.UnixMilli(queued)) >= routeWait
}

func (e *endpoints) Targets(ctx context.Context, ev Event) ([]string, error) {
	if ev.Type == WebhookTest {
		return nil, nil // the test goes to its one target directly
	}
	rows, err := e.s.o.DB.Query(ctx, `SELECT `+targetColumns+` FROM integration_targets WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	var all []*Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// targets an event names (Router) get it without subscribing, within
	// their limit (part). Audit entries and sign-ins name accounts and
	// actions of the whole console, so they go to a target of the whole
	// console only, named or not.
	named := map[string]bool{}
	for _, route := range e.s.routers() {
		ids, err := route(ctx, ev)
		if err != nil {
			err = fmt.Errorf("find the channels of %s %s: %w", ev.Type, ev.ID, err)
			if !e.waitedForRoutes(ctx, ev.ID) {
				return nil, err
			}
			e.s.logError("Sent without the channels it names, after "+routeWait.String()+":", err)
			continue
		}
		for _, id := range ids {
			named[id] = true
		}
	}
	var out []string
	for _, t := range all {
		if _, own := PresetFor(t.Kind).(OwnSink); own {
			continue // its own sink delivers to it
		}
		if IsAuditType(ev.Type) && t.ScopeType != ScopeAll {
			continue
		}
		if !named[t.ID] && !t.Wants(ev.Type) {
			continue
		}
		fits, err := e.s.InScope(ctx, t.ScopeType, t.ScopeID, ev)
		if err != nil {
			return nil, err // the event is handed out again
		}
		// An event from another system's data (a Wazuh alert) goes to a
		// named target only within its scope too: an alert of one
		// organization never reaches another's channel
		if named[t.ID] && ev.Source != "" && !fits {
			continue
		}
		if limited(ev.Type) {
			// what names no organization, a summary, can still have a part
			// for the target. What was raised from Wazuh keeps to its own
			// organization as well, and a summary of it names none
			if ev.Source == "" || fits {
				if _, fits, err = e.s.part(ctx, t, ev); err != nil {
					// The others don't wait for it. Deliver reads the limit
					// again and sends nothing it can't check
					fits = true
				}
			}
		}
		if fits {
			out = append(out, t.ID)
		}
	}
	return out, nil
}

func (e *endpoints) Gone(ctx context.Context, targetID, reason string) {
	e.s.switchOff(ctx, targetID, reason)
}

func (e *endpoints) Deliver(ctx context.Context, d *Delivery, ev Event) Attempt {
	t, err := loadTarget(ctx, e.s.o.DB, d.TargetID)
	if errors.Is(err, ErrNotFound) {
		return Attempt{Err: "the integration was deleted", Final: true}
	}
	if err != nil {
		return Attempt{Err: "the integration can't be read", NotAsked: true}
	}
	if !t.Enabled && ev.Type != WebhookTest {
		return Attempt{Err: "the integration is switched off", Final: true}
	}
	if auditOutOfScope(t, ev) {
		return Attempt{Err: errAuditOutOfScope, Final: true}
	}
	if out, err := e.s.sourcedOutOfScope(ctx, t, ev); err != nil {
		return Attempt{Err: errScopeUnread, NotAsked: true}
	} else if out {
		return Attempt{Err: errSourcedOutOfScope, Final: true}
	}
	ev, fits, err := e.s.part(ctx, t, ev)
	if err != nil {
		return Attempt{Err: err.Error(), NotAsked: true}
	}
	if !fits {
		return Attempt{Err: errSourcedOutOfScope, Final: true}
	}
	return e.s.send(ctx, t, d.ID, t.copyOf(ev))
}

// copyOf is the event as t gets it: a target of an organization reads
// that organization only, also of a device that is in others too, and no
// target reads that there are others.
func (t *Target) copyOf(ev Event) Event {
	if t.ScopeType == ScopeOrganization {
		return ev.ForOrganization(t.ScopeID)
	}
	return ev.ForOrganization("")
}

// errAuditOutOfScope ends a delivery of an audit entry or sign-in to a
// target that has a scope now.
const errAuditOutOfScope = "the integration is limited to an organization or a device group now and gets no audit entries"

// auditOutOfScope reports whether ev is an audit entry or a sign-in that
// t may not get: audit events go to targets of the whole console only,
// checked again as each delivery goes out, so one queued while the target
// had no scope, or sent again later, doesn't reach it once it has one.
func auditOutOfScope(t *Target, ev Event) bool {
	return IsAuditType(ev.Type) && t.ScopeType != ScopeAll
}

// errSourcedOutOfScope ends a delivery of an event from another system's
// data (a Wazuh alert) that no longer fits the target's scope.
const errSourcedOutOfScope = "the event's device or organization no longer fits the integration's scope"

// errScopeUnread is an attempt that couldn't read whether the event still
// fits; it is made again.
const errScopeUnread = "whether the event fits the integration's scope can't be read"

// sourcedOutOfScope reports whether ev, an event from another system's
// data (Source set), no longer fits t's scope as the delivery goes out:
// the scope is read as it is now (the target's, and the organization of
// the event's device, read again), and an event whose device left the
// organization the event names since it was queued goes to no scoped
// target. A target of the whole console takes it.
// Nothing is sent while that can't be read.
func (s *Service) sourcedOutOfScope(ctx context.Context, t *Target, ev Event) (bool, error) {
	if ev.Source == "" || t.ScopeType == ScopeAll {
		return false, nil
	}
	if ev.Device != nil && ev.Device.ID != "" {
		var all, named int
		err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN org_id = ? THEN 1 ELSE 0 END), 0) FROM org_devices WHERE device_id = ?`,
			ev.OrganizationID, ev.Device.ID).Scan(&all, &named)
		switch {
		case err == nil:
			if ev.OrganizationID == "" && all > 0 || ev.OrganizationID != "" && named == 0 {
				return true, nil
			}
		case !missingTable(err):
			return false, err
		}
	}
	fits, err := s.InScope(ctx, t.ScopeType, t.ScopeID, ev)
	return !fits, err
}

// Open opens a target's secrets.
func (s *Service) Open(t *Target) (Opened, error) {
	var o Opened
	var err error
	if o.Secret, err = s.o.Box.Open(t.Kind, t.ID, "secret", t.SecretSealed); err != nil {
		return o, err
	}
	headers, err := s.o.Box.Open(t.Kind, t.ID, "headers", t.HeadersSealed)
	if err != nil {
		return o, err
	}
	if headers != "" {
		if err := json.Unmarshal([]byte(headers), &o.Headers); err != nil {
			return o, errors.New("integrations: the stored headers are damaged")
		}
	}
	secrets, err := s.o.Box.Open(t.Kind, t.ID, "secrets", t.SecretsSealed)
	if err != nil {
		return o, err
	}
	if secrets != "" {
		if err := json.Unmarshal([]byte(secrets), &o.Secrets); err != nil {
			return o, errors.New("integrations: the stored secrets are damaged")
		}
	}
	return o, nil
}

// send makes one request of ev to t.
func (s *Service) send(ctx context.Context, t *Target, deliveryID string, ev Event) Attempt {
	preset := PresetFor(t.Kind)
	if preset == nil {
		return Attempt{Err: "unknown kind " + t.Kind, Final: true}
	}
	opened, err := s.Open(t)
	if err != nil {
		return Attempt{Err: err.Error()}
	}
	if snd, ok := preset.(Sender); ok {
		return snd.Send(ctx, s, t, opened, deliveryID, ev)
	}
	// file names only to a target that asked for them; never to a channel
	ev = fileNamesFor(t, ev)
	if t.Kind == KindWebhook {
		// the notification channels' messages leave the fields out
		ev = s.FieldsFor(ctx, t, ev)
	}
	p := Payload{Version: PayloadVersion, DeliveryID: deliveryID, Event: ev, Server: ServerRef{Name: s.ServerName(), URL: s.BaseURL()}}
	body, err := json.Marshal(p)
	if err != nil {
		return Attempt{Err: "the event can't be encoded", Final: true}
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, timestampKey{}, s.o.Now().Unix())
	req, err := preset.Request(ctx, t, opened, p, body)
	if err != nil {
		return Attempt{Err: err.Error(), Final: IsBlocked(err)}
	}
	if _, err := s.o.Guard.CheckURL(req.URL.String()); err != nil {
		return Attempt{Err: err.Error(), Final: true}
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set(HeaderDelivery, deliveryID)
	req.Header.Set(HeaderEvent, string(ev.Type))
	start := time.Now()
	resp, err := s.o.Guard.HTTPClient(RequestTimeout).Do(req)
	took := time.Since(start)
	if err != nil {
		return Attempt{Err: cleanError(err), Duration: took, Final: IsBlocked(err)}
	}
	defer resp.Body.Close()
	// A few bytes more, so that clip sees the whole last letter
	excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, ExcerptBytes+utf8.UTFMax))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	a := Attempt{Status: resp.StatusCode, Excerpt: string(excerpt), Duration: took}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		a.OK = true
	case resp.StatusCode == http.StatusGone:
		a.Disable = true
		a.Err = "the receiver answered 410 Gone"
	default:
		a.Err = "the receiver answered " + strconv.Itoa(resp.StatusCode)
		a.RetryAfter = retryAfter(resp.Header.Get("Retry-After"), s.o.Now())
	}
	return a
}

// cleanError is a request error without the address, which can hold a
// token in its query.
func cleanError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "no answer within " + RequestTimeout.String()
	}
	return err.Error()
}

func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

// Test sends a webhook.test event to one target at once, whether it is
// switched on or not, records it in the delivery log and returns the
// delivery.
func (s *Service) Test(ctx context.Context, targetID, by string) (*Delivery, error) {
	t, err := loadTarget(ctx, s.o.DB, targetID)
	if err != nil {
		return nil, err
	}
	ev := Event{Type: WebhookTest, Subject: "Test from NeoDesk", Link: IntegrationsLink(),
		Data: map[string]any{"message": "This is a test delivery of the integration " + t.Name + ".", "sent_by": by}}
	ev, err = s.emit(ctx, ev)
	if err != nil {
		return nil, err
	}
	now := ms(s.o.Now())
	sink := endpointsSink
	if own, ok := PresetFor(t.Kind).(OwnSink); ok {
		sink = own.SinkName()
	}
	d := &Delivery{ID: "dlv_" + orderedID(), Sink: sink, TargetID: t.ID, EventID: ev.ID, EventType: WebhookTest, Status: StatusPending, Created: httpx.MilliTime(now), Updated: httpx.MilliTime(now)}
	if _, err := s.o.DB.Exec(ctx, `INSERT INTO integration_deliveries
		(id, sink, target_id, event_id, event_type, status, attempts, next_ms, locked_until_ms, locked_by, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, ?, 'test', ?, ?)`,
		d.ID, d.Sink, d.TargetID, d.EventID, string(WebhookTest), now, now+lockFor.Milliseconds(), now, now); err != nil {
		return nil, err
	}
	a := s.send(ctx, t, d.ID, ev)
	// a test is one attempt: it isn't retried and doesn't count against
	// the target's run of failures
	d.Attempts = 1
	d.LastStatus, d.LastError, d.ResponseExcerpt, d.DurationMS = a.Status, clip(a.Err, 500), clip(a.Excerpt, ExcerptBytes), a.Duration.Milliseconds()
	d.Status = StatusFailed
	if a.OK {
		d.Status = StatusSucceeded
	}
	d.Updated = httpx.MilliTime(ms(s.o.Now()))
	_, err = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET status = ?, attempts = 1, locked_until_ms = 0, locked_by = '',
		last_status = ?, last_error = ?, response_excerpt = ?, duration_ms = ?, updated_ms = ? WHERE id = ?`,
		d.Status, d.LastStatus, d.LastError, d.ResponseExcerpt, d.DurationMS, d.Updated, d.ID)
	return d, err
}
