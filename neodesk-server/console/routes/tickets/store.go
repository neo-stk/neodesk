package tickets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicenames"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The queries take request values as they came (jsbind.Value) and bind
// them as the old console's driver for the database did, so a value of
// the wrong type fails or is stored the way it was on each database.

// ticket is a row of tickets, in the order of the table's columns.
type ticket struct {
	ID          jsbind.Cell      `json:"id"`
	Title       string           `json:"title"`
	Description store.NullString `json:"description"`
	Status      store.NullString `json:"status"`
	Priority    store.NullString `json:"priority"`
	Category    store.NullString `json:"category"`
	DeviceID    store.NullString `json:"device_id"`
	// DeviceName is the device's name now, "" (left out) for none; the
	// list and the ticket's own answer fill it (nameDevices).
	DeviceName string           `json:"device_name,omitempty"`
	CreatedBy  string           `json:"created_by"`
	AssignedTo store.NullString `json:"assigned_to"`
	SLADueAt   store.Time       `json:"sla_due_at"`
	ResolvedAt store.Time       `json:"resolved_at"`
	ClosedAt   store.Time       `json:"closed_at"`
	CreatedAt  store.Time       `json:"created_at"`
	UpdatedAt  store.Time       `json:"updated_at"`
	// Source is who opened the ticket: "staff" or "device" (the app on
	// the computer); Reporter the name of the person at the computer.
	// They come last, after what the Node console answered (schema.go).
	Source   string           `json:"source"`
	Reporter store.NullString `json:"reporter"`
	// DeviceRead is when the computer last read the ticket, NULL while it
	// has something new to read
	DeviceRead store.Time `json:"-"`
	// RequesterEmail is the address of the person who wrote in, for a
	// ticket a mail opened (source "mail"); they get the ticket's mails
	RequesterEmail store.NullString `json:"requester_email"`
}

const ticketColumns = "id, title, description, status, priority, category, device_id, created_by, assigned_to, sla_due_at, resolved_at, closed_at, created_at, updated_at, source, reporter, device_read_at, requester_email"

func (t *ticket) dest() []any {
	return []any{&t.ID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Category, &t.DeviceID, &t.CreatedBy, &t.AssignedTo,
		&t.SLADueAt, &t.ResolvedAt, &t.ClosedAt, &t.CreatedAt, &t.UpdatedAt, &t.Source, &t.Reporter, &t.DeviceRead, &t.RequesterEmail}
}

// nameDevices fills in the names of the tickets' devices.
func nameDevices(ctx context.Context, db *store.DB, tickets ...*ticket) {
	ids := make([]string, 0, len(tickets))
	for _, t := range tickets {
		ids = append(ids, t.DeviceID.String)
	}
	names := devicenames.Of(ctx, db, ids)
	for _, t := range tickets {
		t.DeviceName = names[t.DeviceID.String]
	}
}

// fromDevice reports whether the app on the computer opened the ticket.
func (t *ticket) fromDevice() bool { return t.Source == sourceDevice }

// The sources of a ticket and the senders of a comment.
const (
	sourceStaff  = "staff"
	sourceDevice = "device"
	// sourceMail: a mail to a mailbox of the mail intake
	sourceMail = "mail"
	// sourceSync: an external ticket system synced via console/ticketsync
	sourceSync = "sync"
	// sourceSyncOther is from_kind of a synced comment no agent of that
	// system wrote: the console shows it, the app on the computer doesn't.
	// Read back, it is "sync" with consoleOnly.
	sourceSyncOther = "sync_other"
)

// id is the ticket's id as a statement parameter.
func (t *ticket) id() jsbind.Value { return t.ID.Value() }

// ticketByID returns the ticket with the id, nil when there is none.
func ticketByID(ctx context.Context, db *store.DB, id jsbind.Value) (*ticket, error) {
	doing := "load ticket " + id.ToString()
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	var t ticket
	switch err := store.SelectRow(ctx, db, "SELECT "+ticketColumns+" FROM tickets WHERE id = ?", args...).Scan(t.dest()...); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return &t, nil
}

// filter is one condition of the ticket list: a column and the value the
// request gave for it.
type filter struct {
	column string
	value  jsbind.Value
}

// maxListed is the most tickets the list gives.
const maxListed = 500

// listTickets returns the tickets that pass every filter and whose title
// or description holds the search text, newest first and maxListed at
// most; tickets of the same second by their id. search is undefined for a
// list without a search. reach keeps the tickets the account reads.
func listTickets(ctx context.Context, db *store.DB, filters []filter, search jsbind.Value, reach access.TicketReach) ([]ticket, error) {
	where := "WHERE 1=1"
	var values []jsbind.Value
	placeholders := 0
	for _, f := range filters {
		where += " AND " + f.column + " = ?"
		values = append(values, f.value)
		placeholders++
	}
	scoped, scopeValues := inReach(reach)
	where += scoped
	values = append(values, scopeValues...)
	placeholders += len(scopeValues)
	if !search.IsUndefined() {
		// Only a text is searched for; any other value matches everything
		pattern := jsbind.String("%" + store.EscapeLike(search.Str()) + "%")
		where += db.Pick(
			` AND (title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')`,
			` AND (title ILIKE ? ESCAPE '\' OR description ILIKE ? ESCAPE '\')`)
		values = append(values, pattern, pattern)
		placeholders += 2
	}
	args, err := jsbind.Args(db.Dialect(), placeholders, values...)
	if err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	rows, err := store.Select(ctx, db, "SELECT "+ticketColumns+" FROM tickets "+where+" ORDER BY created_at DESC, id DESC LIMIT "+strconv.Itoa(maxListed), args...)
	if err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	defer rows.Close()
	tickets := []ticket{}
	for rows.Next() {
		var t ticket
		if err := rows.Scan(t.dest()...); err != nil {
			return nil, fmt.Errorf("read a ticket: %w", err)
		}
		tickets = append(tickets, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	return tickets, nil
}

// ticketStats is the number of tickets, all and by status.
type ticketStats struct {
	Total      int64 `json:"total"`
	Open       int64 `json:"open"`
	InProgress int64 `json:"in_progress"`
	Resolved   int64 `json:"resolved"`
	Closed     int64 `json:"closed"`
}

// countTickets counts every ticket, or with assignee set the tickets
// assigned to it.
func countTickets(ctx context.Context, db *store.DB, assignee jsbind.Value, reach access.TicketReach) (ticketStats, error) {
	var s ticketStats
	query := `SELECT COUNT(*),
		COUNT(CASE WHEN status = 'open' THEN 1 END),
		COUNT(CASE WHEN status = 'in_progress' THEN 1 END),
		COUNT(CASE WHEN status = 'resolved' THEN 1 END),
		COUNT(CASE WHEN status = 'closed' THEN 1 END)
		FROM tickets WHERE 1=1`
	var values []jsbind.Value
	if !assignee.IsUndefined() {
		query += " AND assigned_to = ?"
		values = append(values, assignee)
	}
	scoped, scopeValues := inReach(reach)
	query += scoped
	values = append(values, scopeValues...)
	args, err := jsbind.Args(db.Dialect(), len(values), values...)
	if err != nil {
		return s, fmt.Errorf("count tickets: %w", err)
	}
	err = store.SelectRow(ctx, db, query, args...).Scan(&s.Total, &s.Open, &s.InProgress, &s.Resolved, &s.Closed)
	if err != nil {
		return s, fmt.Errorf("count tickets: %w", err)
	}
	return s, nil
}

// inReach is the condition that keeps the tickets an account reads, with
// its values; "" for an account that reads all.
func inReach(reach access.TicketReach) (string, []jsbind.Value) {
	devices, args := "", []any{}
	if ids := reach.Scope.IDs(); len(ids) > 0 {
		devices = "device_id IN (?" + strings.Repeat(", ?", len(ids)-1) + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	condition, args := reach.Where(devices, args)
	if condition == "" {
		return "", nil
	}
	values := make([]jsbind.Value, len(args))
	for i, arg := range args {
		values[i] = jsbind.String(arg.(string))
	}
	return " AND " + condition, values
}

// newTicket is what a ticket is made from. Empty values have been
// replaced by their defaults already. Source is "" for staff; a ticket
// from the device counts as read by it.
type newTicket struct {
	Title, Description, Priority, Category, DeviceID, CreatedBy, AssignedTo, SLADueAt jsbind.Value
	Source                                                                            string
	Reporter                                                                          jsbind.Value
	// RequesterEmail is the sender's address of a ticket from a mail
	RequesterEmail jsbind.Value
}

// insertRow runs an INSERT and returns the new row's id as the old
// console's driver gave it.
func insertRow(ctx context.Context, db *store.DB, doing, query string, values ...jsbind.Value) (jsbind.Cell, error) {
	args, err := jsbind.Args(db.Dialect(), strings.Count(query, "?"), values...)
	if err != nil {
		return jsbind.Cell{}, fmt.Errorf("%s: %w", doing, err)
	}
	if db.IsPostgres() {
		var id jsbind.Cell
		if err := store.SelectRow(ctx, db, query+" RETURNING id", args...).Scan(&id); err != nil {
			return jsbind.Cell{}, fmt.Errorf("%s: %w", doing, err)
		}
		return id, nil
	}
	res, err := db.Exec(ctx, query, args...)
	if err != nil {
		return jsbind.Cell{}, fmt.Errorf("%s: %w", doing, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return jsbind.Cell{}, fmt.Errorf("%s: %w", doing, err)
	}
	return jsbind.CellOf(id), nil
}

// createTicket inserts a ticket and returns its id.
func createTicket(ctx context.Context, db *store.DB, data newTicket) (jsbind.Cell, error) {
	if data.Source == sourceDevice {
		return insertRow(ctx, db, "create ticket",
			"INSERT INTO tickets (title, description, priority, category, device_id, created_by, assigned_to, sla_due_at, source, reporter, device_read_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, "+store.NowSQL(db.Dialect())+")",
			data.Title, data.Description, data.Priority, data.Category, data.DeviceID, data.CreatedBy, data.AssignedTo, data.SLADueAt,
			jsbind.String(sourceDevice), data.Reporter.Or(jsbind.Null))
	}
	if data.Source == sourceMail {
		return insertRow(ctx, db, "create ticket",
			"INSERT INTO tickets (title, description, priority, category, device_id, created_by, assigned_to, sla_due_at, source, reporter, requester_email) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			data.Title, data.Description, data.Priority, data.Category, data.DeviceID, data.CreatedBy, data.AssignedTo, data.SLADueAt,
			jsbind.String(sourceMail), data.Reporter.Or(jsbind.Null), data.RequesterEmail.Or(jsbind.Null))
	}
	if data.Source == sourceSync {
		return insertRow(ctx, db, "create ticket",
			"INSERT INTO tickets (title, description, priority, category, device_id, created_by, assigned_to, sla_due_at, source, reporter, requester_email) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			data.Title, data.Description, data.Priority, data.Category, data.DeviceID, data.CreatedBy, data.AssignedTo, data.SLADueAt,
			jsbind.String(sourceSync), data.Reporter.Or(jsbind.Null), data.RequesterEmail.Or(jsbind.Null))
	}
	return insertRow(ctx, db, "create ticket",
		"INSERT INTO tickets (title, description, priority, category, device_id, created_by, assigned_to, sla_due_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		data.Title, data.Description, data.Priority, data.Category, data.DeviceID, data.CreatedBy, data.AssignedTo, data.SLADueAt)
}

// change is one column an update sets.
type change struct {
	column string
	value  jsbind.Value
}

// updateTicket sets the given columns and the time of the change. A
// ticket whose status becomes resolved or closed gets that time too.
func updateTicket(ctx context.Context, db *store.DB, id jsbind.Value, changes []change) error {
	now := store.NowSQL(db.Dialect())
	sets := make([]string, 0, len(changes)+3)
	values := make([]jsbind.Value, 0, len(changes)+1)
	for _, c := range changes {
		sets = append(sets, c.column+" = ?")
		values = append(values, c.value)
	}
	for _, c := range changes {
		if c.column != "status" || !c.value.IsString() {
			continue
		}
		switch c.value.Str() {
		case "resolved":
			sets = append(sets, "resolved_at = "+now)
		case "closed":
			sets = append(sets, "closed_at = "+now)
		}
	}
	sets = append(sets, "updated_at = "+now)
	values = append(values, id)
	args, err := jsbind.Args(db.Dialect(), len(values), values...)
	if err != nil {
		return fmt.Errorf("update ticket %s: %w", id.ToString(), err)
	}
	if _, err := db.Exec(ctx, "UPDATE tickets SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		return fmt.Errorf("update ticket %s: %w", id.ToString(), err)
	}
	return nil
}

// closedStatus reports whether a ticket with the status is done with:
// resolved or closed.
func closedStatus(status string) bool { return status == "resolved" || status == "closed" }

// reopenTicket opens a resolved or closed ticket again: it sets the
// status (open or in_progress), clears the times it was resolved and
// closed, gives a ticket whose due date has passed the new one due, and
// moves its time of change. reopened is false when the ticket
// is not resolved or closed (any more), and nothing changed then.
func reopenTicket(ctx context.Context, db *store.DB, id jsbind.Value, status, due, now string) (reopened bool, err error) {
	args, err := jsbind.Args(db.Dialect(), 4, jsbind.String(status), jsbind.String(now), jsbind.String(due), id)
	if err != nil {
		return false, fmt.Errorf("reopen ticket %s: %w", id.ToString(), err)
	}
	// A due date that has passed gives way to a new one from now: the
	// reopened ticket would be overdue at once (#635). One still ahead,
	// or none, stays.
	res, err := db.Exec(ctx, "UPDATE tickets SET status = ?, resolved_at = NULL, closed_at = NULL, "+
		"sla_due_at = CASE WHEN sla_due_at IS NULL OR sla_due_at > ? THEN sla_due_at ELSE ? END, updated_at = "+store.NowSQL(db.Dialect())+
		" WHERE id = ? AND status IN ('resolved', 'closed')", args...)
	if err != nil {
		return false, fmt.Errorf("reopen ticket %s: %w", id.ToString(), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("reopen ticket %s: %w", id.ToString(), err)
	}
	return n > 0, nil
}

// deleteTicket removes a ticket with its comments and attachment rows, or
// nothing when it fails.
func deleteTicket(ctx context.Context, db *store.DB, id jsbind.Value) error {
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err == nil {
		err = db.InTx(ctx, func(tx *store.Tx) error {
			for _, query := range []string{
				"DELETE FROM ticket_comments WHERE ticket_id = ?",
				"DELETE FROM ticket_attachments WHERE ticket_id = ?",
				"DELETE FROM tickets WHERE id = ?",
			} {
				if _, err := tx.Exec(ctx, query, args...); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err != nil {
		return fmt.Errorf("delete ticket %s: %w", id.ToString(), err)
	}
	return nil
}

// comment is a row of ticket_comments.
type comment struct {
	ID         jsbind.Cell `json:"id"`
	TicketID   jsbind.Cell `json:"ticket_id"`
	Author     string      `json:"author"`
	Body       string      `json:"body"`
	IsInternal store.Bool  `json:"is_internal"`
	CreatedAt  store.Time  `json:"created_at"`
	// From is who wrote it: "staff", "device" or "mail" (the person who
	// wrote in by mail); last, after what the Node console answered
	From string `json:"from"`
	// EditedAt is when its author last changed the text, null while it
	// was never edited
	EditedAt store.Time `json:"edited_at"`
	// consoleOnly keeps a public comment from the ticket's computer
	consoleOnly bool
}

// forComputer reports whether the app on the ticket's computer gets it.
func (c comment) forComputer() bool { return !c.IsInternal.True() && !c.consoleOnly }

// ticketComments lists a ticket's comments, oldest first.
func ticketComments(ctx context.Context, db *store.DB, ticketID jsbind.Value) ([]comment, error) {
	doing := "list the comments of ticket " + ticketID.ToString()
	args, err := jsbind.Args(db.Dialect(), 1, ticketID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	rows, err := store.Select(ctx, db, "SELECT id, ticket_id, author, body, is_internal, created_at, from_kind, edited_at FROM ticket_comments WHERE ticket_id = ? ORDER BY created_at ASC, id ASC", args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	defer rows.Close()
	comments := []comment{}
	for rows.Next() {
		var c comment
		if err := rows.Scan(&c.ID, &c.TicketID, &c.Author, &c.Body, &c.IsInternal, &c.CreatedAt, &c.From, &c.EditedAt); err != nil {
			return nil, fmt.Errorf("%s: %w", doing, err)
		}
		if c.From == sourceSyncOther {
			c.From, c.consoleOnly = sourceSync, true
		}
		comments = append(comments, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return comments, nil
}

// addComment inserts a comment, moves the ticket's time of change and
// returns the comment's id. from is sourceStaff, sourceDevice, sourceMail,
// sourceSync or sourceSyncOther.
func addComment(ctx context.Context, db *store.DB, ticketID jsbind.Value, author, body string, internal bool, from string) (jsbind.Cell, error) {
	flag := jsbind.Bool(internal)
	if !db.IsPostgres() {
		flag = jsbind.Number(0)
		if internal {
			flag = jsbind.Number(1)
		}
	}
	insert := "INSERT INTO ticket_comments (ticket_id, author, body, is_internal) VALUES (?, ?, ?, ?)"
	values := []jsbind.Value{ticketID, jsbind.String(author), jsbind.String(body), flag}
	if from != sourceStaff {
		insert = "INSERT INTO ticket_comments (ticket_id, author, body, is_internal, from_kind) VALUES (?, ?, ?, ?, ?)"
		values = append(values, jsbind.String(from))
	}
	id, err := insertRow(ctx, db, "add a comment to ticket "+ticketID.ToString(), insert, values...)
	if err != nil {
		return id, err
	}
	return id, touchTicket(ctx, db, ticketID)
}

// touchTicket moves a ticket's time of change.
func touchTicket(ctx context.Context, db *store.DB, ticketID jsbind.Value) error {
	args, err := jsbind.Args(db.Dialect(), 1, ticketID)
	if err == nil {
		_, err = db.Exec(ctx, "UPDATE tickets SET updated_at = "+store.NowSQL(db.Dialect())+" WHERE id = ?", args...)
	}
	if err != nil {
		return fmt.Errorf("touch ticket %s: %w", ticketID.ToString(), err)
	}
	return nil
}

// storedComment is what a change of a comment needs to know of it: its
// ticket, who wrote it and whether it is internal.
type storedComment struct {
	ID, TicketID jsbind.Cell
	Author       string
	// From is "staff" or "device"
	From       string
	IsInternal store.Bool
}

// commentByID returns the comment with the id, nil when there is none.
func commentByID(ctx context.Context, db *store.DB, id jsbind.Value) (*storedComment, error) {
	doing := "load comment " + id.ToString()
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	var c storedComment
	switch err := store.SelectRow(ctx, db, "SELECT id, ticket_id, author, from_kind, is_internal FROM ticket_comments WHERE id = ?", args...).
		Scan(&c.ID, &c.TicketID, &c.Author, &c.From, &c.IsInternal); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return &c, nil
}

// editComment puts a new text in a comment, notes when it was edited and
// moves its ticket's time of change. The old text is not kept anywhere.
func editComment(ctx context.Context, db *store.DB, id, ticketID jsbind.Value, body string) error {
	args, err := jsbind.Args(db.Dialect(), 2, jsbind.String(body), id)
	if err == nil {
		_, err = db.Exec(ctx, "UPDATE ticket_comments SET body = ?, edited_at = "+store.NowSQL(db.Dialect())+" WHERE id = ?", args...)
	}
	if err != nil {
		return fmt.Errorf("edit comment %s: %w", id.ToString(), err)
	}
	return touchTicket(ctx, db, ticketID)
}

// deleteAttachment removes the row of an attachment, not its file.
func deleteAttachment(ctx context.Context, db *store.DB, id jsbind.Value) error {
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err == nil {
		_, err = db.Exec(ctx, "DELETE FROM ticket_attachments WHERE id = ?", args...)
	}
	return err
}

// deleteComment removes a comment and moves its ticket's time of change.
func deleteComment(ctx context.Context, db *store.DB, id, ticketID jsbind.Value) error {
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err == nil {
		_, err = db.Exec(ctx, "DELETE FROM ticket_comments WHERE id = ?", args...)
	}
	if err != nil {
		return fmt.Errorf("delete comment %s: %w", id.ToString(), err)
	}
	return touchTicket(ctx, db, ticketID)
}

// attachment is a row of ticket_attachments. StoragePath names the file
// in the attachment folder (older rows: its absolute path); neither it
// nor the ticket's id goes into an answer.
type attachment struct {
	TicketID    jsbind.Cell      `json:"-"`
	ID          jsbind.Cell      `json:"id"`
	Filename    string           `json:"filename"`
	Mimetype    store.NullString `json:"mimetype"`
	SizeBytes   jsbind.Cell      `json:"size_bytes"`
	UploadedBy  string           `json:"uploaded_by"`
	CreatedAt   store.Time       `json:"created_at"`
	StoragePath string           `json:"-"`
	// CommentID is the comment the file came with, null for a file of
	// the ticket itself
	CommentID jsbind.Cell `json:"-"`
}

const attachmentColumns = "ticket_id, id, filename, mimetype, size_bytes, uploaded_by, created_at, storage_path, comment_id"

func (a *attachment) dest() []any {
	return []any{&a.TicketID, &a.ID, &a.Filename, &a.Mimetype, &a.SizeBytes, &a.UploadedBy, &a.CreatedAt, &a.StoragePath, &a.CommentID}
}

// ticketAttachments lists a ticket's attachments, oldest first.
func ticketAttachments(ctx context.Context, db *store.DB, ticketID jsbind.Value) ([]attachment, error) {
	doing := "list the attachments of ticket " + ticketID.ToString()
	args, err := jsbind.Args(db.Dialect(), 1, ticketID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	rows, err := store.Select(ctx, db, "SELECT "+attachmentColumns+" FROM ticket_attachments WHERE ticket_id = ? ORDER BY created_at ASC, id ASC", args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	defer rows.Close()
	attachments := []attachment{}
	for rows.Next() {
		var a attachment
		if err := rows.Scan(a.dest()...); err != nil {
			return nil, fmt.Errorf("%s: %w", doing, err)
		}
		attachments = append(attachments, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return attachments, nil
}

// attachmentByID returns the attachment with the id, nil when there is
// none.
func attachmentByID(ctx context.Context, db *store.DB, id jsbind.Value) (*attachment, error) {
	doing := "load attachment " + id.ToString()
	args, err := jsbind.Args(db.Dialect(), 1, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	var a attachment
	switch err := store.SelectRow(ctx, db, "SELECT "+attachmentColumns+" FROM ticket_attachments WHERE id = ?", args...).Scan(a.dest()...); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return &a, nil
}

// addAttachment inserts the row of a stored file and returns its id.
// commentID is the comment it came with, undefined for none.
func addAttachment(ctx context.Context, db *store.DB, ticketID jsbind.Value, filename string, mimetype jsbind.Value, size int, storagePath, uploadedBy string, commentID jsbind.Value) (jsbind.Cell, error) {
	if !commentID.IsUndefined() {
		return insertRow(ctx, db, "add an attachment to ticket "+ticketID.ToString(),
			"INSERT INTO ticket_attachments (ticket_id, filename, mimetype, size_bytes, storage_path, uploaded_by, comment_id) VALUES (?, ?, ?, ?, ?, ?, ?)",
			ticketID, jsbind.String(filename), mimetype, jsbind.Number(float64(size)), jsbind.String(storagePath), jsbind.String(uploadedBy), commentID)
	}
	return insertRow(ctx, db, "add an attachment to ticket "+ticketID.ToString(),
		"INSERT INTO ticket_attachments (ticket_id, filename, mimetype, size_bytes, storage_path, uploaded_by) VALUES (?, ?, ?, ?, ?, ?)",
		ticketID, jsbind.String(filename), mimetype, jsbind.Number(float64(size)), jsbind.String(storagePath), jsbind.String(uploadedBy))
}
