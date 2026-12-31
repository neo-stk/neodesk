package ticketsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// ticketsync_pending holds what is under way or has to be done again.
//
// An external system that doesn't answer may have done its work all the same,
// and the server can stop between a request and noting its answer. So before
// something is sent, its text is noted here. An attempt that finds such a note
// looks at the external ticket first and takes over the article that is there.
//
// The note also tells the other instances of a cluster: when the webhook of an
// article reaches one of them before the instance that wrote it has the
// article's ID, the text says that it is NeoDesk's own. Whoever reads both reads
// the notes first and the ledger second, because the sender writes the ledger
// first and drops the note second.

// The kinds of ticketsync_pending, and what ref is.
const (
	// pendingFetch is a remote ticket that has to be read again
	pendingFetch = "fetch"
	// pendingTicket, pendingComment and pendingFile are a ticket, a comment and
	// a file on their way out, hash is the text of the article they become.
	// created_ms is when the attempt began, 0 when it ended without a clear
	// answer
	pendingTicket  = "ticket"
	pendingComment = "comment"
	pendingFile    = "file"
)

// sendingFor is how long an attempt counts as under way: longer than the
// requests of one take. After that the server that made it is gone.
const sendingFor = 3 * time.Minute

// textHash names the text of an article. White space doesn't count: the other
// side may keep it differently.
func textHash(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(text), " ")))
	return hex.EncodeToString(sum[:])
}

// begin notes that something is about to be sent. maybeSent says that an
// earlier attempt has no clear answer, so it may be there already. While
// another attempt is under way it is an error to try again later.
func begin(ctx context.Context, q store.Querier, connID, kind string, id, ticketID int64, text string, now time.Time) (maybeSent bool, err error) {
	ref := strconv.FormatInt(id, 10)
	res, err := q.Exec(ctx, `INSERT INTO ticketsync_pending (connection_id, kind, ref, ticket_id, hash, tries, created_ms) VALUES (?, ?, ?, ?, ?, 1, ?) ON CONFLICT DO NOTHING`,
		connID, kind, ref, ticketID, textHash(text), now.UnixMilli())
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return false, err
	}
	// Only one of several takes an attempt over
	res, err = q.Exec(ctx, `UPDATE ticketsync_pending SET tries = tries + 1, created_ms = ?, hash = ? WHERE connection_id = ? AND kind = ? AND ref = ? AND created_ms < ?`,
		now.UnixMilli(), textHash(text), connID, kind, ref, now.Add(-sendingFor).UnixMilli())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, &ErrRetryable{Message: "this is being sent already", RetryAfter: time.Minute}
	}
	return true, nil
}

// end drops the note of an attempt that went through, or was refused. Without a
// clear answer the note stays, and the next attempt looks first.
func end(ctx context.Context, q store.Querier, connID, kind string, id int64, err error) {
	ctx = context.WithoutCancel(ctx)
	ref := strconv.FormatInt(id, 10)
	var refused *ErrPermanent
	var later *ErrRetryable
	if err == nil || errors.As(err, &refused) || errors.As(err, &later) && later.Status == http.StatusTooManyRequests {
		_ = dropPending(ctx, q, connID, kind, ref)
		return
	}
	_, _ = q.Exec(ctx, `UPDATE ticketsync_pending SET created_ms = 0 WHERE connection_id = ? AND kind = ? AND ref = ?`, connID, kind, ref)
}

// sending are the texts on their way out to a ticket, with what each of them
// is.
func sending(ctx context.Context, q store.Querier, connID string, ticketID int64) (map[string]sent, error) {
	rows, err := q.Query(ctx, `SELECT kind, ref, hash FROM ticketsync_pending WHERE connection_id = ? AND ticket_id = ? AND kind IN ('comment', 'file')`, connID, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]sent{}
	for rows.Next() {
		var kind, ref, hash string
		if err := rows.Scan(&kind, &ref, &hash); err != nil {
			return nil, err
		}
		id, _ := strconv.ParseInt(ref, 10, 64)
		out[hash] = sent{kind: kind, id: id}
	}
	return out, rows.Err()
}

type sent struct {
	kind string
	id   int64
}

// fetchLater notes a remote ticket that has to be read again, and reports
// how often it was tried and whether that is still worth it.
func fetchLater(ctx context.Context, q store.Querier, connID, remoteID string, nowMS int64) (tries int, again bool, err error) {
	if _, err := q.Exec(ctx, `INSERT INTO ticketsync_pending (connection_id, kind, ref, created_ms) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		connID, pendingFetch, remoteID, nowMS); err != nil {
		return 0, true, err
	}
	if _, err := q.Exec(ctx, `UPDATE ticketsync_pending SET tries = tries + 1 WHERE connection_id = ? AND kind = ? AND ref = ?`, connID, pendingFetch, remoteID); err != nil {
		return 0, true, err
	}
	var since int64
	if err := q.QueryRow(ctx, `SELECT tries, created_ms FROM ticketsync_pending WHERE connection_id = ? AND kind = ? AND ref = ?`, connID, pendingFetch, remoteID).Scan(&tries, &since); err != nil {
		return 0, true, err
	}
	return tries, tries < maxFetchTries || nowMS-since < minFetchTime.Milliseconds(), nil
}

// fetchWaiting notes a remote ticket that waits for room (PerHour). That is no
// failed try.
func fetchWaiting(ctx context.Context, q store.Querier, connID, remoteID string, nowMS int64) error {
	_, err := q.Exec(context.WithoutCancel(ctx), `INSERT INTO ticketsync_pending (connection_id, kind, ref, created_ms) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		connID, pendingFetch, remoteID, nowMS)
	return err
}

func dropPending(ctx context.Context, q store.Querier, connID, kind, ref string) error {
	_, err := q.Exec(ctx, `DELETE FROM ticketsync_pending WHERE connection_id = ? AND kind = ? AND ref = ?`, connID, kind, ref)
	return err
}

// nextTry is when a ticket is read again: the 2nd time with the next poll, and
// then with gaps that grow, so that maxFetchTries fill minFetchTime (37790 ms
// times 19³).
const nextTry = `created_ms + CAST(tries - 1 AS BIGINT) * (tries - 1) * (tries - 1) * 37790`

// retryNow makes the next poll read every ticket that failed, and counts their
// tries from the start.
func retryNow(ctx context.Context, q store.Querier, connID string, nowMS int64) error {
	_, err := q.Exec(ctx, `UPDATE ticketsync_pending SET tries = 1, created_ms = ? WHERE connection_id = ? AND kind = ? AND tries > 1`, nowMS, connID, pendingFetch)
	return err
}

func isPending(ctx context.Context, q store.Querier, connID, kind, ref string) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM ticketsync_pending WHERE connection_id = ? AND kind = ? AND ref = ?`, connID, kind, ref).Scan(&n)
	return n > 0, err
}

// notDue are the tickets whose next try has to wait.
func notDue(ctx context.Context, q store.Querier, connID string, nowMS int64) (map[string]bool, error) {
	rows, err := q.Query(ctx, `SELECT ref FROM ticketsync_pending WHERE connection_id = ? AND kind = ? AND `+nextTry+` > ?`, connID, pendingFetch, nowMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out[ref] = true
	}
	return out, rows.Err()
}

// pendingFetches are the remote tickets to read again, the longest waiting
// first, as far as their next try is due; linkedOnly leaves out those that would
// be imported.
func pendingFetches(ctx context.Context, q store.Querier, connID string, linkedOnly bool, limit int, nowMS int64) ([]string, error) {
	only := ` AND ` + nextTry + ` <= ?`
	if linkedOnly {
		only += ` AND ref IN (SELECT remote_id FROM ticketsync_links WHERE connection_id = ticketsync_pending.connection_id)`
	}
	rows, err := q.Query(ctx, `SELECT ref FROM ticketsync_pending WHERE connection_id = ? AND kind = ?`+only+` ORDER BY tries, created_ms, ref LIMIT ?`, connID, pendingFetch, nowMS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}
