package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/wait"
)

const (
	loopbackInterval    = time.Hour
	loopbackClaim       = 2 * time.Minute
	loopbackWorkers     = 4
	loopbackClockWindow = 5 * time.Minute
	heartbeatMaxAge     = 2 * time.Minute
)

type LoopbackResult struct {
	CheckedAt           httpx.MilliTime `json:"checked_at"`
	State               string          `json:"state"`
	Stage               string          `json:"stage"`
	Message             string          `json:"message"`
	Delay               float64         `json:"delay_seconds"`
	RecentNeoDeskAlerts *bool           `json:"recent_neodesk_alerts"`
	// AgentID and Location are those of the heartbeat's alert: how this
	// installation's events reach the manager (OwnTransport)
	AgentID  string `json:"agent_id,omitempty"`
	Location string `json:"location,omitempty"`
}

type loopbackTiming struct {
	delivery, search, poll time.Duration
}

var defaultLoopbackTiming = loopbackTiming{delivery: 15 * time.Second, search: 40 * time.Second, poll: 2 * time.Second}

func pendingCheck(now time.Time, stage, message string) LoopbackResult {
	return LoopbackResult{CheckedAt: httpx.MilliTime(now.UnixMilli()), State: "pending", Stage: stage, Message: message}
}

// StartEventTest schedules a check for the cluster's loopback worker.
// Repeated requests return the pending check already stored for the target.
func (s *Service) StartEventTest(ctx context.Context, id string) (LoopbackResult, error) {
	c, err := s.Connection(ctx, id)
	if err != nil {
		return LoopbackResult{}, err
	}
	pending := pendingCheck(s.o.Now(), "queued", "NeoDesk queued the delivery check.")
	raw, _ := json.Marshal(pending)
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET event_loopback = ?,
		event_loopback_at_ms = ?, event_loopback_pending = 1, event_loopback_claim_ms = 0
		WHERE id = ? AND revision = ? AND event_loopback_pending = 0`, string(raw), pending.CheckedAt, id, c.Revision)
	if err != nil {
		return LoopbackResult{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return pending, err
	}
	last, err := loadLoopback(ctx, s.o.DB, id)
	if err != nil {
		return LoopbackResult{}, err
	}
	if last != nil {
		return *last, nil
	}
	return LoopbackResult{}, ErrChanged
}

func (s *Service) testEvents(ctx context.Context, queue *integrations.Service, id string, timing loopbackTiming) (LoopbackResult, error) {
	c, err := s.Connection(ctx, id)
	if err != nil {
		return LoopbackResult{}, err
	}
	st, err := s.eventSettings(ctx, id)
	if err != nil {
		return LoopbackResult{}, err
	}
	start := s.o.Now()
	pending := pendingCheck(start, "delivery", "NeoDesk is checking event delivery.")
	raw, _ := json.Marshal(pending)
	dbClock := dbNow(s.o.DB)
	var claim int64
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(ctx, `UPDATE wazuh_connections SET event_loopback = ?, event_loopback_at_ms = ?,
		event_loopback_pending = 1, event_loopback_claim_ms = `+dbClock+` + ?
		WHERE id = ? AND revision = ? AND event_loopback_claim_ms <= `+dbClock+`
		AND (event_loopback_pending = 1 OR (event_enabled = 1 AND enabled = 1
			AND COALESCE(NULLIF(event_loopback_at_ms, 0), updated_ms) <= ?))
		RETURNING event_loopback_claim_ms`, string(raw), pending.CheckedAt, loopbackClaim.Milliseconds(),
			id, c.Revision, start.Add(-loopbackInterval).UnixMilli()).Scan(&claim)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return LoopbackResult{}, ErrChanged
	}
	if err != nil {
		return LoopbackResult{}, err
	}
	result := s.loopback(ctx, queue, c, st, start, timing)
	if ctx.Err() != nil {
		return LoopbackResult{}, ctx.Err()
	}
	result.CheckedAt = pending.CheckedAt
	raw, _ = json.Marshal(result)
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = affected(s.o.DB.Exec(writeCtx, `UPDATE wazuh_connections SET event_loopback = ?, event_loopback_pending = 0, event_loopback_claim_ms = 0
		WHERE id = ? AND revision = ? AND event_loopback_claim_ms = ?`, string(raw), id, c.Revision, claim))
	return result, err
}

func (s *Service) loopback(ctx context.Context, queue *integrations.Service, c *Connection, st EventSettings, start time.Time, timing loopbackTiming) LoopbackResult {
	unsent := LoopbackResult{State: "not_sent", Stage: "delivery"}
	target := s.eventView(ctx, c, st)
	switch target.State {
	case "disabled":
		unsent.Message = "The event target or its connection is switched off."
		return unsent
	case "unsupported", "unavailable":
		unsent.Message = target.Reason
		return unsent
	}
	if c.IndexerURL == "" || c.IndexerUser == "" || c.IndexerPasswordSealed == "" {
		return LoopbackResult{State: "not_checked", Stage: "indexer_login",
			Message: "Add an indexer address and a reader login to check for heartbeats."}
	}
	nonce, err := newToken()
	if err != nil {
		unsent.Message = "NeoDesk could not create a heartbeat ID."
		return unsent
	}
	delivery, err := queue.QueueHeartbeat(ctx, EventSinkName, c.ID, c.OrgID, nonce)
	if err != nil {
		unsent.Message = "NeoDesk could not queue the heartbeat."
		return unsent
	}
	sendCtx, stopSend := context.WithTimeout(ctx, timing.delivery)
	eventTime, err := waitForHeartbeatDelivery(sendCtx, queue, delivery, timing.poll)
	stopSend()
	if err != nil {
		unsent.Message = err.Error()
		return unsent
	}
	indexerFailed := LoopbackResult{State: "indexer_unreadable", Stage: "indexer"}
	client, err := s.Client(c)
	if err != nil {
		indexerFailed.Message = "The heartbeat was sent. NeoDesk could not open the indexer connection."
		return indexerFailed
	}
	readCtx, stopRead := context.WithTimeout(ctx, timing.search)
	defer stopRead()
	from, to := eventTime.Add(-loopbackClockWindow), eventTime.Add(loopbackClockWindow)
	searched := false
	for {
		hit, err := client.FindEvent(readCtx, nonce, from, to)
		if err != nil {
			// A completed search with no hits still tells us something if
			// our wait ends before a later request can complete.
			if searched && errors.Is(err, context.DeadlineExceeded) {
				break
			}
			indexerFailed.Message = "The heartbeat was sent, but the indexer search did not complete successfully."
			return indexerFailed
		}
		if hit.Found {
			return LoopbackResult{State: "found", Stage: "complete", Message: "The heartbeat arrived in Wazuh.",
				Delay: max(0, s.o.Now().Sub(start).Seconds()), AgentID: hit.AgentID, Location: hit.Location}
		}
		searched = true
		if wait.Sleep(readCtx, timing.poll) != nil {
			break
		}
	}
	missing := LoopbackResult{State: "not_found", Stage: "pipeline"}
	switch st.Mode {
	case ModeFile:
		missing.Message = "NeoDesk synced the heartbeat to the file. Check whether the Wazuh agent reads that path and the manager loaded the decoder and rules."
	case ModeAPI:
		missing.Message = "Wazuh's API accepted the heartbeat. Check whether the manager loaded the NeoDesk rules and sends alerts to the indexer."
	case ModeSyslog:
		missing.Message = "NeoDesk wrote the heartbeat to the syslog socket. Check whether the manager accepts that input and loaded the decoder and rules."
	}
	missing.Message += " A manager alert threshold above level 3 (log_alert_level) or clock skew over five minutes can also leave the heartbeat missing."
	// The probe provides a clue without claiming that the other alerts
	// used the same target or transport.
	probeCtx, cancelProbe := context.WithTimeout(ctx, 3*time.Second)
	defer cancelProbe()
	now := s.o.Now()
	if hit, err := client.FindEvent(probeCtx, "", now.Add(-time.Hour), now.Add(30*time.Second)); err == nil {
		recent := hit.Found
		missing.RecentNeoDeskAlerts = &recent
		if recent {
			missing.Message += " The indexer has other recent NeoDesk alerts."
		} else {
			missing.Message += " The indexer has no NeoDesk alerts from the last hour."
		}
	}
	return missing
}

func waitForHeartbeatDelivery(ctx context.Context, queue *integrations.Service, id string, poll time.Duration) (time.Time, error) {
	for {
		d, event, err := queue.Delivery(ctx, id)
		if err != nil && ctx.Err() == nil {
			return time.Time{}, errors.New("NeoDesk could not read the heartbeat delivery.")
		}
		if d != nil {
			switch {
			case d.Status == integrations.StatusSucceeded:
				return event.OccurredAt.Time, nil
			case d.LastError != "":
				return time.Time{}, errors.New(d.LastError)
			case d.Status != integrations.StatusPending:
				return time.Time{}, errors.New("The heartbeat delivery ended before it was sent.")
			}
		}
		if wait.Sleep(ctx, poll) != nil {
			return time.Time{}, errors.New("The heartbeat did not reach the front of the event queue before the check timed out.")
		}
	}
}

func loadLoopback(ctx context.Context, q store.Querier, id string) (*LoopbackResult, error) {
	var raw string
	if err := q.QueryRow(ctx, `SELECT event_loopback FROM wazuh_connections WHERE id = ?`, id).Scan(&raw); err != nil {
		return nil, err
	}
	return parseLoopback(raw)
}

func parseLoopback(raw string) (*LoopbackResult, error) {
	if raw == "" {
		return nil, nil
	}
	var last LoopbackResult
	if err := json.Unmarshal([]byte(raw), &last); err != nil {
		return nil, err
	}
	return &last, nil
}

func (s *Service) dueLoopbacks(ctx context.Context) ([]string, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT id FROM wazuh_connections
		WHERE event_loopback_claim_ms <= `+dbNow(s.o.DB)+`
		AND (event_loopback_pending = 1 OR (event_enabled = 1 AND enabled = 1
			AND COALESCE(NULLIF(event_loopback_at_ms, 0), updated_ms) <= ?))
		ORDER BY event_loopback_pending DESC, event_loopback_at_ms, id LIMIT ?`,
		s.o.Now().Add(-loopbackInterval).UnixMilli(), loopbackWorkers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RunEventLoopback picks up manual requests and hourly checks under the
// cluster lease. A bounded group checks several connections concurrently.
func (s *Service) RunEventLoopback(ctx context.Context, queue *integrations.Service, held func() bool) {
	for ctx.Err() == nil {
		if held == nil || held() {
			if ids, err := s.dueLoopbacks(ctx); err == nil {
				var checks sync.WaitGroup
				for _, id := range ids {
					if ctx.Err() != nil || (held != nil && !held()) {
						break
					}
					checks.Go(func() {
						_, _ = s.testEvents(ctx, queue, id, defaultLoopbackTiming)
					})
				}
				checks.Wait()
			}
		}
		if wait.Sleep(ctx, time.Second) != nil {
			return
		}
	}
}

func heartbeatExpired(now time.Time, ev integrations.Event) bool {
	return ev.Type == integrations.IntegrationHeartbeat && now.Sub(ev.OccurredAt.Time) > heartbeatMaxAge
}
