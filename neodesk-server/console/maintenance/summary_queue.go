package maintenance

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A summary goes to each of its destinations by itself: the rule's mail
// recipients, and for quiet hours its channels (the empty destination). One
// that fails is tried again, first after firstRetry, then after half the
// time since the summary was made, at most lastRetry apart, and given up
// after giveUpAfter. The others don't get theirs a second time.
//
// The alerts' marks are the summary's text until every destination has it.
// A queued claim starts with queuedClaim, so freeClaims leaves it alone.
const (
	queuedClaim = "queued-"
	firstRetry  = 5 * time.Minute
	lastRetry   = 6 * time.Hour
	giveUpAfter = 3 * 24 * time.Hour
)

// queueSummary puts a claimed summary into the queue for its destinations.
// Without any it is done.
func (s *Service) queueSummary(ctx context.Context, claim string, sum *Summary) error {
	destinations := map[string]bool{}
	if len(sum.Items) > 0 {
		if s.o.Summary != nil && !sum.Collected {
			destinations[""] = true
		}
		if s.o.SummaryMail != nil {
			for addr := range recipientsOf(sum) {
				destinations[addr] = true
			}
		}
	}
	if len(destinations) == 0 {
		_, err := s.o.DB.Exec(ctx, `UPDATE maintenance_alert_marks SET summarized_ms = ? WHERE summary_claim = ?`, s.o.Now().UnixMilli(), claim)
		return err
	}
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `UPDATE maintenance_alert_marks SET summary_claim = ? WHERE summary_claim = ?`, queuedClaim+claim, claim)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // another instance freed the claim
		}
		for addr := range destinations {
			if _, err := tx.Exec(ctx, `INSERT INTO maintenance_summary_queue (claim, rule_id, destination, next_ms) VALUES (?, ?, ?, 0)`,
				queuedClaim+claim, sum.RuleID, addr); err != nil {
				return err
			}
		}
		return nil
	})
}

// recipientsOf are the mail addresses of the summary's rule.
func recipientsOf(sum *Summary) map[string]bool {
	out := map[string]bool{}
	for _, addr := range strings.Split(sum.NotifyEmails, ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			out[addr] = true
		}
	}
	return out
}

// queued is a summary in the queue with the destinations that are due.
type queued struct {
	claim        string
	rule         int64
	destinations []string
}

func (s *Service) dueSummaries(ctx context.Context, now time.Time) ([]*queued, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT claim, rule_id, destination FROM maintenance_summary_queue WHERE next_ms <= ? ORDER BY claim, destination`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*queued
	for rows.Next() {
		var claim, destination string
		var rule int64
		if err := rows.Scan(&claim, &rule, &destination); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].claim != claim {
			out = append(out, &queued{claim: claim, rule: rule})
		}
		q := out[len(out)-1]
		q.destinations = append(q.destinations, destination)
	}
	return out, rows.Err()
}

// deliverSummaries sends the queued summaries that are due.
func (s *Service) deliverSummaries(ctx context.Context, now time.Time) error {
	due, err := s.dueSummaries(ctx, now)
	if err != nil {
		return err
	}
	for _, q := range due {
		if err := s.deliverSummary(ctx, q, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) deliverSummary(ctx context.Context, q *queued, now time.Time) error {
	sum, err := s.summaryOf(ctx, q.rule, q.claim)
	if err != nil {
		s.logError("Alerts of a queued summary not read:", err)
		return nil
	}
	age := now.Sub(claimedAt(q.claim))
	next := now.Add(min(max(firstRetry, age/2), lastRetry)).UnixMilli()
	// Of two instances that sweep at once one moves the time on and sends
	res, err := s.o.DB.Exec(ctx, `UPDATE maintenance_summary_queue SET next_ms = ? WHERE claim = ? AND next_ms <= ?`, next, q.claim, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	recipients := recipientsOf(sum)
	for _, destination := range q.destinations {
		var failed error
		switch {
		case len(sum.Items) == 0:
			// the alerts are gone by now
		case destination == "":
			if s.o.Summary != nil {
				failed = s.o.Summary(ctx, sum)
			}
		case recipients[destination] && s.o.SummaryMail != nil:
			failed = s.o.SummaryMail(ctx, sum, destination)
		}
		if failed != nil {
			s.logError("Summary of alert rule "+strconv.FormatInt(q.rule, 10)+" not delivered:", failed)
			if age < giveUpAfter {
				continue
			}
		}
		if err := s.settle(ctx, q.claim, destination, now); err != nil {
			return err
		}
	}
	return nil
}

// settle takes a destination out of the queue, and the summary's marks are
// done with the last one.
func (s *Service) settle(ctx context.Context, claim, destination string, now time.Time) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM maintenance_summary_queue WHERE claim = ? AND destination = ?`, claim, destination); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE maintenance_alert_marks SET summarized_ms = ? WHERE summary_claim = ?
			AND NOT EXISTS (SELECT 1 FROM maintenance_summary_queue WHERE claim = ?)`, now.UnixMilli(), claim, claim)
		return err
	})
}

// claimedAt is when a claim was made (claimMarks), long ago for one that
// doesn't say.
func claimedAt(claim string) time.Time {
	at, _, _ := strings.Cut(strings.TrimPrefix(claim, queuedClaim), "-")
	ms, _ := strconv.ParseInt(at, 10, 64)
	return time.UnixMilli(ms)
}
