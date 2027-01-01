package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The alert reader (B3, W67). Each connection with an indexer and the
// import switched on is asked every AlertPollEvery, on the instance that
// holds the lease wazuh-sync, under the claim of its sync of kind
// SyncAlerts (wazuh_syncs), like the agent sync.
//
// Whose alerts. Several managers can write into one indexer, each with
// its own agent ids and alert ids, so the reader asks only for its own
// manager's alerts (W73): by cluster.name when the manager is a cluster,
// by manager.name otherwise, with the connection's state manager, which
// the connection test and the agent sync keep. Until it is known the
// reader reads nothing; another one starts a new feed.
//
// What it covers. The main walk reads wazuh-alerts-* in the order time,
// manager, alert id with search_after, from where the feed starts (the
// switch-on, or up to a day before it) and never past now. Sweeps reread
// what the indexer took in late (W72). A sweep has a stored range and
// position: it rereads from the start of the previous sweep minus the
// connection's reach (60 minutes unless set, at most a day) up to where
// the main walk was when it started, page by page across polls, and the
// next sweep starts only when it finished. So:
//
//	every alert the indexer takes in at most the reach after its own time
//	is read by the main walk or by the first sweep that starts after it
//	arrived, however long sweeps take.
//
// (A sweep k starts at S(k) with the main walk at P(k) and reads from
// S(k-1) minus the reach to P(k). An alert of time T taken in at I, with
// S(k-1) < I <= S(k) and I - reach <= T, has T >= S(k-1) - reach; and T
// <= P(k) unless the main walk had not passed T at S(k), and then the
// main walk reads it.) What a slow reader costs is delay, never a gap:
// a sweep that runs longer than the reach shows as "rereading: behind"
// with its lag. An alert the indexer takes in later than the reach
// after its own time is missed: Wazuh's alert documents carry no time
// of indexing. Every fourth poll a sweep goes first, whatever the main
// walk wants; with a share of one request the two take turns.
//
// What it keeps. An alert is one row of wazuh_alerts or joins a storm's
// row; its key (connection, feed, manager, alert id) is kept in
// wazuh_alert_keys KeyKeep (26 hours, the longest reach and two hours),
// and as long as a sweep still has to reread its time, so reading it
// again changes nothing. A page, the walk's move and its counters are
// one transaction, which holds only while the poll still holds its
// claim, the connection still has the feed the poll started with and
// the import on, and the walk is where the poll read it. The agent's
// link to a device is read in that transaction (on PostgreSQL locking the
// link's row, which every device lifecycle statement changes first), so a
// device moved, renamed or deleted between two pages never gets an
// alert under its old id.
//
// What stops it. Nothing for good: equal sort keys are duplicates and
// pass; a hit that can't be read is skipped and counted; a hit in the
// future is skipped and counted and never moves the walk; the page size
// the reader fell back to for answers too large is kept until
// goodPollsToGrow polls went well, and the shape it fell back to is kept
// for that page, so a poll of one request still gets down to reading an
// alert by its position. A feed the reader can't follow (a full page
// that doesn't move forward, hits out of order) is shown as stalled with
// the reason and since when. What is stored and waiting is raised
// also while the search fails. When more than MaxPendingAlerts rows wait
// for the rules, the reader waits for them ("raising").
//
// Organizations. A connection of an organization needs an agent group
// (without one, every agent of a shared manager would count as its own)
// and reads nothing until one complete agent sync of the current
// generation exists: an alert read before would spend its key. Then it
// imports only the alerts of agents in its inventory and not gone; the
// others are skipped and counted. A server-wide connection imports all.
//
// Provenance. When the installation's id can't be read, the reader reads
// nothing: whether an alert is about this installation's own events
// can't be decided, and rows about NeoDesk's events are never kept
// undecided.
//
// Budget. The reader takes a quarter of the connection's request budget
// (alertPages): with the default of 30 a minute, two requests a poll.
// When the indexer has more than that, the walks fall behind and catch
// up; neodesk_wazuh_alert_lag_seconds shows by how much.

// ErrAlertsOff is a poll asked of a connection that is off, has no
// indexer, has the import off, or is an organization's connection without
// the agent sync or an agent group.
var ErrAlertsOff = errors.New("wazuh: the alert import is off for this connection")

// ImportedAlert is a row the alert rules decide on: the first alert of
// a row, never one that joined a storm.
type ImportedAlert struct {
	RowID int64
	// Feed is the connection's feed (generation) the alert was read in: an
	// alert of a new feed with an old feed's manager and id is a new alert
	Feed           int64
	ConnectionID   string
	ConnectionName string
	// ServerConnection is an alert read through a connection of the
	// server: an organization's copy of it doesn't name the connection
	ServerConnection bool
	Manager          string
	AlertID          string
	TimeMS           int64
	AgentID          string
	AgentName        string
	DeviceID         string
	DeviceName       string
	OrgID            string
	Level            int
	RuleID           string
	Description      string
	Groups           []string
	MITRE            []string
	AboutNeoDesk     bool
	// Late is an alert a sweep found, after the main walk passed its time
	Late bool
}

// AlertRaiser is what decides on imported alerts: the alert rules.
type AlertRaiser interface {
	// RaiseWazuh decides on each alert and answers how many alerts the
	// rules raised and, by row, the alerts a rule's cooldown held back.
	// An error leaves them all to the next poll (an alert a rule raised
	// already is refused by its external_id); a failed read of the rules
	// is an error.
	RaiseWazuh(ctx context.Context, alerts []ImportedAlert) (int, map[int64]HeldBack, error)
	// ImportSwitchedOn is called with every poll: the first time it makes
	// the default rule, then nothing.
	ImportSwitchedOn(ctx context.Context) error
	// WorkOf counts what the raised alerts of a connection still have to
	// send (their events, tickets and audit entries) and what gave up.
	WorkOf(ctx context.Context, connectionID string) (AlertWork, error)
}

// AlertWork is what raised alerts still have to send, and what gave up
// after its tries.
type AlertWork struct {
	Waiting int64 `json:"work_waiting_count"`
	Failed  int64 `json:"work_failed_count"`
}

// SetAlertRaiser names what decides on imported alerts; nil decides
// nothing, and the rows are kept without being raised.
func (s *Service) SetAlertRaiser(r AlertRaiser) {
	s.mu.Lock()
	s.raiser = r
	s.mu.Unlock()
}

func (s *Service) alertRaiser() AlertRaiser {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raiser
}

// AlertPollResult is what one poll did.
type AlertPollResult struct {
	ConnectionID string `json:"connection_id"`
	// New counts new rows, Collapsed alerts that joined a storm's row,
	// Duplicates alerts read before, Late alerts the second walk found,
	// NeoDesk new rows about NeoDesk's events, Unreadable hits that
	// couldn't be read, Foreign alerts of agents not the connection's,
	// Future hits ahead of now, Hidden members left out.
	New        int `json:"new_count"`
	Collapsed  int `json:"collapsed_count"`
	Duplicates int `json:"duplicate_count"`
	Late       int `json:"late_count"`
	NeoDesk    int `json:"neodesk_count"`
	Unreadable int `json:"unreadable_count"`
	Foreign    int `json:"skipped_foreign_count"`
	Future     int `json:"future_count"`
	Hidden     int `json:"hidden_count"`
	// Handed counts rows handed to the alert rules, Raised the alerts
	// they raised, Unfit rows whose device or organization no longer fit
	// when it was their turn.
	Handed   int `json:"handed_count"`
	Raised   int `json:"raised_count"`
	Unfit    int `json:"unfit_count"`
	Requests int `json:"request_count"`
	// CaughtUp: the main walk read everything up to now; Behind: it
	// stopped at its share of the budget; Raising: the reader waited for
	// the rules; Rechecked: a sweep had a turn; Swept: a sweep finished.
	// NotReading says why the poll read nothing (no manager name yet, no
	// complete agent sync of an organization's connection).
	CaughtUp   bool   `json:"caught_up"`
	Behind     bool   `json:"behind"`
	Raising    bool   `json:"raising"`
	Rechecked  bool   `json:"rechecked"`
	Swept      bool   `json:"swept"`
	NotReading string `json:"not_reading"`
	Stalled    string `json:"stalled"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
	// server are the new live alerts about this installation's own
	// events a rule on the server itself may act on, handed over after
	// the page is stored
	server []ServerAlert
}

// alertImportOn reports whether a connection's alerts are read.
func alertImportOn(c *Connection) bool {
	return c.Enabled && c.Sync.Alerts && hasIndexerLogin(c) && (c.Scope != ScopeOrganization || (c.Sync.Agents && (c.AgentGroup != "" || c.WholeManager)))
}

// alertSource is the manager or the cluster whose alerts the connection
// reads (W73): the connection's state manager (state_manager.go, kept by
// the connection test and the agent sync), which is the cluster's name
// when the manager is a cluster and the manager's name otherwise; neither
// before it is known.
func alertSource(c *Connection) (manager, cluster string) {
	switch {
	case c.StateManager == "":
		return "", ""
	case c.ClusterName != "" && c.ClusterName == c.StateManager:
		return "", c.StateManager
	}
	return c.StateManager, ""
}

// The reasons the reader reads nothing.
const (
	noManagerName = "NeoDesk doesn't know the name of the connection's manager yet and reads only that manager's alerts: test the connection."
	noAgentSync   = "An organization's connection reads alerts once its agent sync read the whole agent list of its group."
)

// readBlock says why the reader may not read now, "" when it may.
func (s *Service) readBlock(ctx context.Context, c *Connection) (string, error) {
	if manager, cluster := alertSource(c); manager == "" && cluster == "" {
		return noManagerName, nil
	}
	if c.Scope == ScopeOrganization {
		// A complete agent sync of the current generation: a change of the
		// API address or the group removes the sync's record
		st, err := s.SyncStateOf(ctx, c.ID, SyncAgents)
		if err != nil {
			return "", err
		}
		if st.LastOKMS == 0 {
			return noAgentSync, nil
		}
	}
	return "", nil
}

// alertPages is the reader's share of a connection's budget: a quarter
// of a minute's requests, spread over the polls of that minute, at least
// one request a poll.
func alertPages(c *Connection) int {
	perPoll := float64(max(c.Budget, 1)) / 4 * AlertPollEvery.Seconds() / 60
	return max(1, int(math.Ceil(perPoll)))
}

// alertPageSize is AlertPageSize; tests lower it.
var alertPageSize = AlertPageSize

// maxPendingAlerts is MaxPendingAlerts; tests lower it.
var maxPendingAlerts = MaxPendingAlerts

// PollAlertsNow runs one poll of a connection unless one runs already
// (ErrSyncRunning).
func (s *Service) PollAlertsNow(ctx context.Context, connID string) (*AlertPollResult, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	if !alertImportOn(c) {
		return nil, ErrAlertsOff
	}
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	if err := s.claimSyncFor(ctx, connID, SyncAlerts, token, alertPollClaim); err != nil {
		return nil, err
	}
	base := context.WithoutCancel(ctx)
	wazuhCtx, cancelWazuh := context.WithTimeout(base, alertPollDeadline-10*time.Second)
	defer cancelWazuh()
	var requests int64
	wazuhCtx = withRequestCounter(wazuhCtx, &requests)
	dbCtx, cancelDB := context.WithTimeout(base, alertPollDeadline)
	defer cancelDB()
	started := s.o.Now()
	run := &syncRun{connID: c.ID, gen: c.InventoryGen, token: token, kind: SyncAlerts, db: s.o.DB}
	res := s.pollAlerts(wazuhCtx, dbCtx, c, run, &requests)
	res.Requests = int(atomic.LoadInt64(&requests))
	res.DurationMS = s.o.Now().Sub(started).Milliseconds()
	final, cancelFinal := context.WithTimeout(base, 15*time.Second)
	defer cancelFinal()
	notes := []string{}
	switch {
	case res.Raising:
		notes = append(notes, "raising: the reader waits for the alert rules")
	case res.Behind:
		notes = append(notes, "behind: the poll used its share of the request budget")
	}
	s.storeSync(final, c, run, SyncAlerts, started, &SyncResult{Complete: res.CaughtUp && res.Stalled == "", Requests: res.Requests,
		DurationMS: res.DurationMS, Hidden: res.Hidden, Error: res.Error, Notes: notes})
	s.releaseSync(final, connID, SyncAlerts, token)
	s.metrics.alertPoll(c.ID, res)
	return res, nil
}

// pollAlerts is one poll: the cursor of the current feed (made afresh for
// a new one), the rows already waiting, the walks, and the rows they
// added.
func (s *Service) pollAlerts(wazuhCtx, dbCtx context.Context, c *Connection, run *syncRun, requests *int64) *AlertPollResult {
	res := &AlertPollResult{ConnectionID: c.ID}
	fail := func(err error) {
		if errors.Is(err, errSuperseded) {
			res.Error = errSuperseded.Error()
		} else if res.Error == "" {
			res.Error = err.Error()
		}
	}
	// A manager two connections may not share imports nothing: the same
	// alert would come into one device twice
	if refusal, err := s.sharedRefusal(dbCtx, c); c.ProvenMS > 0 && (err != nil || refusal != "") {
		if err == nil {
			err = errors.New(refusal)
		}
		fail(err)
		return res
	}
	st, feed, err := s.alertSettings(dbCtx, s.o.DB, c.ID)
	if err != nil {
		fail(err)
		return res
	}
	cur, err := loadCursor(dbCtx, s.o.DB, c.ID)
	if err != nil {
		fail(err)
		return res
	}
	now := s.o.Now()
	if cur == nil || cur.Feed != feed {
		if cur, err = s.startCursor(dbCtx, c, run, st, feed, now); err != nil {
			fail(err)
			return res
		}
	}
	// The default rule, made with the first import; retried with every
	// poll until it was made once
	if r := s.alertRaiser(); r != nil {
		if err := r.ImportSwitchedOn(dbCtx); err != nil {
			fail(errors.New("the default alert rule can't be made: " + err.Error()))
		}
	}
	// What waits is raised first, also when the search fails afterwards
	s.raiseInto(dbCtx, c, feed, res, fail)
	waiting, err := pendingAlerts(dbCtx, s.o.DB, c.ID)
	if err != nil {
		fail(err)
		return res
	}
	if waiting >= maxPendingAlerts {
		res.Raising = true
		return res
	}
	why, err := s.readBlock(dbCtx, c)
	if err != nil {
		fail(err)
		return res
	}
	if why != "" {
		res.NotReading = why
		return res
	}
	// Whether an alert is about this installation's own events is decided
	// as it is kept: without the installation's id nothing is read
	own, err := s.installationID(dbCtx)
	if err != nil || own == "" {
		fail(errors.New("NeoDesk can't read its installation ID, so it can't tell its own events from others' and reads no alerts"))
		return res
	}
	cl, err := s.clientFor(c)
	if err != nil {
		fail(err)
		return res
	}
	manager, cluster := alertSource(c)
	w := &alertWalk{s: s, c: c, run: run, cl: cl, own: own, res: res, cur: cur, feed: feed, now: now, reach: time.Duration(st.ReachMinutes) * time.Minute,
		limit: alertPages(c), requests: requests, size: cur.PageSize, manager: manager, cluster: cluster}
	share := w.limit
	secondFirst := (share == 1 && cur.Polls%2 == 1) || (share > 1 && cur.Polls%4 == 3)
	walkErr := func(err error) bool {
		var stall *stallError
		switch {
		case err == nil:
			return false
		case errors.As(err, &stall):
			res.Stalled = stall.reason
		case budgetShort(err):
			res.Behind = true
		default:
			fail(err)
		}
		return true
	}
	if secondFirst {
		w.limit = max(1, share/2)
		stopped := walkErr(w.sweep(wazuhCtx, dbCtx))
		w.limit = share
		if !stopped {
			walkErr(w.main(wazuhCtx, dbCtx))
		}
	} else if !walkErr(w.main(wazuhCtx, dbCtx)) && res.CaughtUp {
		walkErr(w.sweep(wazuhCtx, dbCtx))
	}
	if err := w.finish(dbCtx); err != nil {
		fail(err)
	}
	if res.New > 0 {
		s.raiseInto(dbCtx, c, feed, res, fail)
	}
	return res
}

// raiseInto hands the waiting rows to the rules and counts what happened
// in res.
func (s *Service) raiseInto(ctx context.Context, c *Connection, feed int64, res *AlertPollResult, fail func(error)) {
	handed, raised, unfit, err := s.raisePending(ctx, c, feed)
	res.Handed += handed
	res.Raised += raised
	res.Unfit += unfit
	if err != nil {
		fail(errors.New("the alert rules failed: " + err.Error()))
	}
}

// stallError is a feed the reader can't follow; the walk stops and the
// state says why.
type stallError struct{ reason string }

func (e *stallError) Error() string { return e.reason }

// budgetShort reports whether a request didn't go out because the
// connection's budget had no token in time: the poll is behind, not
// broken.
func budgetShort(err error) bool {
	var req *RequestError
	if errors.As(err, &req) && (req.Kind == KindRateLimited || (req.Kind == KindUnreachable && req.Status == 0 &&
		strings.Contains(req.Message, "request budget"))) {
		return true
	}
	return errors.Is(err, errPollShare)
}

// errPollShare ends a walk that used its share of the budget.
var errPollShare = errors.New("the poll used its share of the request budget")

// startCursor makes the cursor of a new feed from its settings: the
// first poll reads from StartMS, and the rows of earlier feeds that still
// wait are never raised.
func (s *Service) startCursor(ctx context.Context, c *Connection, run *syncRun, st AlertSettings, feed int64, now time.Time) (*cursor, error) {
	if st.StartMS == 0 {
		st.StartMS, st.LiveMS = now.UnixMilli(), now.UnixMilli()
	}
	cur := &cursor{Feed: feed, StartMS: st.StartMS, LiveMS: st.LiveMS, Pos: AlertPos{TimeMS: st.StartMS}, PageSize: alertPageSize}
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_cursors WHERE connection_id = ?`, c.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wazuh_cursors (connection_id, feed, start_ms, live_ms, pos_ms, page_size) VALUES (?, ?, ?, ?, ?, ?)`,
			c.ID, feed, cur.StartMS, cur.LiveMS, cur.Pos.TimeMS, cur.PageSize); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_alerts SET raise_state = ? WHERE connection_id = ? AND raise_state = ? AND feed <> ?`,
			RaiseNone, c.ID, RaisePending, feed)
		return err
	})
	return cur, err
}

// agentLink is what the connection's inventory says of an agent when an
// alert of it is kept.
type agentLink struct {
	known       bool
	row, device string
	org         string
}

// alertWalk is one poll's walks.
type alertWalk struct {
	s        *Service
	c        *Connection
	run      *syncRun
	cl       Client
	own      string
	res      *AlertPollResult
	cur      *cursor
	feed     int64
	now      time.Time
	reach    time.Duration
	limit    int
	requests *int64
	// manager or cluster: whose alerts are read (alertSource)
	manager, cluster string
	// size is the page size, halved for answers too large to read; shrunk
	// says it was this poll
	size   int
	shrunk bool
	added  int64
}

func (w *alertWalk) budgetLeft() bool { return int(atomic.LoadInt64(w.requests)) < w.limit }

// read asks for one page, halving the page for an answer too large to
// read, then reading less of each alert, then only its position: an
// alert too large to read whole is passed by its position, never read
// again and again. The page size it gets down to is kept for the next
// polls, and so is the shape when the share ends before the page was
// read, for the page after that position only. It answers the page and
// the size it was asked with.
func (w *alertWalk) read(ctx context.Context, q AlertQuery) (*AlertPage, int, error) {
	q.Manager, q.Cluster = w.manager, w.cluster
	key := shapeKey(q)
	shape := AlertFull
	if w.cur.ShapeAt == key {
		shape = w.cur.PageShape
	}
	for {
		if !w.budgetLeft() {
			if shape > AlertFull {
				w.cur.PageShape, w.cur.ShapeAt = shape, key
			}
			return nil, 0, errPollShare
		}
		size := w.size
		q.Size, q.Shape = size, shape
		p, err := w.cl.Alerts(ctx, q)
		var req *RequestError
		if err == nil {
			if w.cur.ShapeAt == key {
				w.cur.PageShape, w.cur.ShapeAt = AlertFull, ""
			}
			return p, size, nil
		}
		if !errors.As(err, &req) || req.Kind != KindTooLarge {
			return nil, 0, err
		}
		w.shrunk = true
		switch {
		case w.size > 1:
			w.size /= 2
		case shape < AlertKeyOnly:
			shape++
		default:
			return nil, 0, &stallError{"an alert of the indexer is too large to read even by its position"}
		}
	}
}

// shapeKey names the page a query reads: the position it starts after,
// or its start.
func shapeKey(q AlertQuery) string {
	if q.After != nil {
		return strconv.FormatInt(q.After.TimeMS, 10) + "|" + q.After.Manager + "|" + q.After.ID
	}
	return strconv.FormatInt(q.From.UnixMilli(), 10) + "||"
}

// sift sorts a page's hits: those in order after `after` and up to `to`
// are kept, hits that can't be read and hits ahead of now are counted,
// and a hit before `after` or out of order means the feed can't be
// followed. Equal positions are duplicates and pass.
func (w *alertWalk) sift(p *AlertPage, after *AlertPos, to time.Time, futureCounts bool) ([]AlertDoc, *stallError, int, int) {
	var keep []AlertDoc
	var unreadable, future int
	prev := after
	for i := range p.Alerts {
		d := p.Alerts[i]
		if d.BadSort {
			unreadable++
			continue
		}
		if d.Pos.TimeMS > to.UnixMilli() {
			if futureCounts && d.Pos.TimeMS > w.now.Add(AlertFutureSkew).UnixMilli() {
				future++
			}
			continue
		}
		if prev != nil && d.Pos.Less(*prev) {
			return nil, &stallError{"the indexer answered alerts out of order or before the position asked for"}, unreadable, future
		}
		keep = append(keep, d)
		prev = &p.Alerts[i].Pos
	}
	return keep, nil, unreadable, future
}

// main reads from the cursor up to now until a page is short (caught up)
// or the share is used.
func (w *alertWalk) main(wazuhCtx, dbCtx context.Context) error {
	for {
		after := w.cur.Pos
		q := AlertQuery{After: &after, From: time.UnixMilli(after.TimeMS), To: w.now, MinLevel: w.c.MinLevel}
		p, size, err := w.read(wazuhCtx, q)
		if err != nil {
			return err
		}
		keep, stall, unreadable, future := w.sift(p, &after, w.now, true)
		w.res.Unreadable += unreadable
		w.res.Future += future
		if stall != nil {
			return stall
		}
		caughtUp := len(p.Alerts) < size
		next := after
		if n := len(keep); n > 0 {
			next = keep[n-1].Pos
		}
		if !caughtUp && !after.Less(next) {
			// A full page that doesn't move the walk: the same page again,
			// or no hit at its end NeoDesk can position after
			return &stallError{"the indexer answered a full page that doesn't move forward"}
		}
		err = w.store(dbCtx, keep, false, int64(unreadable), int64(future), func(ctx context.Context, tx *store.Tx) error {
			caught := ""
			args := []any{next.TimeMS, next.Manager, next.ID}
			if caughtUp {
				caught = `, caught_up_ms = ?`
				args = append(args, w.now.UnixMilli())
			}
			return affected(tx.Exec(ctx, `UPDATE wazuh_cursors SET pos_ms = ?, pos_manager = ?, pos_id = ?, stalled_ms = 0, stalled_reason = ''`+caught+`
				WHERE connection_id = ? AND feed = ? AND pos_ms = ? AND pos_manager = ? AND pos_id = ?`,
				append(args, w.c.ID, w.feed, after.TimeMS, after.Manager, after.ID)...))
		})
		if err != nil {
			return err
		}
		w.cur.Pos = next
		if caughtUp {
			w.res.CaughtUp = true
			return nil
		}
	}
}

// sweep works on the sweep in progress, page by page while its share
// lasts, or starts the next one: a sweep started at S rereads from the
// start of the previous sweep minus the reach (the feed's start for the
// first) up to the main walk's position at S. Only a finished sweep makes
// room for the next, at most one every sweepEvery.
func (w *alertWalk) sweep(wazuhCtx, dbCtx context.Context) error {
	cur := w.cur
	if cur.SweepStartMS == 0 {
		if cur.LastSweepStartMS != 0 && w.now.UnixMilli()-cur.LastSweepStartMS < sweepEvery.Milliseconds() {
			return nil
		}
		from := cur.StartMS
		if cur.LastSweepStartMS != 0 {
			from = max(cur.StartMS, cur.LastSweepStartMS-w.reach.Milliseconds())
		}
		start, to := w.now.UnixMilli(), cur.Pos.TimeMS
		err := w.s.o.DB.InTx(dbCtx, func(tx *store.Tx) error {
			if err := w.run.guard(dbCtx, tx); err != nil {
				return err
			}
			return affected(tx.Exec(dbCtx, `UPDATE wazuh_cursors SET sweep_start_ms = ?, sweep_from_ms = ?, sweep_to_ms = ?, recheck_ms = 0,
				recheck_manager = '', recheck_id = '' WHERE connection_id = ? AND feed = ? AND sweep_start_ms = 0`, start, from, to, w.c.ID, w.feed))
		})
		if err != nil {
			if errors.Is(err, ErrChanged) {
				return errSuperseded
			}
			return err
		}
		cur.SweepStartMS, cur.SweepFromMS, cur.SweepToMS, cur.Recheck = start, from, to, AlertPos{}
	}
	from, to := time.UnixMilli(cur.SweepFromMS), time.UnixMilli(cur.SweepToMS)
	w.res.Rechecked = true
	for {
		was := cur.Recheck
		done := from.After(to)
		var keep []AlertDoc
		var next AlertPos
		var unreadable int
		if !done {
			if !w.budgetLeft() {
				return nil
			}
			var after *AlertPos
			if was.Manager != "" {
				after = &was
			}
			p, size, err := w.read(wazuhCtx, AlertQuery{After: after, From: from, To: to, MinLevel: w.c.MinLevel})
			if err != nil {
				return err
			}
			var stall *stallError
			keep, stall, unreadable, _ = w.sift(p, after, to, false)
			w.res.Unreadable += unreadable
			if stall != nil {
				return stall
			}
			done = len(p.Alerts) < size
			if !done {
				if len(keep) == 0 || (after != nil && !after.Less(keep[len(keep)-1].Pos)) {
					return &stallError{"the indexer answered a full page that doesn't move forward"}
				}
				next = keep[len(keep)-1].Pos
			}
		}
		started := cur.SweepStartMS
		err := w.store(dbCtx, keep, true, int64(unreadable), 0, func(ctx context.Context, tx *store.Tx) error {
			if done {
				// Finished: the next sweep reads from this one's start
				return affected(tx.Exec(ctx, `UPDATE wazuh_cursors SET last_sweep_start_ms = sweep_start_ms, sweep_start_ms = 0, sweeps = sweeps + 1,
					recheck_ms = 0, recheck_manager = '', recheck_id = '' WHERE connection_id = ? AND feed = ? AND sweep_start_ms = ?
					AND recheck_ms = ? AND recheck_manager = ? AND recheck_id = ?`, w.c.ID, w.feed, started, was.TimeMS, was.Manager, was.ID))
			}
			return affected(tx.Exec(ctx, `UPDATE wazuh_cursors SET recheck_ms = ?, recheck_manager = ?, recheck_id = ?
				WHERE connection_id = ? AND feed = ? AND sweep_start_ms = ? AND recheck_ms = ? AND recheck_manager = ? AND recheck_id = ?`,
				next.TimeMS, next.Manager, next.ID, w.c.ID, w.feed, started, was.TimeMS, was.Manager, was.ID))
		})
		if err != nil {
			return err
		}
		if done {
			cur.LastSweepStartMS, cur.SweepStartMS, cur.Recheck = started, 0, AlertPos{}
			cur.Sweeps++
			w.res.Swept = true
			return nil
		}
		cur.Recheck = next
	}
}

// finish counts the poll, keeps the page size the reader fell back to
// (larger again after goodPollsToGrow good polls) and the shape of a page
// it could not finish, the stall, and enforces the row cap.
func (w *alertWalk) finish(ctx context.Context) error {
	size, good := w.size, w.cur.GoodPolls+1
	switch {
	case w.shrunk:
		good = 0
	case good >= goodPollsToGrow && size < alertPageSize:
		size, good = min(alertPageSize, size*2), 0
	}
	stalled := ""
	if w.res.Stalled != "" {
		stalled = `, stalled_reason = ?, stalled_ms = CASE WHEN stalled_ms = 0 THEN ? ELSE stalled_ms END`
	}
	args := []any{size, w.cur.PageShape, w.cur.ShapeAt, good}
	if stalled != "" {
		args = append(args, clip(w.res.Stalled, 300), w.now.UnixMilli())
	}
	if _, err := w.s.o.DB.Exec(ctx, `UPDATE wazuh_cursors SET polls = polls + 1, page_size = ?, page_shape = ?, shape_at = ?, good_polls = ?`+stalled+`
		WHERE connection_id = ? AND feed = ?`, append(args, w.c.ID, w.feed)...); err != nil {
		return err
	}
	if w.added > 0 {
		return w.s.capAlerts(ctx, w.c.ID, w.now)
	}
	return nil
}

// store writes a page and moves its walk in one transaction, which holds
// only while the poll still holds its claim and the connection still has
// the feed and the indexer it read with the import on (moved checks the
// walk's own position).
func (w *alertWalk) store(ctx context.Context, docs []AlertDoc, late bool, unreadable, future int64, moved func(context.Context, *store.Tx) error) error {
	s, c := w.s, w.c
	var page AlertPollResult
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		page = AlertPollResult{}
		if err := w.run.guard(ctx, tx); err != nil {
			return err
		}
		if err := affected(tx.Exec(ctx, `UPDATE wazuh_connections SET sync_alerts = sync_alerts WHERE id = ? AND sync_alerts = 1
			AND enabled = 1 AND indexer_url = ? AND alert_feed = ?`, c.ID, c.IndexerURL, w.feed)); err != nil {
			return errSuperseded
		}
		if err := moved(ctx, tx); err != nil {
			if errors.Is(err, ErrChanged) {
				return errSuperseded
			}
			return err
		}
		for _, doc := range docs {
			if err := w.storeOne(ctx, tx, doc, late, &page); err != nil {
				return err
			}
		}
		for col, n := range map[string]int64{"imported_count": int64(page.New + page.Collapsed), "collapsed_count": int64(page.Collapsed),
			"neodesk_count": int64(page.NeoDesk), "unreadable_count": unreadable + int64(page.Unreadable), "foreign_count": int64(page.Foreign),
			"future_count": future, "late_count": int64(page.Late)} {
			if err := count(ctx, tx, c.ID, col, n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.res.New += page.New
	w.res.Collapsed += page.Collapsed
	w.res.Duplicates += page.Duplicates
	w.res.Late += page.Late
	w.res.NeoDesk += page.NeoDesk
	w.res.Unreadable += page.Unreadable
	w.res.Foreign += page.Foreign
	w.res.Hidden += page.Hidden
	w.added += int64(page.New)
	for _, sa := range page.server {
		s.serverAlert(ctx, sa)
	}
	return nil
}

// storeOne keeps one alert: nothing when its key is known in this feed
// (a sweep counts that it read it again), nothing but a count for an
// agent an organization's connection doesn't have, a storm's row counted
// up when it belongs to one, else a new row.
func (w *alertWalk) storeOne(ctx context.Context, tx *store.Tx, doc AlertDoc, late bool, page *AlertPollResult) error {
	c := w.c
	// The key first: an alert read again, also one that can't be kept,
	// changes nothing and counts once
	t := doc.Pos.TimeMS
	added, err := tx.Exec(ctx, `INSERT INTO wazuh_alert_keys (connection_id, feed, manager, alert_id, row_id, time_ms) VALUES (?, ?, ?, ?, 0, ?)
		ON CONFLICT DO NOTHING`, c.ID, w.feed, doc.Pos.Manager, doc.Pos.ID, t)
	if err != nil {
		return err
	}
	if n, _ := added.RowsAffected(); n == 0 {
		page.Duplicates++
		if late {
			_, err := tx.Exec(ctx, `UPDATE wazuh_alert_keys SET reread_count = reread_count + 1 WHERE connection_id = ? AND feed = ? AND manager = ?
				AND alert_id = ?`, c.ID, w.feed, doc.Pos.Manager, doc.Pos.ID)
			return err
		}
		return nil
	}
	a, ok := cleanAlert(doc, w.own)
	if !ok {
		page.Unreadable++
		return nil
	}
	link, err := w.link(ctx, tx, a.AgentID)
	if err != nil {
		return err
	}
	// An organization's connection: only its own agents' alerts
	if c.Scope == ScopeOrganization && !link.known {
		page.Foreign++
		return nil
	}
	page.Hidden += a.Hidden
	live := t >= w.cur.LiveMS
	var rowID int64
	if a.RuleID != "" && link.row != "" {
		err := tx.QueryRow(ctx, `SELECT id FROM wazuh_alerts WHERE connection_id = ? AND feed = ? AND rule_id = ? AND agent_row = ?
			AND device_id = ? AND live = ? AND last_ms >= ? AND first_ms <= ? AND first_ms >= ? AND last_ms <= ?
			ORDER BY last_ms DESC, id DESC LIMIT 1`,
			c.ID, w.feed, a.RuleID, link.row, link.device, boolInt(live), t-StormGap.Milliseconds(), t+StormGap.Milliseconds(),
			t-StormSpan.Milliseconds(), t+StormSpan.Milliseconds()).Scan(&rowID)
		if err != nil && !isNoRows(err) {
			return err
		}
	}
	if rowID != 0 {
		if _, err := tx.Exec(ctx, `UPDATE wazuh_alerts SET alert_count = alert_count + 1,
			first_ms = CASE WHEN first_ms > ? THEN ? ELSE first_ms END, last_ms = CASE WHEN last_ms < ? THEN ? ELSE last_ms END
			WHERE id = ?`, t, t, t, t, rowID); err != nil {
			return err
		}
		page.Collapsed++
	} else {
		org := link.org
		if c.Scope == ScopeOrganization {
			org = c.OrgID
		}
		// Raised: a live alert, never one about this installation's own
		// events (W67: they would loop through Wazuh)
		raise := RaiseNone
		if w.s.alertRaiser() != nil && live && !a.OwnEvent {
			raise = RaisePending
		}
		err = tx.QueryRow(ctx, `INSERT INTO wazuh_alerts (connection_id, feed, manager, alert_id, time_ms, first_ms, last_ms, alert_count,
			imported_ms, live, late, agent_id, agent_row, agent_name, device_id, org_id, org_scope, level, rule_id, description, rule_groups, mitre,
			data, about_neodesk, own_event, hidden_count, raise_state) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			RETURNING id`,
			c.ID, w.feed, a.Pos.Manager, a.Pos.ID, t, t, t, w.now.UnixMilli(), boolInt(live), boolInt(late), a.AgentID, link.row, a.AgentName,
			link.device, nullable(org), boolInt(c.Scope == ScopeOrganization), a.Level, a.RuleID, a.Description, store.JoinList(a.Groups), store.JoinList(a.MITRE), a.Data,
			boolInt(a.AboutNeoDesk), boolInt(a.OwnEvent), a.Hidden, raise).Scan(&rowID)
		if err != nil {
			return err
		}
		page.New++
		if late {
			page.Late++
		}
		if live && a.OwnEvent && ServerRules[a.RuleID] {
			page.server = append(page.server, ServerAlert{ConnectionID: c.ID, RowID: rowID, RuleID: a.RuleID,
				Description: a.Description, Data: json.RawMessage(a.Data), AgentID: a.AgentID, Location: a.Location})
		}
		if a.AboutNeoDesk {
			page.NeoDesk++
		}
	}
	_, err = tx.Exec(ctx, `UPDATE wazuh_alert_keys SET row_id = ? WHERE connection_id = ? AND feed = ? AND manager = ? AND alert_id = ?`,
		rowID, c.ID, w.feed, a.Pos.Manager, a.Pos.ID)
	return err
}

// link is what the connection's inventory says of an agent now, read in
// the page's transaction and never kept across pages: whether it has it
// (and not gone), the registration's row key, the device it is linked to,
// and the organization of a server-wide connection's row: the linked
// device's. On PostgreSQL the agent's row is locked: every device
// lifecycle statement changes it first, so a move, a new id or a delete
// waits for the page or is seen by it.
func (w *alertWalk) link(ctx context.Context, tx *store.Tx, agentID string) (agentLink, error) {
	var l agentLink
	if agentID != "" {
		var org *string
		err := tx.QueryRow(ctx, `SELECT row_key, device_id, org_id FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`+
			leftGroup(w.c)+tx.Pick(``, ` FOR SHARE`), w.c.ID, agentID).Scan(&l.row, &l.device, &org)
		switch {
		case err == nil:
			l.known = true
			if org != nil && l.device != "" {
				l.org = *org
			}
		case !isNoRows(err):
			return l, err
		}
	}
	if !l.known {
		// An agent the inventory doesn't have: a storm is still per agent
		l.row = "agent:" + agentID
	}
	return l, nil
}

// pendingAlerts counts the rows waiting for the rules.
func pendingAlerts(ctx context.Context, q store.Querier, connID string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_alerts WHERE connection_id = ? AND raise_state = ?`, connID, RaisePending).Scan(&n)
	return n, err
}

// maxRaiseAge is how old a row waiting for the rules may be: an older one
// (the server was down for a day) is marked expired and counted.
const maxRaiseAge = 24 * time.Hour

// raiseBatch is how many rows one hand-over takes.
const raiseBatch = 200

// raisePending hands the rows of the current feed waiting for the rules
// to the raiser, oldest first, until none wait or one batch fails. Just
// before, each row is checked against the device and the organization
// as they are now: a device no longer linked to the agent, or no longer
// in the organization of an organization's connection, makes the row
// unfit, and it isn't raised; on a server-wide connection the row takes
// the device's current organization.
func (s *Service) raisePending(ctx context.Context, c *Connection, feed int64) (handed, raised, unfit int, err error) {
	r := s.alertRaiser()
	if r == nil {
		return 0, 0, 0, nil
	}
	cutoff := s.o.Now().Add(-maxRaiseAge).UnixMilli()
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_alerts SET raise_state = ? WHERE connection_id = ? AND raise_state = ? AND imported_ms < ?`,
		RaiseExpired, c.ID, RaisePending, cutoff)
	if err != nil {
		return 0, 0, 0, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_ = count(ctx, s.o.DB, c.ID, "expired_count", n)
	}
	orgs := orgDevicesExist(ctx, s.o.DB)
	for round := 0; round < 20; round++ {
		rows, err := s.queryAlerts(ctx, `connection_id = ? AND feed = ? AND raise_state = ? ORDER BY id LIMIT ?`, c.ID, feed, RaisePending, raiseBatch)
		if err != nil || len(rows) == 0 {
			return handed, raised, unfit, err
		}
		var out []ImportedAlert
		var fit, bad []string
		for _, a := range rows {
			id := strconv.FormatInt(a.ID, 10)
			org, ok, err := s.fitsNow(ctx, c, a, orgs)
			if err != nil {
				return handed, raised, unfit, err
			}
			if !ok {
				bad = append(bad, id)
				continue
			}
			out = append(out, ImportedAlert{RowID: a.ID, Feed: a.Feed, ConnectionID: c.ID, ConnectionName: c.Name, ServerConnection: c.Scope == ScopeServer, Manager: a.Manager, AlertID: a.AlertID,
				TimeMS: a.TimeMS, AgentID: a.AgentID, AgentName: a.AgentName, DeviceID: a.DeviceID, DeviceName: s.deviceName(ctx, a.DeviceID), OrgID: org, Level: a.Level,
				RuleID: a.RuleID, Description: a.Description, Groups: a.Groups, MITRE: a.MITRE, AboutNeoDesk: a.AboutNeoDesk, Late: a.Late})
			fit = append(fit, id)
		}
		if len(bad) > 0 {
			if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_alerts SET raise_state = ? WHERE raise_state = ? AND id IN (`+strings.Join(bad, ",")+`)`,
				RaiseUnfit, RaisePending); err != nil {
				return handed, raised, unfit, err
			}
			unfit += len(bad)
			_ = count(ctx, s.o.DB, c.ID, "unfit_count", int64(len(bad)))
		}
		if len(out) == 0 {
			continue
		}
		n, held, err := r.RaiseWazuh(ctx, out)
		if err != nil {
			return handed, raised, unfit, err
		}
		for row, h := range held {
			if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_alerts SET held_rule = ?, held_after_ms = ?, raised_rule = ? WHERE id = ? AND raise_state = ?`,
				clip(h.RuleName, 200), max(h.AfterMS, 0), clip(h.RaisedBy, 200), row, RaisePending); err != nil {
				return handed, raised, unfit, err
			}
		}
		if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_alerts SET raise_state = ? WHERE raise_state = ? AND id IN (`+strings.Join(fit, ",")+`)`,
			RaiseDone, RaisePending); err != nil {
			return handed, raised, unfit, err
		}
		handed += len(out)
		raised += n
		_ = count(ctx, s.o.DB, c.ID, "raised_count", int64(n))
	}
	return handed, raised, unfit, nil
}

// deviceName is a device's name as the device list shows it, "" for none
// or a device that can't be read.
func (s *Service) deviceName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	var name string
	if err := s.o.DB.QueryRow(ctx, `SELECT COALESCE(NULLIF(display_name, ''), hostname, '') FROM peers WHERE id = ?`, id).Scan(&name); err != nil {
		return ""
	}
	return name
}

// fitsNow checks a row against now: its device is still linked to the
// agent through this connection, and on an organization's connection
// still in that organization. It answers the row's organization as it is
// now.
func (s *Service) fitsNow(ctx context.Context, c *Connection, a *AlertRow, orgs bool) (string, bool, error) {
	if a.DeviceID == "" {
		return a.OrgID, true, nil
	}
	var one int
	err := s.o.DB.QueryRow(ctx, `SELECT 1 FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND device_id = ? AND row_key = ? AND gone_ms = 0`+
		leftGroup(c), c.ID, a.AgentID, a.DeviceID, a.AgentRow).Scan(&one)
	if isNoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !orgs {
		return a.OrgID, c.Scope != ScopeOrganization, nil
	}
	// On an organization's connection: is the device in that organization
	// (a device of several is served by each of their connections, W98)
	if c.Scope == ScopeOrganization {
		var in int
		err = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM org_devices WHERE device_id = ? AND org_id = ?`, a.DeviceID, c.OrgID).Scan(&in)
		if err != nil {
			return "", false, err
		}
		return c.OrgID, in > 0, nil
	}
	// A connection of the server fits every device; the row keeps its
	// organization while the device is still in it
	devOrgs, err := s.OrgsOfDevice(ctx, a.DeviceID)
	if err != nil {
		return "", false, err
	}
	// (a device moved elsewhere no longer fits the row of its old one)
	if a.OrgID != "" && !slices.Contains(devOrgs, a.OrgID) {
		return "", false, nil
	}
	org := a.OrgID
	if org == "" && len(devOrgs) > 0 {
		org = devOrgs[0]
	}
	return org, true, nil
}

// AlertDeviceNow reads the device of an imported alert's row as it is
// now, for a ticket opened later: the row follows its device's lifecycle
// (gone with a deleted device, the new id after a change), and its agent
// must still be linked to that device with the same registration, on an
// organization's connection within that organization. ok is false when
// the row or the link is gone or no longer fits.
func (s *Service) AlertDeviceNow(ctx context.Context, rowID int64) (deviceID, orgID string, ok bool, err error) {
	rows, err := s.queryAlerts(ctx, `id = ?`, rowID)
	if err != nil || len(rows) == 0 {
		return "", "", false, err
	}
	a := rows[0]
	if a.DeviceID == "" {
		return "", "", false, nil
	}
	c, err := loadConnection(ctx, s.o.DB, a.ConnectionID)
	if errors.Is(err, ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	org, fits, err := s.fitsNow(ctx, c, a, orgDevicesExist(ctx, s.o.DB))
	if err != nil || !fits {
		return "", "", false, err
	}
	return a.DeviceID, org, true, nil
}

func (s *Service) queryAlerts(ctx context.Context, where string, args ...any) ([]*AlertRow, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+alertColumns+` FROM wazuh_alerts WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*AlertRow
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- the job

// RunAlertImport polls each connection whose import is on, every
// AlertPollEvery, on the instance that holds the lease wazuh-sync, at
// most four at a time, until ctx ends.
func (s *Service) RunAlertImport(ctx context.Context) {
	t := time.NewTicker(AlertPollEvery / 3)
	defer t.Stop()
	var running sync.Map
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		if s.o.SyncLease == nil || s.o.SyncLease() {
			for _, id := range s.alertsDue(ctx) {
				if _, busy := running.LoadOrStore(id, true); busy {
					continue
				}
				select {
				case sem <- struct{}{}:
				default:
					running.Delete(id)
					continue
				}
				wg.Add(1)
				go func(id string) {
					defer func() { <-sem; running.Delete(id); wg.Done() }()
					_, _ = s.PollAlertsNow(ctx, id)
				}(id)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// alertsDue lists the connections whose import is on and whose last poll
// is AlertPollEvery or longer ago.
func (s *Service) alertsDue(ctx context.Context) []string {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil
	}
	now := s.o.Now().UnixMilli()
	var out []string
	for _, c := range conns {
		if !alertImportOn(c) {
			continue
		}
		st, err := s.SyncStateOf(ctx, c.ID, SyncAlerts)
		if err != nil || now-st.LastRunMS < AlertPollEvery.Milliseconds() {
			continue
		}
		out = append(out, c.ID)
	}
	return out
}

type alertLag struct {
	connection string
	// seconds is the main walk's lag, reread the sweep's (rereadLag)
	seconds, reread float64
}

// alertLags reads the lag of every connection whose import is on.
func (s *Service) alertLags(ctx context.Context) []alertLag {
	rows, err := s.o.DB.Query(ctx, `SELECT c.id, k.caught_up_ms, k.start_ms, k.sweep_start_ms FROM wazuh_connections c JOIN wazuh_cursors k ON k.connection_id = c.id
		AND k.feed = c.alert_feed WHERE c.enabled = 1 AND c.sync_alerts = 1`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	now := s.o.Now().UnixMilli()
	var out []alertLag
	for rows.Next() {
		var id string
		var caught, started, sweep int64
		if rows.Scan(&id, &caught, &started, &sweep) != nil {
			return out
		}
		out = append(out, alertLag{id, lagSeconds(now, caught, started), rereadLag(now, &cursor{SweepStartMS: sweep})})
	}
	return out
}

func lagSeconds(now, caughtUp, started int64) float64 {
	since := caughtUp
	if since == 0 {
		since = started
	}
	return float64(max(0, now-since)) / 1000
}
