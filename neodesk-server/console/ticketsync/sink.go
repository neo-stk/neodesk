package ticketsync

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// SinkName is the sink name registered with console/integrations.
const SinkName = "ticketsync"

// Origin returns the event origin string for writes made by connID.
func Origin(connID string) string { return "sync:" + connID }

// SyncOrigin extracts the connection ID from an event origin if it came
// from ticket sync.
func SyncOrigin(origin string) (string, bool) {
	return strings.CutPrefix(origin, "sync:")
}

// Sink returns the integrations.Sink that pushes NeoDesk ticket events to
// enabled ticket sync connections.
func (s *Service) Sink() integrations.Sink { return &sink{s: s} }

type sink struct{ s *Service }

func (k *sink) Name() string { return SinkName }

func (k *sink) Gone(ctx context.Context, targetID, reason string) {
	k.s.switchOff(context.WithoutCancel(ctx), targetID, reason)
}

func eventTicketID(ev integrations.Event) int64 {
	switch v := ev.Data["id"].(type) {
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	case float64:
		return int64(v)
	}
	return 0
}

func eventString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func eventChanged(ev integrations.Event) []string {
	raw, ok := ev.Data["changed"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (k *sink) Targets(ctx context.Context, ev integrations.Event) ([]string, error) {
	switch ev.Type {
	case integrations.TicketCreated, integrations.TicketChanged, integrations.TicketCommented, integrations.TicketClosed:
	default:
		return nil, nil
	}
	origin := eventString(ev.Data, "origin")
	originConn, fromSync := SyncOrigin(origin)
	changed := eventChanged(ev)

	if ev.Type == integrations.TicketChanged && len(changed) == 1 && changed[0] == "comments" {
		// Comment edits/deletions are not pushed: external articles are immutable.
		return nil, nil
	}

	conns, err := listConnections(ctx, k.s.o.DB)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range conns {
		if !c.Enabled {
			continue
		}
		// Layer 1 loop guard: never echo an event back to the connection that caused it.
		if fromSync && originConn == c.ID {
			continue
		}
		if k.s.o.Queue != nil {
			fits, err := k.s.o.Queue.InScope(ctx, c.ScopeType, c.ScopeID, ev)
			if err != nil {
				return nil, err // the event is handed out again
			}
			if !fits {
				continue
			}
		}
		if ev.Type == integrations.TicketCommented {
			cm, _ := ev.Data["comment"].(map[string]any)
			if cm == nil {
				continue
			}
			if internal, _ := cm["internal"].(bool); internal && c.Mapping.InternalNotes == InternalOff {
				continue
			}
		}
		if ev.Type == integrations.TicketChanged && containsString(changed, "attachments") && len(changed) == 1 {
			if !settingBool(c.Settings, "sync_attachments", true) {
				continue
			}
		}
		out = append(out, c.ID)
	}
	return out, nil
}

func (k *sink) Deliver(ctx context.Context, d *integrations.Delivery, ev integrations.Event) integrations.Attempt {
	start := time.Now()
	s := k.s
	failAttempt := func(status int, errMsg, excerpt string, final, disable bool, retryAfter time.Duration) integrations.Attempt {
		reason := ""
		if disable {
			reason = "gone"
		}
		s.noteOutcome(ctx, d.TargetID, false, errMsg, reason)
		return integrations.Attempt{
			Status:     status,
			Err:        clip(errMsg, 500),
			Excerpt:    clip(excerpt, integrations.ExcerptBytes),
			Final:      final,
			Disable:    disable,
			RetryAfter: retryAfter,
			Duration:   time.Since(start),
		}
	}

	c, err := loadConnection(ctx, s.o.DB, d.TargetID)
	if errors.Is(err, ErrNotFound) {
		return integrations.Attempt{Err: "the connection is gone", Final: true, Duration: time.Since(start)}
	}
	if err != nil {
		return failAttempt(0, "could not read connection", "", false, false, 0)
	}
	if !c.Enabled {
		return integrations.Attempt{OK: true, Skipped: true, Excerpt: "connection disabled", Duration: time.Since(start)}
	}
	conn := ConnectorFor(c.Kind)
	if conn == nil {
		return failAttempt(0, "unknown connector: "+c.Kind, "", true, false, 0)
	}
	cc, err := s.clientContext(c)
	if err != nil {
		return failAttempt(0, "could not read stored credentials", "", true, false, 0)
	}
	ticketID := eventTicketID(ev)
	if ticketID <= 0 {
		return integrations.Attempt{OK: true, Skipped: true, Excerpt: "missing ticket id", Duration: time.Since(start)}
	}

	unlock := s.lockKey("ticket:" + c.ID + ":" + strconv.FormatInt(ticketID, 10))
	defer unlock()

	action, remoteID, excerpt, err := s.pushEvent(ctx, conn, cc, ticketID, ev)
	if err != nil {
		var retryErr *ErrRetryable
		var permErr *ErrPermanent
		switch {
		case errors.As(err, &permErr):
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, action, ticketID, remoteID, OutcomeFailed, permErr.Message)
			return failAttempt(permErr.Status, permErr.Message, permErr.Excerpt, true, permErr.Disable, 0)
		case errors.As(err, &retryErr):
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, action, ticketID, remoteID, OutcomeFailed, retryErr.Message)
			return failAttempt(retryErr.Status, retryErr.Message, retryErr.Excerpt, false, false, retryErr.RetryAfter)
		default:
			s.recordLog(ctx, c.ID, DirOut, SourceEvent, action, ticketID, remoteID, OutcomeFailed, err.Error())
			return failAttempt(0, err.Error(), "", false, false, 0)
		}
	}
	s.noteOutcome(ctx, c.ID, true, "", "")
	if excerpt == "skipped" {
		return integrations.Attempt{OK: true, Skipped: true, Excerpt: "no changes to push", Duration: time.Since(start)}
	}
	return integrations.Attempt{OK: true, Status: 200, Excerpt: clip(excerpt, integrations.ExcerptBytes), Duration: time.Since(start)}
}
