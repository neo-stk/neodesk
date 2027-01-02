package integrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// Sink is a kind of receiver of events: the webhooks and notification
// channels (sink "endpoints", in this package), and later parts such as
// ticket sync. The service hands every event to every sink once; a sink
// names the targets that want it, and the service then delivers it to
// each with retries, backoff and the delivery log.
type Sink interface {
	// Name is the sink's name in the deliveries table. It never changes.
	Name() string
	// Targets returns the ids of the targets that want ev.
	Targets(ctx context.Context, ev Event) ([]string, error)
	// Deliver makes one attempt to hand ev to the target.
	Deliver(ctx context.Context, d *Delivery, ev Event) Attempt
	// Gone is called when a target stopped accepting for good: an attempt
	// answered Attempt.Disable or the failures reached the limit. The
	// sink switches it off. reason is "failures" or "gone".
	Gone(ctx context.Context, targetID, reason string)
}

// Attempt is the outcome of one delivery attempt.
type Attempt struct {
	OK bool
	// Skipped records an event handled without sending it.
	Skipped bool
	// Unattempted leaves this delivery unchanged.
	Unattempted bool
	// Status is the HTTP status of the answer, 0 for none.
	Status int
	// Excerpt is the start of the answer's body, for the log.
	Excerpt string
	// Err is what went wrong, for the log; it holds no secret.
	Err string
	// Final says not to try again (a refusal that will not change).
	Final bool
	// NotAsked says that the server couldn't read what it needs to know
	// before it sends. The delivery is tried again, and the target's run of
	// failures doesn't grow: its receiver did nothing wrong.
	NotAsked bool
	// Disable says the target is gone (410): switch it off.
	Disable bool
	// RetryAfter is the wait the answer asked for, 0 for none.
	RetryAfter time.Duration
	Duration   time.Duration
}

// Retries and backoff. An attempt that fails waits Backoff(n) before the
// next; after MaxAttempts the delivery fails.
const (
	MaxAttempts    = 12
	backoffBase    = 30 * time.Second
	backoffCap     = 6 * time.Hour
	lockFor        = 2 * time.Minute
	claimStale     = 5 * time.Minute
	keepDeliveries = 30 * 24 * time.Hour
	// A target is switched off after DisableAfterFailures failed attempts
	// in a row that span at least DisableAfterTime: a burst of failures
	// in a minute doesn't switch it off, a target that's down for a day
	// does.
	DisableAfterFailures = 20
	DisableAfterTime     = 6 * time.Hour
)

// Backoff is the wait after the attempt-th failed attempt (1 for the
// first): 30 s doubled each time, at most 6 hours, with up to 20 % jitter
// either way so many deliveries that failed together don't come back
// together.
func Backoff(attempt int, jitter float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := backoffBase
	for i := 1; i < attempt && d < backoffCap; i++ {
		d *= 2
	}
	if d > backoffCap {
		d = backoffCap
	}
	// jitter is in [-1, 1]
	return d + time.Duration(float64(d)*0.2*jitter)
}

// Logger takes the lines the service logs. *kit.Logger is one.
type Logger interface {
	Info(args ...any)
	Error(args ...any)
}

// Options configure a Service.
type Options struct {
	DB *store.DB
	// Box seals and opens the secrets. nil: secrets can't be stored.
	Box *Box
	// Guard decides the outgoing addresses; nil is DefaultGuard.
	Guard *Guard
	// BaseURL is the console's address for links, "" for none.
	BaseURL func() string
	// ServerName names this server in the payload.
	ServerName func() string
	// Version is the server's version, for the CEF header ("" for none).
	Version func() string
	// Fields is the service of the devices' fields, for the values a
	// device's events carry; nil or a nil service: no fields.
	Fields func() *devicefields.Service
	// Audit writes an entry the server makes on its own (a target switched
	// off after failures).
	Audit func(ctx context.Context, action, details string)
	// OnSession is told of each remote session's start once, with the
	// account that opened it ("" when unknown) and its device; OnFleetTask
	// of each fleet task that starts, with who started it and on how many
	// devices. nil: nobody is told.
	OnSession   func(ctx context.Context, username, deviceID string, at time.Time)
	OnFleetTask func(ctx context.Context, startedBy, taskID, task string, devices int64)
	Logger      Logger
	Now         func() time.Time
	// Workers is how many deliveries run at once (default 4).
	Workers int
	// Poll is how often the queue is looked at without a nudge (default 5 s).
	Poll time.Duration
}

// Service is the event core: Emit puts events into the queue in the
// database, Run hands them to the sinks and delivers them.
type Service struct {
	o     Options
	id    string
	nudge chan struct{}
	// auditNudge wakes the audit feed (PokeAudit)
	auditNudge chan struct{}
	// sessionNudge wakes the session feed (PokeSessions)
	sessionNudge chan struct{}
	// secCap caps the security events per address (security.go)
	secCap securityCap
	// idleAdvanced is when the audit feed last moved its cursor with no
	// target wanting the entries
	idleAdvanced time.Time
	// idleServerEvents is the same for the server events feed
	idleServerEvents time.Time
	mu               sync.RWMutex
	sinks            map[string]Sink
	order            []string
	routes           []Router
	jitter           func() float64
}

// New makes the service. Call Ensure on the database first.
func New(o Options) *Service {
	if o.Guard == nil {
		o.Guard = DefaultGuard
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Poll <= 0 {
		o.Poll = 5 * time.Second
	}
	if o.BaseURL == nil {
		o.BaseURL = func() string { return "" }
	}
	if o.ServerName == nil {
		o.ServerName = func() string { return "NeoDesk" }
	}
	if o.Version == nil {
		o.Version = func() string { return "" }
	}
	s := &Service{
		o: o, id: uuid.NewString(), nudge: make(chan struct{}, 1), auditNudge: make(chan struct{}, 1), sessionNudge: make(chan struct{}, 1), sinks: map[string]Sink{},
		jitter: func() float64 { return rand.Float64()*2 - 1 },
	}
	s.AddSink(&endpoints{s: s})
	s.AddSink(&syslogSink{s: s})
	return s
}

// AddSink registers a sink. Later parts call it at the console's start.
func (s *Service) AddSink(k Sink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sinks[k.Name()]; !ok {
		s.order = append(s.order, k.Name())
	}
	s.sinks[k.Name()] = k
}

// Router names webhooks and channels that get an event whether they
// subscribe to its type or not: the channels of the alert rule that
// raised an alert, the channels a workflow step picked. The ids of
// targets that don't exist or are switched off are skipped; a target
// that also subscribes gets the event once.
type Router func(ctx context.Context, ev Event) []string

// AddRouter registers a router. Call it at the console's start.
func (s *Service) AddRouter(r Router) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes = append(s.routes, r)
}

func (s *Service) routers() []Router {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Router(nil), s.routes...)
}

func (s *Service) sink(name string) Sink {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sinks[name]
}

func (s *Service) allSinks() []Sink {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Sink, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.sinks[n])
	}
	return out
}

// DB is the service's database.
func (s *Service) DB() *store.DB { return s.o.DB }

// Box is the service's secret box.
func (s *Service) Box() *Box { return s.o.Box }

// UseGuard replaces the address guard. Only tests call it, to reach
// servers of net/http/httptest on loopback.
func (s *Service) UseGuard(g *Guard) { s.o.Guard = g }

// Guard is the service's address guard.
func (s *Service) Guard() *Guard { return s.o.Guard }

// Now is the service's clock.
func (s *Service) Now() time.Time { return s.o.Now() }

// BaseURL is the console's address, "" when none is known.
func (s *Service) BaseURL() string { return strings.TrimSuffix(s.o.BaseURL(), "/") }

// ServerName names this server.
func (s *Service) ServerName() string { return s.o.ServerName() }

// Version is the server's version, "" when unknown.
func (s *Service) Version() string { return s.o.Version() }

func (s *Service) logError(args ...any) {
	if s.o.Logger != nil {
		s.o.Logger.Error(args...)
	}
}

func (s *Service) logInfo(args ...any) {
	if s.o.Logger != nil {
		s.o.Logger.Info(args...)
	}
}

func (s *Service) poke() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// Emit puts an event into the queue. It fills the id, the time, the
// device's name and organization when they are missing, and makes the
// link absolute. An event with a Key that was emitted before is dropped.
// A nil service does nothing, so callers need no check.
func (s *Service) Emit(ctx context.Context, ev Event) {
	if s == nil {
		return
	}
	if err := s.emitOnce(ctx, ev); err != nil {
		s.logError("Event "+string(ev.Type)+" not queued:", err)
	}
}

// EmitChecked is Emit that answers whether the event was queued: for a
// caller that retries until it is (an alert raised from Wazuh). It isn't
// when the device's organizations can't be read. With a Key, an event
// queued before counts as queued.
func (s *Service) EmitChecked(ctx context.Context, ev Event) error {
	if s == nil {
		return nil
	}
	_, err := s.emit(ctx, ev)
	return err
}

func (s *Service) emit(ctx context.Context, ev Event) (Event, error) {
	ctx = context.WithoutCancel(ctx)
	ev, err := s.take(ctx, ev)
	if err == nil {
		_, err = s.insertEvent(ctx, s.o.DB, ev)
	}
	if err != nil {
		return ev, err
	}
	s.poke()
	return ev, nil
}

// emitOnce is emit for a caller that doesn't try again. An event whose
// device's organizations can't be read is queued without them, for the
// targets of the whole console: later than now it would reach nobody.
func (s *Service) emitOnce(ctx context.Context, ev Event) error {
	ctx = context.WithoutCancel(ctx)
	ev, err := s.take(ctx, ev)
	if err != nil {
		s.logError("Event "+string(ev.Type)+" goes to no organization's integrations:", err)
	}
	if _, err := s.insertEvent(ctx, s.o.DB, ev); err != nil {
		return err
	}
	s.poke()
	return nil
}

// take prepares an event that comes in by Emit: one that follows from
// another system's data has its source in ctx (auditlog.WithSource).
func (s *Service) take(ctx context.Context, ev Event) (Event, error) {
	if ev.Source == "" {
		ev.Source = auditlog.SourceOf(ctx)
	}
	return s.prepare(ctx, s.o.DB, ev)
}

// prepare fills what Emit fills: the id, the time, the device's name and
// organization, the absolute link. It reads with q, the database or the
// transaction the event is written in. The error says that the device's
// organizations couldn't be read: the event names none then, and would
// miss their targets.
func (s *Service) prepare(ctx context.Context, q store.Querier, ev Event) (Event, error) {
	var unread error
	if ev.ID == "" {
		// time-ordered: events emitted one after the other sort in that
		// order (the ordered sinks deliver by it)
		ev.ID = "evt_" + orderedID()
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = httpx.TimeOf(s.o.Now())
	}
	ev.OccurredAt = httpx.TimeOf(ev.OccurredAt.UTC())
	if ev.Device != nil {
		// the field values are filled per target as the event goes out
		d := *ev.Device
		d.Fields = nil
		ev.Device = &d
	}
	if ev.Device != nil && ev.Device.ID != "" {
		if ev.Device.Name == "" {
			ev.Device.Name = deviceName(ctx, q, ev.Device.ID)
		}
		// an audit entry or sign-in belongs to the organization its sealed
		// reference names, or to none: never to the device's organization
		// of today. Any other event about a device belongs to all of the
		// device's organizations, except where it names one: a run of an
		// organization's fleet task, what came from a Wazuh connection
		if ev.OrganizationID == "" && !IsAuditType(ev.Type) || ev.Type == HelpRequestOpened {
			orgs, err := deviceOrgs(ctx, q, ev.Device.ID)
			unread = err
			if ev.OrganizationID == "" && len(orgs) > 0 {
				ev.OrganizationID = orgs[0]
			}
			if ev.Source == "" {
				ev.otherOrgs = slices.DeleteFunc(orgs, func(org string) bool { return org == ev.OrganizationID })
			}
		}
	}
	if ev.Link != "" && strings.HasPrefix(ev.Link, "/") {
		if base := s.BaseURL(); base != "" {
			ev.Link = base + ev.Link
		} else {
			ev.Link = ""
		}
	}
	return ev, unread
}

// insertEvent writes a prepared event into the queue with q (the database
// or a transaction) and reports whether it was new: an event whose id or
// key the queue has is left out.
func (s *Service) insertEvent(ctx context.Context, q store.Querier, ev Event) (bool, error) {
	body, err := ev.marshal()
	if err != nil {
		return false, err
	}
	deviceID := ""
	if ev.Device != nil {
		deviceID = ev.Device.ID
	}
	var key any
	if ev.Key != "" {
		key = ev.Key
	}
	res, err := q.Exec(ctx, `INSERT INTO integration_events (id, type, occurred_ms, org_id, device_id, body, dedupe_key, state, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?) ON CONFLICT DO NOTHING`,
		ev.ID, string(ev.Type), ms(ev.OccurredAt.Time), ev.OrganizationID, deviceID, string(body), key, ms(s.o.Now()))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func deviceName(ctx context.Context, q store.Querier, id string) string {
	var name sql.NullString
	if err := q.QueryRow(ctx, `SELECT hostname FROM peers WHERE id = ?`, id).Scan(&name); err != nil {
		return ""
	}
	return name.String
}

// deviceOrg is the first of a device's organizations by ID, "" for none.
func (s *Service) deviceOrg(ctx context.Context, id string) string {
	if orgs, _ := deviceOrgs(ctx, s.o.DB, id); len(orgs) > 0 {
		return orgs[0]
	}
	return ""
}

// deviceOrgs are a device's organizations, ordered by ID; none on a
// database the signal server never ran on.
func deviceOrgs(ctx context.Context, q store.Querier, id string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT org_id FROM org_devices WHERE device_id = ? ORDER BY org_id`, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the organizations of device %s: %w", id, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var org string
		if rows.Scan(&org) == nil && org != "" {
			out = append(out, org)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the organizations of device %s: %w", id, err)
	}
	return out, nil
}

// InScope reports whether an event falls in a target's scope: every event
// for a target without one; for an organization the events of that
// organization, among them those of a device that is in others too; for a device group the events about a device in it.
// Events that can't be placed don't reach a scoped target. Audit and
// sign-in events reach only targets without a scope, also when the entry
// names a device or an organization. An error says that the group's
// devices can't be read, which is neither yes nor no.
func (s *Service) InScope(ctx context.Context, scopeType, scopeID string, ev Event) (bool, error) {
	if IsAuditType(ev.Type) && scopeType != ScopeAll {
		return false, nil
	}
	switch scopeType {
	case ScopeAll:
		return true, nil
	case ScopeOrganization:
		return ev.In(scopeID), nil
	case ScopeDeviceGroup:
		if ev.Device == nil || ev.Device.ID == "" || scopeID == "" {
			return false, nil
		}
		in, err := s.o.DB.Exists(ctx, `SELECT 1 FROM device_group_members WHERE device_group_id = ? AND peer_id = ?`, scopeID, ev.Device.ID)
		if err != nil && !missingTable(err) {
			return false, fmt.Errorf("read the devices of group %s: %w", scopeID, err)
		}
		return in, nil
	}
	return false, nil
}

// TicketInScope is InScope for the events of a ticket about the device, ""
// for a ticket without one.
func (s *Service) TicketInScope(ctx context.Context, scopeType, scopeID, deviceID string) (bool, error) {
	ev := Event{Type: TicketChanged}
	if deviceID != "" {
		ev.Device = &Device{ID: deviceID}
	}
	ev, err := s.prepare(ctx, s.o.DB, ev)
	if err != nil {
		return false, err
	}
	return s.InScope(ctx, scopeType, scopeID, ev)
}

// Run hands out and delivers events until ctx ends. Every instance of a
// cluster runs it: rows are claimed in the database, so each event is
// handed out once and each attempt made once.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(s.o.Poll)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	sem := make(chan struct{}, s.o.Workers)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		s.Step(ctx, sem, &wg)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.nudge:
		case <-prune.C:
			s.Prune(ctx)
		}
	}
}

// Step hands out the new events and starts the deliveries that are due.
// Tests call it with a nil sem to run everything before it returns.
func (s *Service) Step(ctx context.Context, sem chan struct{}, wg *sync.WaitGroup) {
	for {
		n, err := s.FanOut(ctx)
		if err != nil {
			s.logError("Handing out events:", err)
			break
		}
		if n == 0 {
			break
		}
	}
	due, err := s.claimDue(ctx, 20)
	if err != nil {
		s.logError("Reading due deliveries:", err)
		return
	}
	for _, d := range due {
		if sem == nil {
			s.attempt(ctx, d)
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Add(1)
		go func(d *Delivery) {
			defer wg.Done()
			defer func() { <-sem }()
			s.attempt(ctx, d)
		}(d)
	}
	if len(due) == 20 {
		s.poke()
	}
	s.stepOrdered(ctx, sem, wg)
}

// FanOut hands up to 50 new events to the sinks: one delivery row per
// target that wants it. It returns how many events it handled.
func (s *Service) FanOut(ctx context.Context) (int, error) {
	now := ms(s.o.Now())
	rows, err := s.o.DB.Query(ctx, `SELECT id FROM integration_events
		WHERE state = 0 OR (state = 1 AND claimed_ms < ?) ORDER BY created_ms, id LIMIT 50`, now-claimStale.Milliseconds())
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	handled := 0
	for _, id := range ids {
		res, err := s.o.DB.Exec(ctx, `UPDATE integration_events SET state = 1, claimed_ms = ?
			WHERE id = ? AND (state = 0 OR (state = 1 AND claimed_ms < ?))`, now, id, now-claimStale.Milliseconds())
		if err != nil {
			return handled, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // another instance took it
		}
		ev, err := loadEvent(ctx, s.o.DB, id)
		if err != nil {
			s.logError("Event "+id+" can't be read:", err)
			if !errors.Is(err, ErrNotFound) && !errors.Is(err, errEventInvalid) {
				continue
			}
			_, _ = s.o.DB.Exec(ctx, `UPDATE integration_events SET state = 2 WHERE id = ?`, id)
			continue
		}
		targets := 0
		for _, k := range s.allSinks() {
			if ev.Type == WebhookTest || ev.Type == IntegrationHeartbeat {
				break // a test is queued for its own target
			}
			if ev.Only != "" && ev.Only != k.Name() {
				continue
			}
			ids, err := k.Targets(ctx, ev)
			if err != nil {
				return handled, err
			}
			targets += len(ids)
			for _, t := range ids {
				delivery, due := "dlv_"+orderedID(), now
				if rule := collectRule(ev); rule != "" && k.Name() == endpointsSink {
					// An alert that can't be counted goes out by itself
					if at, err := s.collect(ctx, s.o.DB, delivery, t, rule, now); err != nil {
						s.logError("Counting the alerts of a channel:", err)
					} else {
						due = at
					}
				}
				if _, err := s.o.DB.Exec(ctx, `INSERT INTO integration_deliveries
					(id, sink, target_id, event_id, event_type, status, attempts, next_ms, created_ms, updated_ms)
					VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, ?, ?) ON CONFLICT DO NOTHING`,
					delivery, k.Name(), t, ev.ID, string(ev.Type), due, now, now); err != nil {
					return handled, err
				}
			}
		}
		// An event nobody wants isn't kept; a test is kept for its delivery
		q := `UPDATE integration_events SET state = 2 WHERE id = ?`
		if targets == 0 && ev.Type != WebhookTest {
			q = `DELETE FROM integration_events WHERE id = ?`
		}
		if _, err := s.o.DB.Exec(ctx, q, id); err != nil {
			return handled, err
		}
		handled++
	}
	return handled, nil
}

// claimDue locks up to n due deliveries for this instance.
func (s *Service) claimDue(ctx context.Context, n int) ([]*Delivery, error) {
	now := ms(s.o.Now())
	until := now + lockFor.Milliseconds()
	lock := s.id + ":" + uuid.NewString()
	// the deliveries of ordered sinks go one after the other (stepOrdered)
	skip, skipArgs := "", []any{}
	for _, k := range s.allSinks() {
		if _, ok := k.(OrderedSink); ok {
			skip += ` AND sink <> ?`
			skipArgs = append(skipArgs, k.Name())
		}
	}
	// On SQLite the console has one write connection, and a statement on it
	// waits up to five seconds while another connection holds the file. An
	// idle server has nothing due every time, so it asks on a read
	// connection first and takes the write connection only for work.
	var first string
	err := s.o.DB.QueryRow(ctx, `SELECT id FROM integration_deliveries WHERE status = 'pending' AND next_ms <= ? AND locked_until_ms < ?`+skip+`
		LIMIT 1`, append([]any{now, now}, skipArgs...)...).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	args := append([]any{until, lock, now, now}, skipArgs...)
	args = append(args, n, now)
	_, err = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET locked_until_ms = ?, locked_by = ?
		WHERE id IN (SELECT id FROM integration_deliveries WHERE status = 'pending' AND next_ms <= ? AND locked_until_ms < ?`+skip+`
			ORDER BY next_ms, id LIMIT ?)
		AND status = 'pending' AND locked_until_ms < ?`, args...)
	if err != nil {
		return nil, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT `+deliveryColumns+` FROM integration_deliveries WHERE locked_by = ? ORDER BY next_ms, id`, lock)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// attempt makes one attempt of a locked delivery and records it.
func (s *Service) attempt(ctx context.Context, d *Delivery) {
	k := s.sink(d.Sink)
	ev, err := loadEvent(ctx, s.o.DB, d.EventID)
	var a Attempt
	switch {
	case k == nil:
		a = Attempt{Err: "no receiver for " + d.Sink + " on this server", Final: true}
	case err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, errEventInvalid):
		s.logError("Event "+d.EventID+" can't be read:", err)
		a = Attempt{Err: "temporary event read failure", NotAsked: true}
	case err != nil:
		a = Attempt{Err: "the event is gone", Final: true}
	default:
		list, ok, taken, err := s.collected(ctx, d, ev)
		if taken {
			return // its alert is in another delivery's list
		}
		if ok {
			ev = list
		}
		if err != nil {
			a = Attempt{Err: "the collected alerts can't be read", NotAsked: true}
			break
		}
		a = k.Deliver(ctx, d, ev)
	}
	if ctx.Err() != nil && !a.OK {
		// shutting down: leave it for the next start, unlocked
		_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE integration_deliveries SET locked_until_ms = 0 WHERE id = ?`, d.ID)
		return
	}
	s.record(context.WithoutCancel(ctx), d, a, k)
}

func (s *Service) record(ctx context.Context, d *Delivery, a Attempt, k Sink) {
	now := s.o.Now()
	d.Attempts++
	d.LastStatus = a.Status
	d.LastError = clip(a.Err, 500)
	d.ResponseExcerpt = clip(a.Excerpt, ExcerptBytes)
	d.DurationMS = a.Duration.Milliseconds()
	switch {
	case a.OK:
		d.Status = StatusSucceeded
	case a.Final || a.Disable || d.Attempts >= MaxAttempts:
		d.Status = StatusFailed
	default:
		d.Status = StatusPending
		wait := Backoff(d.Attempts, s.jitter())
		if a.RetryAfter > wait {
			wait = min(a.RetryAfter, backoffCap)
		}
		d.Next = httpx.MilliTime(ms(now.Add(wait)))
	}
	if _, err := s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET status = ?, attempts = ?, next_ms = ?, locked_until_ms = 0,
		locked_by = '', last_status = ?, last_error = ?, response_excerpt = ?, duration_ms = ?, updated_ms = ? WHERE id = ?`,
		d.Status, d.Attempts, d.Next, d.LastStatus, d.LastError, d.ResponseExcerpt, d.DurationMS, ms(now), d.ID); err != nil {
		s.logError("Recording delivery "+d.ID+":", err)
		return
	}
	if k == nil || d.Sink != endpointsSink {
		if !a.OK && a.Disable && k != nil {
			k.Gone(ctx, d.TargetID, "gone")
		}
		return
	}
	if a.NotAsked {
		return
	}
	s.countOutcome(ctx, d.TargetID, a, now)
}

// noteOutcome keeps a target's run of failures and its last success and
// failure for the console, without switching it off.
func (s *Service) noteOutcome(ctx context.Context, targetID string, ok bool, now time.Time) {
	if ok {
		_, _ = s.o.DB.Exec(ctx, `UPDATE integration_targets SET failures = 0, failing_since_ms = 0, last_success_ms = ? WHERE id = ?`, ms(now), targetID)
		return
	}
	_, _ = s.o.DB.Exec(ctx, `UPDATE integration_targets SET failures = failures + 1, last_failure_ms = ?,
		failing_since_ms = CASE WHEN failing_since_ms = 0 THEN ? ELSE failing_since_ms END WHERE id = ?`, ms(now), ms(now), targetID)
}

// countOutcome keeps a target's run of failures and switches it off when
// the run is long enough, or at once when it answered 410 Gone.
func (s *Service) countOutcome(ctx context.Context, targetID string, a Attempt, now time.Time) {
	if a.OK {
		_, _ = s.o.DB.Exec(ctx, `UPDATE integration_targets SET failures = 0, failing_since_ms = 0, last_success_ms = ? WHERE id = ?`, ms(now), targetID)
		return
	}
	_, _ = s.o.DB.Exec(ctx, `UPDATE integration_targets SET failures = failures + 1, last_failure_ms = ?,
		failing_since_ms = CASE WHEN failing_since_ms = 0 THEN ? ELSE failing_since_ms END WHERE id = ?`, ms(now), ms(now), targetID)
	if a.Disable {
		s.switchOff(ctx, targetID, "gone")
		return
	}
	var failures int
	var since int64
	var enabled int
	if err := s.o.DB.QueryRow(ctx, `SELECT failures, failing_since_ms, enabled FROM integration_targets WHERE id = ?`, targetID).Scan(&failures, &since, &enabled); err != nil {
		return
	}
	if enabled != 0 && failures >= DisableAfterFailures && since > 0 && now.Sub(time.UnixMilli(since)) >= DisableAfterTime {
		s.switchOff(ctx, targetID, "failures")
	}
}

// switchOff disables a target because it kept failing ("failures") or
// answered that it is gone ("gone"), cancels what waits for it, writes an
// audit entry and leaves the notice the console shows.
func (s *Service) switchOff(ctx context.Context, targetID, reason string) {
	res, err := s.o.DB.Exec(ctx, `UPDATE integration_targets SET enabled = 0, disabled_reason = ?, updated_ms = ? WHERE id = ? AND enabled = 1`,
		reason, ms(s.o.Now()), targetID)
	if err != nil {
		s.logError("Switching off "+targetID+":", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	s.cancelPending(ctx, targetID)
	var name, kind string
	_ = s.o.DB.QueryRow(ctx, `SELECT name, kind FROM integration_targets WHERE id = ?`, targetID).Scan(&name, &kind)
	s.logInfo("Integration " + name + " (" + kind + ") switched off: " + reason)
	if s.o.Audit != nil {
		s.o.Audit(ctx, "integration_disabled", kind+" "+targetID+" ("+name+") switched off after "+map[string]string{
			"failures": "repeated failed deliveries", "gone": "the receiver answered 410 Gone"}[reason])
	}
}

func (s *Service) cancelPending(ctx context.Context, targetID string) {
	_, _ = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET status = 'cancelled', updated_ms = ? WHERE target_id = ? AND status = 'pending'`,
		ms(s.o.Now()), targetID)
}

// Redeliver queues a delivery again as a new delivery of the same event
// to the same target, due now. It returns the new delivery.
func (s *Service) Redeliver(ctx context.Context, id string) (*Delivery, error) {
	d, err := loadDelivery(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	if _, durable := s.sink(d.Sink).(DurableOrderedSink); durable {
		return nil, ErrNotFound
	}
	if d.Status == StatusPending {
		now := ms(s.o.Now())
		_, err := s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET next_ms = ?, updated_ms = ? WHERE id = ? AND status = 'pending'`, now, now, id)
		s.poke()
		d.Next = httpx.MilliTime(now)
		return d, err
	}
	if err := s.uncollect(ctx, id); err != nil {
		return nil, err
	}
	now := ms(s.o.Now())
	_, err = s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET status = 'pending', attempts = 0, next_ms = ?, locked_until_ms = 0,
		locked_by = '', updated_ms = ? WHERE id = ?`, now, now, id)
	if err != nil {
		return nil, err
	}
	s.poke()
	return loadDelivery(ctx, s.o.DB, id)
}

// Deliveries lists the newest deliveries of a target, at most limit.
func (s *Service) Deliveries(ctx context.Context, targetID string, limit int) ([]*Delivery, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.o.DB.Query(ctx, `SELECT `+deliveryColumns+` FROM integration_deliveries WHERE target_id = ?
		ORDER BY created_ms DESC, id DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Delivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Delivery reads one delivery with its event.
func (s *Service) Delivery(ctx context.Context, id string) (*Delivery, Event, error) {
	d, err := loadDelivery(ctx, s.o.DB, id)
	if err != nil {
		return nil, Event{}, err
	}
	ev, err := loadEvent(ctx, s.o.DB, d.EventID)
	if errors.Is(err, ErrNotFound) {
		return d, Event{ID: d.EventID, Type: d.EventType}, nil
	}
	if err != nil {
		return d, ev, err
	}
	// the event as its target would get it now: the queue keeps a file
	// transfer's names, a target that doesn't send them (or is gone)
	// doesn't show them, and an organization's target reads its own
	// organization
	t, err := loadTarget(ctx, s.o.DB, d.TargetID)
	if errors.Is(err, ErrNotFound) {
		t, err = &Target{}, nil
	}
	if err != nil {
		return d, Event{}, err
	}
	ev, fits, err := s.part(ctx, t, ev)
	if err != nil {
		return d, Event{}, err
	}
	if !fits {
		return d, Event{ID: ev.ID, Type: ev.Type, OccurredAt: ev.OccurredAt}, nil
	}
	return d, fileNamesFor(t, t.copyOf(ev)), nil
}

// Prune deletes deliveries that ended more than 30 days ago and the events
// nothing waits for any more.
func (s *Service) Prune(ctx context.Context) {
	cut := ms(s.o.Now().Add(-keepDeliveries))
	if err := s.o.DB.DeleteSome(ctx, `integration_deliveries WHERE status <> 'pending' AND updated_ms < ?`, cut); err != nil {
		s.logError("Pruning deliveries:", err)
		return
	}
	if err := s.o.DB.DeleteSome(ctx, `integration_collected WHERE created_ms < ?
		AND NOT EXISTS (SELECT 1 FROM integration_deliveries d WHERE d.id = integration_collected.delivery_id)`, cut); err != nil {
		s.logError("Pruning collected alerts:", err)
	}
	if err := s.o.DB.DeleteSome(ctx, `integration_events WHERE state = 2 AND created_ms < ?
		AND NOT EXISTS (SELECT 1 FROM integration_deliveries d WHERE d.event_id = integration_events.id)`, cut); err != nil {
		s.logError("Pruning events:", err)
	}
}

// ExcerptBytes is how much of an answer the delivery log keeps.
const ExcerptBytes = 1000

// clip is a text of another server as the delivery log keeps it: at most n
// bytes that end with a whole letter, and nothing PostgreSQL refuses in a
// text, such as bytes that aren't UTF-8 or a NUL. Without that the delivery
// couldn't be recorded, and would be sent again and again.
func clip(s string, n int) string {
	return httpx.CutBytes(strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", ""), n)
}

func newID() string { return uuid.NewString() }

// orderedID is a UUIDv7: its text sorts by the time it was made, and ids
// made one after the other in this process sort in that order.
func orderedID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

func queryEscape(s string) string { return url.QueryEscape(s) }
