package mailintake

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The tables. Times are milliseconds since 1970 (UTC).
//
//	mailintake_mailboxes  the mailboxes the server reads: where they are,
//	                      the sealed password, how far each was read
//	                      (uid_validity, last_uid) and how the last poll went
//	mailintake_tickets    the tickets a mailbox opened: which mailbox
//	                      answers them
//	mailintake_messages   every mail read and every mail sent about a
//	                      ticket, by Message-ID: the log the console shows,
//	                      and what a reply's In-Reply-To and References are
//	                      matched against
var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS mailintake_mailboxes (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			address TEXT NOT NULL,
			host TEXT NOT NULL,
			port INTEGER NOT NULL,
			security TEXT NOT NULL DEFAULT 'tls',
			tls_verify INTEGER NOT NULL DEFAULT 1,
			username TEXT NOT NULL,
			password_sealed TEXT NOT NULL DEFAULT '',
			folder TEXT NOT NULL DEFAULT 'INBOX',
			enabled INTEGER NOT NULL DEFAULT 1,
			confirm INTEGER NOT NULL DEFAULT 1,
			priority TEXT NOT NULL DEFAULT 'medium',
			category TEXT NOT NULL DEFAULT 'general',
			uid_validity INTEGER NOT NULL DEFAULT 0,
			last_uid INTEGER NOT NULL DEFAULT 0,
			last_poll_ms INTEGER NOT NULL DEFAULT 0,
			last_ok_ms INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_by TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS mailintake_mailboxes (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			address TEXT NOT NULL,
			host TEXT NOT NULL,
			port INTEGER NOT NULL,
			security TEXT NOT NULL DEFAULT 'tls',
			tls_verify INTEGER NOT NULL DEFAULT 1,
			username TEXT NOT NULL,
			password_sealed TEXT NOT NULL DEFAULT '',
			folder TEXT NOT NULL DEFAULT 'INBOX',
			enabled INTEGER NOT NULL DEFAULT 1,
			confirm INTEGER NOT NULL DEFAULT 1,
			priority TEXT NOT NULL DEFAULT 'medium',
			category TEXT NOT NULL DEFAULT 'general',
			uid_validity BIGINT NOT NULL DEFAULT 0,
			last_uid BIGINT NOT NULL DEFAULT 0,
			last_poll_ms BIGINT NOT NULL DEFAULT 0,
			last_ok_ms BIGINT NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_by TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`},
	{`CREATE TABLE IF NOT EXISTS mailintake_tickets (
			ticket_id INTEGER PRIMARY KEY,
			mailbox_id TEXT NOT NULL,
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS mailintake_tickets (
			ticket_id BIGINT PRIMARY KEY,
			mailbox_id TEXT NOT NULL,
			created_ms BIGINT NOT NULL
		)`},
	{`CREATE TABLE IF NOT EXISTS mailintake_messages (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			message_id TEXT NOT NULL,
			ticket_id INTEGER NOT NULL DEFAULT 0,
			comment_id INTEGER NOT NULL DEFAULT 0,
			uid INTEGER NOT NULL DEFAULT 0,
			address TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS mailintake_messages (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			message_id TEXT NOT NULL,
			ticket_id BIGINT NOT NULL DEFAULT 0,
			comment_id BIGINT NOT NULL DEFAULT 0,
			uid BIGINT NOT NULL DEFAULT 0,
			address TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_mailintake_messages_once ON mailintake_messages(mailbox_id, direction, message_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_mailintake_messages_once ON mailintake_messages(mailbox_id, direction, message_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_id ON mailintake_messages(message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_id ON mailintake_messages(message_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_sender ON mailintake_messages(address, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_sender ON mailintake_messages(address, created_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_log ON mailintake_messages(mailbox_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_log ON mailintake_messages(mailbox_id, created_ms)`},
	{`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_ticket ON mailintake_messages(ticket_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_mailintake_messages_ticket ON mailintake_messages(ticket_id, created_ms)`},
}

// Ensure creates the tables when they are missing. Running it again
// changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("mail intake: %w", err)
		}
	}
	return nil
}

// How a mailbox is reached.
const (
	SecurityTLS      = "tls"
	SecurityStartTLS = "starttls"
)

// Mailbox is a row of mailintake_mailboxes.
type Mailbox struct {
	ID   string
	Name string
	// Address is the support address: the mails about a ticket ask for
	// replies to it, and a mail from it is taken as the server's own.
	Address   string
	Host      string
	Port      int
	Security  string
	TLSVerify bool
	Username  string
	// PasswordSealed is the password as the Box sealed it.
	PasswordSealed string
	Folder         string
	Enabled        bool
	// Confirm sends the sender of a mail that opened a ticket a mail with
	// the ticket's number.
	Confirm bool
	// Priority and Category are what a ticket from this mailbox starts
	// with.
	Priority string
	Category string
	// UIDValidity and LastUID say how far the folder was read.
	UIDValidity uint32
	LastUID     uint32
	LastPollMS  int64
	LastOKMS    int64
	LastError   string
	CreatedBy   string
	CreatedMS   int64
	UpdatedMS   int64
}

const mailboxColumns = `id, name, address, host, port, security, tls_verify, username, password_sealed, folder, enabled,
	confirm, priority, category, uid_validity, last_uid, last_poll_ms, last_ok_ms, last_error, created_by, created_ms, updated_ms`

type scanner interface{ Scan(dest ...any) error }

func scanMailbox(row scanner) (*Mailbox, error) {
	var m Mailbox
	var verify, enabled, confirm int
	var validity, uid int64
	err := row.Scan(&m.ID, &m.Name, &m.Address, &m.Host, &m.Port, &m.Security, &verify, &m.Username, &m.PasswordSealed, &m.Folder,
		&enabled, &confirm, &m.Priority, &m.Category, &validity, &uid, &m.LastPollMS, &m.LastOKMS, &m.LastError,
		&m.CreatedBy, &m.CreatedMS, &m.UpdatedMS)
	if err != nil {
		return nil, err
	}
	m.TLSVerify, m.Enabled, m.Confirm = verify != 0, enabled != 0, confirm != 0
	m.UIDValidity, m.LastUID = uint32(validity), uint32(uid)
	return &m, nil
}

// ErrNotFound is the answer for a mailbox that is not there.
var ErrNotFound = errors.New("mail intake: not found")

func loadMailbox(ctx context.Context, q store.Querier, id string) (*Mailbox, error) {
	m, err := scanMailbox(q.QueryRow(ctx, `SELECT `+mailboxColumns+` FROM mailintake_mailboxes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func listMailboxes(ctx context.Context, q store.Querier) ([]*Mailbox, error) {
	rows, err := q.Query(ctx, `SELECT `+mailboxColumns+` FROM mailintake_mailboxes ORDER BY created_ms, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Mailbox
	for rows.Next() {
		m, err := scanMailbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func insertMailbox(ctx context.Context, q store.Querier, m *Mailbox) error {
	_, err := q.Exec(ctx, `INSERT INTO mailintake_mailboxes (`+mailboxColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Name, m.Address, m.Host, m.Port, m.Security, boolInt(m.TLSVerify), m.Username, m.PasswordSealed, m.Folder,
		boolInt(m.Enabled), boolInt(m.Confirm), m.Priority, m.Category, int64(m.UIDValidity), int64(m.LastUID),
		m.LastPollMS, m.LastOKMS, m.LastError, m.CreatedBy, m.CreatedMS, m.UpdatedMS)
	return err
}

// updateMailbox writes the settings of a mailbox; how far it was read and
// how the last poll went have their own statements.
func updateMailbox(ctx context.Context, q store.Querier, m *Mailbox) error {
	_, err := q.Exec(ctx, `UPDATE mailintake_mailboxes SET name = ?, address = ?, host = ?, port = ?, security = ?, tls_verify = ?,
		username = ?, password_sealed = ?, folder = ?, enabled = ?, confirm = ?, priority = ?, category = ?,
		uid_validity = ?, last_uid = ?, updated_ms = ? WHERE id = ?`,
		m.Name, m.Address, m.Host, m.Port, m.Security, boolInt(m.TLSVerify), m.Username, m.PasswordSealed, m.Folder,
		boolInt(m.Enabled), boolInt(m.Confirm), m.Priority, m.Category, int64(m.UIDValidity), int64(m.LastUID), m.UpdatedMS, m.ID)
	return err
}

// Directions and outcomes of a row of mailintake_messages.
const (
	In  = "in"
	Out = "out"

	// OutcomeTicket: the mail opened a ticket; OutcomeComment: it became
	// a comment; OutcomeIgnored: it was left alone (reason says why);
	// OutcomeFailed: it could not be read; OutcomeSent: a mail the server
	// sent; outcomeWorking: a mail an instance is working on.
	OutcomeTicket  = "ticket"
	OutcomeComment = "comment"
	OutcomeIgnored = "ignored"
	OutcomeFailed  = "failed"
	OutcomeSent    = "sent"
	outcomeWorking = "working"
)

// Message is a row of mailintake_messages.
type Message struct {
	ID        string `json:"id"`
	MailboxID string `json:"mailbox_id"`
	Direction string `json:"direction"`
	MessageID string `json:"message_id"`
	TicketID  int64  `json:"ticket_id"`
	CommentID int64  `json:"comment_id"`
	UID       int64  `json:"-"`
	// Address is the sender of a mail read, the recipient of a mail sent.
	Address string `json:"address"`
	Subject string `json:"subject"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	At      string `json:"at"`
	ms      int64
}

const messageColumns = `id, mailbox_id, direction, message_id, ticket_id, comment_id, uid, address, subject, outcome, reason, created_ms`

func scanMessage(row scanner) (*Message, error) {
	var m Message
	if err := row.Scan(&m.ID, &m.MailboxID, &m.Direction, &m.MessageID, &m.TicketID, &m.CommentID, &m.UID, &m.Address,
		&m.Subject, &m.Outcome, &m.Reason, &m.ms); err != nil {
		return nil, err
	}
	m.At = httpx.ISOTime(time.UnixMilli(m.ms))
	return &m, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// workingStale is how long a mail an instance started on stays its own.
// After it another poll takes the mail over: the instance died half way.
const workingStale = 10 * time.Minute

// errInWork: another poll started on the mail and has not finished, or
// died less than workingStale ago.
var errInWork = errors.New("mail intake: the mail is being worked on")

// claim notes that this poll works on a mail, by its Message-ID. It is
// false for a mail that was handled before, so a mail read twice opens one
// ticket, and errInWork for one another poll is working on.
func claim(ctx context.Context, db *store.DB, m *Message, now time.Time) (bool, error) {
	m.Outcome, m.ms = outcomeWorking, now.UnixMilli()
	res, err := db.Exec(ctx, `INSERT INTO mailintake_messages (`+messageColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		m.ID, m.MailboxID, m.Direction, m.MessageID, m.TicketID, m.CommentID, m.UID, m.Address, clip(m.Subject, 300), m.Outcome, m.Reason, m.ms)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	// There is a row: ours to finish when its instance gave up
	res, err = db.Exec(ctx, `UPDATE mailintake_messages SET id = ?, created_ms = ?, uid = ? WHERE mailbox_id = ? AND direction = ? AND message_id = ?
		AND outcome = ? AND created_ms < ?`,
		m.ID, m.ms, m.UID, m.MailboxID, m.Direction, m.MessageID, outcomeWorking, now.Add(-workingStale).UnixMilli())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	var outcome string
	err = db.QueryRow(ctx, `SELECT outcome FROM mailintake_messages WHERE mailbox_id = ? AND direction = ? AND message_id = ?`,
		m.MailboxID, m.Direction, m.MessageID).Scan(&outcome)
	if errors.Is(err, sql.ErrNoRows) || outcome == outcomeWorking {
		// no row: given back a moment ago
		return false, errInWork
	}
	return false, err
}

// finish writes how a claimed mail ended.
func finish(ctx context.Context, db *store.DB, m *Message) error {
	_, err := db.Exec(ctx, `UPDATE mailintake_messages SET ticket_id = ?, comment_id = ?, outcome = ?, reason = ? WHERE id = ?`,
		m.TicketID, m.CommentID, m.Outcome, m.Reason, m.ID)
	return err
}

// release gives a claimed mail back, so the next poll tries it again.
func release(ctx context.Context, db *store.DB, m *Message) {
	_, _ = db.Exec(context.WithoutCancel(ctx), `DELETE FROM mailintake_messages WHERE id = ? AND outcome = ?`, m.ID, outcomeWorking)
}

// record writes a mail's row at once: a mail sent, or a mail read that
// has no Message-ID of use (one that could not be read).
func record(ctx context.Context, db *store.DB, m *Message, now time.Time) error {
	m.ms = now.UnixMilli()
	_, err := db.Exec(ctx, `INSERT INTO mailintake_messages (`+messageColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		m.ID, m.MailboxID, m.Direction, m.MessageID, m.TicketID, m.CommentID, m.UID, m.Address, clip(m.Subject, 300), m.Outcome, m.Reason, m.ms)
	return err
}

// ticketOfMessages is the ticket of the newest mail with one of the
// Message-IDs, read or sent by any mailbox; 0 for none.
func ticketOfMessages(ctx context.Context, q store.Querier, messageIDs []string) (int64, error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}
	if len(messageIDs) > 50 {
		messageIDs = messageIDs[len(messageIDs)-50:]
	}
	args := make([]any, len(messageIDs))
	for i, id := range messageIDs {
		args[i] = id
	}
	var ticket int64
	err := q.QueryRow(ctx, `SELECT ticket_id FROM mailintake_messages WHERE ticket_id > 0 AND message_id IN (?`+
		strings.Repeat(", ?", len(messageIDs)-1)+`) ORDER BY created_ms DESC, id DESC LIMIT 1`, args...).Scan(&ticket)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ticket, err
}

// thread is the Message-IDs of a ticket's mails, oldest first.
func thread(ctx context.Context, q store.Querier, ticket int64) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT message_id FROM mailintake_messages WHERE ticket_id = ? AND outcome <> ?
		ORDER BY created_ms, id`, ticket, outcomeWorking)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// mailsFrom counts the mails read from an address since a time, by every
// mailbox and whatever became of them.
func mailsFrom(ctx context.Context, q store.Querier, address string, since time.Time) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM mailintake_messages WHERE direction = ? AND address = ? AND created_ms >= ?`,
		In, address, since.UnixMilli()).Scan(&n)
	return n, err
}

// openedSince counts the tickets a mailbox's mails opened since a time.
func openedSince(ctx context.Context, q store.Querier, mailbox string, since time.Time) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM mailintake_tickets WHERE mailbox_id = ? AND created_ms >= ?`, mailbox, since.UnixMilli()).Scan(&n)
	return n, err
}

// placeInHour is which ticket within an hour a ticket was for its mailbox,
// counted up to it: 1 for the first.
func placeInHour(ctx context.Context, q store.Querier, ticket int64) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM mailintake_tickets t JOIN mailintake_tickets o ON o.mailbox_id = t.mailbox_id
		AND o.created_ms <= t.created_ms AND o.created_ms > t.created_ms - ? WHERE t.ticket_id = ?`, time.Hour.Milliseconds(), ticket).Scan(&n)
	return n, err
}

// mailboxOfTicket is the mailbox that answers a ticket, "" for a ticket
// no mail opened.
func mailboxOfTicket(ctx context.Context, q store.Querier, ticket int64) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT mailbox_id FROM mailintake_tickets WHERE ticket_id = ?`, ticket).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func linkTicket(ctx context.Context, q store.Querier, ticket int64, mailbox string, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO mailintake_tickets (ticket_id, mailbox_id, created_ms) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
		ticket, mailbox, now.UnixMilli())
	return err
}
