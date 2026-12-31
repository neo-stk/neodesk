package mailintake

import (
	"context"
	"errors"
	"net"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	consolemail "github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Ticket is what the intake knows of a ticket.
type Ticket struct {
	ID     int64
	Title  string
	Status string
	// Email is the address of the person who wrote in, "" for a ticket
	// no mail opened.
	Email    string
	Reporter string
}

// NewTicket is a ticket a mail opens.
type NewTicket struct {
	Title, Description string
	// Reporter is the sender's name, Email their address.
	Reporter, Email    string
	Priority, Category string
	// Origin is the origin of the ticket's event ("mail:<mailbox id>").
	Origin string
	// Linked is called with the new ticket's number before its event is
	// emitted, so what answers the event finds the ticket's mailbox.
	Linked func(ctx context.Context, id int64) error
}

// Reply is a mail that answers a ticket.
type Reply struct {
	TicketID int64
	// Author is the sender's name, Email their address.
	Author, Email string
	Body          string
	Origin        string
	// Linked is called with the new comment's number before its event is
	// emitted; when it fails, the comment is taken back.
	Linked func(ctx context.Context, id int64) error
}

// Tickets is the door into the tickets (routes/tickets implements it).
type Tickets interface {
	// Find gives the ticket, nil when there is none.
	Find(ctx context.Context, id int64) (*Ticket, error)
	Open(ctx context.Context, t NewTicket) (int64, error)
	// Reply adds the mail as a public comment and opens a resolved or
	// closed ticket again; reopened says it did.
	Reply(ctx context.Context, r Reply) (commentID int64, reopened bool, err error)
	// Attach keeps a file of a mail with the ticket; comment is the
	// comment it came with, 0 for the ticket itself.
	Attach(ctx context.Context, ticket, comment int64, by string, f File) error
}

// Mailer sends the mails about a ticket (*mail.Service is one).
type Mailer interface {
	SendThreaded(ctx context.Context, m consolemail.Threaded) error
	Translator(lang string) (brandmail.Translate, string)
	SenderAddress(ctx context.Context) string
}

// Logger takes the service's log lines.
type Logger interface {
	Info(args ...any)
	Warn(args ...any)
	Error(args ...any)
}

// Options configure a Service.
type Options struct {
	DB *store.DB
	// Box seals the mailboxes' passwords; nil: none can be stored.
	Box     *integrations.Box
	Tickets Tickets
	Mail    Mailer
	// Dial connects to a mailbox; nil is IMAP through the default guard.
	Dial Dialer
	// Lease reports whether this instance polls; nil always does.
	Lease  func() bool
	Logger Logger
	Now    func() time.Time
	// Every is the time between two polls (default one minute).
	Every time.Duration
	// PerHour is what one mailbox takes in within an hour; a zero member
	// has its default (DefaultPerHour).
	PerHour PerHour
}

// PerHour is what one mailbox takes in within an hour, from all senders
// together.
type PerHour struct {
	// Confirmations is up to how many new tickets are confirmed by mail.
	Confirmations int
	// Tickets and Bytes are how many tickets its mails open and how large
	// the mails it reads are together. What comes after stays unread in the
	// mailbox and is taken when there is room again.
	Tickets int
	Bytes   int64
}

// DefaultPerHour are the limits of a mailbox.
var DefaultPerHour = PerHour{Confirmations: 50, Tickets: 200, Bytes: 1_000_000_000}

// errFull ends a poll whose mailbox took in what it takes within an hour.
var errFull = errors.New("the mailbox took in as much as it takes within an hour; the other mails wait there and are read later")

// The limits of the intake.
const (
	// MaxPerSenderHour is how many mails one address may send in an hour.
	// What comes after is left alone and not answered, which also ends a
	// loop with another system that none of the checks caught.
	MaxPerSenderHour = 20
	// MaxMailSize is the largest mail that is fetched.
	MaxMailSize = 40_000_000
	// batch is how many mails one poll takes.
	batch = 50
	// ignoredKept is how long the log keeps mails that did not reach a
	// ticket.
	ignoredKept = 30 * 24 * time.Hour
)

// Service reads the mailboxes and sends the mails about their tickets.
type Service struct {
	o Options

	mu      sync.Mutex
	polling map[string]bool
	// last is the time of the newest row of the log this instance wrote
	last int64
	// read is the size of the mails read within the last hour, by mailbox
	read map[string][]readMail
}

// readMail is a mail that was read, for PerHour.Bytes.
type readMail struct {
	at   time.Time
	size int64
}

// full reports whether a mailbox took in what it takes within an hour.
func (s *Service) full(ctx context.Context, mailbox string) (bool, error) {
	since := s.o.Now().Add(-time.Hour)
	opened, err := openedSince(ctx, s.o.DB, mailbox, since)
	if err != nil || opened >= s.o.PerHour.Tickets {
		return err == nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum int64
	s.read[mailbox] = slices.DeleteFunc(s.read[mailbox], func(r readMail) bool { return r.at.Before(since) })
	for _, r := range s.read[mailbox] {
		sum += r.size
	}
	return sum >= s.o.PerHour.Bytes, nil
}

// noteRead counts a mail that was read.
func (s *Service) noteRead(mailbox string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read[mailbox] = append(s.read[mailbox], readMail{at: s.o.Now(), size: size})
}

// tick is the time for a row of the log: never the same twice, so the
// mails of a conversation keep the order they were handled in.
func (s *Service) tick() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now().UnixMilli()
	if now <= s.last {
		now = s.last + 1
	}
	s.last = now
	return time.UnixMilli(now)
}

// New makes the service. Call Ensure on the database first.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Every <= 0 {
		o.Every = time.Minute
	}
	if o.Dial == nil {
		o.Dial = DialIMAP(nil)
	}
	if o.PerHour.Confirmations <= 0 {
		o.PerHour.Confirmations = DefaultPerHour.Confirmations
	}
	if o.PerHour.Tickets <= 0 {
		o.PerHour.Tickets = DefaultPerHour.Tickets
	}
	if o.PerHour.Bytes <= 0 {
		o.PerHour.Bytes = DefaultPerHour.Bytes
	}
	return &Service{o: o, polling: map[string]bool{}, read: map[string][]readMail{}}
}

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

// say is a text of the console's default language with its {name}
// placeholders filled; fallback when the language files lack the key.
func (s *Service) say(key, fallback string, vars map[string]any) string {
	if s.o.Mail != nil {
		if t, _ := s.o.Mail.Translator(""); t != nil {
			if text := t(key, vars); text != "" && text != key {
				return text
			}
		}
	}
	for k, v := range vars {
		if str, ok := v.(string); ok {
			fallback = strings.ReplaceAll(fallback, "{"+k+"}", str)
		}
	}
	return fallback
}

// InvalidError is a refused setting of a mailbox.
type InvalidError struct {
	Field   string
	Message string
}

func (e *InvalidError) Error() string { return e.Message }

func invalid(field, msg string) error { return &InvalidError{Field: field, Message: msg} }

// IsInvalid reports whether err is a refused setting.
func IsInvalid(err error) (*InvalidError, bool) {
	var e *InvalidError
	ok := errors.As(err, &e)
	return e, ok
}

// Input is what a mailbox is made or changed from; a nil member stays as
// it is (on create: its default).
type Input struct {
	Name      *string `json:"name"`
	Address   *string `json:"address"`
	Host      *string `json:"host"`
	Port      *int    `json:"port"`
	Security  *string `json:"security"`
	TLSVerify *bool   `json:"tls_verify"`
	Username  *string `json:"username"`
	// Password: the mask (integrations.Mask) keeps the stored one.
	Password *string `json:"password"`
	Folder   *string `json:"folder"`
	Enabled  *bool   `json:"enabled"`
	Confirm  *bool   `json:"confirm"`
	Priority *string `json:"priority"`
	Category *string `json:"category"`
}

// View is a mailbox as the routes answer it: the password masked.
type View struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Address   string `json:"address"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Security  string `json:"security"`
	TLSVerify bool   `json:"tls_verify"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	Folder    string `json:"folder"`
	Enabled   bool   `json:"enabled"`
	Confirm   bool   `json:"confirm"`
	Priority  string `json:"priority"`
	Category  string `json:"category"`
	// LastPollAt and LastOKAt are null before the first poll.
	LastPollAt httpx.MilliTime `json:"last_poll_at"`
	LastOKAt   httpx.MilliTime `json:"last_ok_at"`
	LastError  string          `json:"last_error"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  httpx.MilliTime `json:"created_at"`
	UpdatedAt  httpx.MilliTime `json:"updated_at"`
}

// ViewOf is the mailbox as it is answered.
func ViewOf(m *Mailbox) View {
	return View{
		ID: m.ID, Name: m.Name, Address: m.Address, Host: m.Host, Port: m.Port, Security: m.Security, TLSVerify: m.TLSVerify,
		Username: m.Username, Password: integrations.Masked(m.PasswordSealed), Folder: m.Folder, Enabled: m.Enabled,
		Confirm: m.Confirm, Priority: m.Priority, Category: m.Category, LastPollAt: httpx.MilliTime(m.LastPollMS),
		LastOKAt: httpx.MilliTime(m.LastOKMS), LastError: m.LastError, CreatedBy: m.CreatedBy, CreatedAt: httpx.MilliTime(m.CreatedMS),
		UpdatedAt: httpx.MilliTime(m.UpdatedMS),
	}
}

var (
	priorities = []string{"low", "medium", "high", "critical"}
	categories = []string{"general", "hardware", "software", "network", "access", "other"}
)

func oneOf(v string, all []string) bool {
	for _, a := range all {
		if a == v {
			return true
		}
	}
	return false
}

// plainAddress reads one mail address without a name.
func plainAddress(v string) (string, bool) {
	v = strings.TrimSpace(v)
	a, err := mail.ParseAddress(v)
	if err != nil || a.Name != "" || !strings.EqualFold(a.Address, v) || len(v) > 254 || !strings.Contains(v[strings.LastIndexByte(v, '@')+1:], ".") {
		return "", false
	}
	return strings.ToLower(v), true
}

// apply puts the input on the mailbox and checks the result. It reports
// the changed fields by name; the password as "password", never its
// value.
func (s *Service) apply(m *Mailbox, in Input) ([]string, error) {
	var changed []string
	text := func(field string, dst *string, src *string, max int, required bool) error {
		if src == nil {
			return nil
		}
		v := strings.TrimSpace(*src)
		if strings.ContainsAny(v, "\r\n\x00") || len([]rune(v)) > max {
			return invalid(field, "The "+field+" is not valid.")
		}
		if required && v == "" {
			return invalid(field, "The "+field+" is required.")
		}
		if v != *dst {
			*dst = v
			changed = append(changed, field)
		}
		return nil
	}
	flag := func(field string, dst *bool, src *bool) {
		if src != nil && *src != *dst {
			*dst = *src
			changed = append(changed, field)
		}
	}
	before := *m
	if err := text("name", &m.Name, in.Name, 100, true); err != nil {
		return nil, err
	}
	if in.Address != nil {
		addr, ok := plainAddress(*in.Address)
		if !ok {
			return nil, invalid("address", "The address is not a mail address.")
		}
		if addr != m.Address {
			m.Address = addr
			changed = append(changed, "address")
		}
	}
	if err := text("host", &m.Host, in.Host, 253, true); err != nil {
		return nil, err
	}
	if strings.ContainsAny(m.Host, " /@[]") || (strings.Contains(m.Host, ":") && net.ParseIP(m.Host) == nil) {
		return nil, invalid("host", "The host is a host name or an address, without a port.")
	}
	if in.Security != nil && *in.Security != m.Security {
		if *in.Security != SecurityTLS && *in.Security != SecurityStartTLS {
			return nil, invalid("security", "The security is tls or starttls.")
		}
		m.Security = *in.Security
		changed = append(changed, "security")
	}
	if in.Port != nil && *in.Port != m.Port {
		m.Port = *in.Port
		changed = append(changed, "port")
	}
	if m.Port == 0 {
		m.Port = 993
		if m.Security == SecurityStartTLS {
			m.Port = 143
		}
	}
	if m.Port < 1 || m.Port > 65535 {
		return nil, invalid("port", "The port is a number from 1 to 65535.")
	}
	flag("tls_verify", &m.TLSVerify, in.TLSVerify)
	if err := text("username", &m.Username, in.Username, 320, true); err != nil {
		return nil, err
	}
	if err := text("folder", &m.Folder, in.Folder, 200, false); err != nil {
		return nil, err
	}
	if m.Folder == "" {
		m.Folder = "INBOX"
	}
	flag("enabled", &m.Enabled, in.Enabled)
	flag("confirm", &m.Confirm, in.Confirm)
	if in.Priority != nil && *in.Priority != m.Priority {
		if !oneOf(*in.Priority, priorities) {
			return nil, invalid("priority", "Invalid priority. Valid: "+strings.Join(priorities, ", "))
		}
		m.Priority = *in.Priority
		changed = append(changed, "priority")
	}
	if in.Category != nil && *in.Category != m.Category {
		if !oneOf(*in.Category, categories) {
			return nil, invalid("category", "Invalid category. Valid: "+strings.Join(categories, ", "))
		}
		m.Category = *in.Category
		changed = append(changed, "category")
	}
	// The stored password goes only to the server and the account it was
	// given for, with the certificate checked as before
	given := in.Password != nil && !integrations.Keep(*in.Password)
	switch {
	case given || before.PasswordSealed == "":
	case !strings.EqualFold(before.Host, m.Host) || before.Port != m.Port || before.Username != m.Username:
		return nil, invalid("password", "The password is required when the host, port or username changes.")
	case before.TLSVerify && !m.TLSVerify:
		return nil, invalid("password", "The password is required when the certificate check is turned off.")
	}
	if given {
		if *in.Password == "" || len(*in.Password) > 1000 || strings.ContainsAny(*in.Password, "\r\n\x00") {
			return nil, invalid("password", "The password is required.")
		}
		if s.o.Box == nil {
			return nil, integrations.ErrNoKey
		}
		sealed, err := s.o.Box.Seal("mailintake", m.ID, "password", *in.Password)
		if err != nil {
			return nil, err
		}
		m.PasswordSealed = sealed
		changed = append(changed, "password")
	}
	for _, required := range []struct{ field, value string }{
		{"name", m.Name}, {"address", m.Address}, {"host", m.Host}, {"username", m.Username}, {"password", m.PasswordSealed},
	} {
		if required.value == "" {
			return nil, invalid(required.field, "The "+required.field+" is required.")
		}
	}
	if err := integrations.DefaultGuard.CheckHost(m.Host); err != nil {
		return nil, invalid("host", err.Error())
	}
	// Another folder or another account is another row of UIDs: read it
	// from its end
	if before.ID != "" && (before.Host != m.Host || before.Username != m.Username || before.Folder != m.Folder) {
		m.UIDValidity, m.LastUID = 0, 0
	}
	return changed, nil
}

// Mailboxes lists the mailboxes, oldest first.
func (s *Service) Mailboxes(ctx context.Context) ([]*Mailbox, error) {
	return listMailboxes(ctx, s.o.DB)
}

// Mailbox loads one; ErrNotFound when it is not there.
func (s *Service) Mailbox(ctx context.Context, id string) (*Mailbox, error) {
	return loadMailbox(ctx, s.o.DB, id)
}

// Create makes a mailbox. It is read from the mails that arrive after
// its first poll: what is in the folder before stays there.
func (s *Service) Create(ctx context.Context, in Input, by string) (*Mailbox, error) {
	now := s.o.Now().UnixMilli()
	m := &Mailbox{
		ID: "mbx_" + uuid.NewString(), Security: SecurityTLS, TLSVerify: true, Folder: "INBOX", Enabled: true, Confirm: true,
		Priority: "medium", Category: "general", CreatedBy: by, CreatedMS: now, UpdatedMS: now,
	}
	if _, err := s.apply(m, in); err != nil {
		return nil, err
	}
	if err := s.notTwice(ctx, m); err != nil {
		return nil, err
	}
	if err := insertMailbox(ctx, s.o.DB, m); err != nil {
		return nil, err
	}
	return m, nil
}

// notTwice refuses a mailbox that reads the folder of an account another
// mailbox already reads: each would open a ticket for the same mail, as
// a mail is read once per mailbox.
func (s *Service) notTwice(ctx context.Context, m *Mailbox) error {
	all, err := listMailboxes(ctx, s.o.DB)
	if err != nil {
		return err
	}
	for _, other := range all {
		if other.ID != m.ID && strings.EqualFold(other.Host, m.Host) && strings.EqualFold(other.Username, m.Username) && sameFolder(other.Folder, m.Folder) {
			return invalid("folder", "Another mailbox ("+other.Name+") already reads this folder of this account.")
		}
	}
	return nil
}

// sameFolder reports whether two folder names name one IMAP folder: INBOX
// in any letter case, any other name as it is written.
func sameFolder(a, b string) bool {
	if strings.EqualFold(a, "INBOX") || strings.EqualFold(b, "INBOX") {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Update changes a mailbox and answers the changed fields' names.
func (s *Service) Update(ctx context.Context, id string, in Input) (*Mailbox, []string, error) {
	m, err := loadMailbox(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	changed, err := s.apply(m, in)
	if err != nil {
		return nil, nil, err
	}
	if len(changed) == 0 {
		return m, nil, nil
	}
	if err := s.notTwice(ctx, m); err != nil {
		return nil, nil, err
	}
	m.UpdatedMS = s.o.Now().UnixMilli()
	if err := updateMailbox(ctx, s.o.DB, m); err != nil {
		return nil, nil, err
	}
	return m, changed, nil
}

// Delete removes a mailbox. Its tickets stay; they are answered by mail
// no longer. The log of its mails stays too, so a late reply still finds
// its ticket.
func (s *Service) Delete(ctx context.Context, id string) (*Mailbox, error) {
	m, err := loadMailbox(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	if _, err := s.o.DB.Exec(ctx, `DELETE FROM mailintake_mailboxes WHERE id = ?`, id); err != nil {
		return nil, err
	}
	_, _ = s.o.DB.Exec(ctx, `DELETE FROM mailintake_tickets WHERE mailbox_id = ?`, id)
	return m, nil
}

// Log lists the newest mails a mailbox read and sent, limit at most.
func (s *Service) Log(ctx context.Context, mailbox string, limit int) ([]*Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.o.DB.Query(ctx, `SELECT `+messageColumns+` FROM mailintake_messages WHERE mailbox_id = ? AND outcome <> ?
		ORDER BY created_ms DESC, id DESC LIMIT ?`, mailbox, outcomeWorking, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Service) password(m *Mailbox) (string, error) {
	if s.o.Box == nil {
		return "", integrations.ErrNoKey
	}
	return s.o.Box.Open("mailintake", m.ID, "password", m.PasswordSealed)
}

// Checked is the answer of a connection test.
type Checked struct {
	OK bool `json:"ok"`
	// Error says what failed, in the mail server's words.
	Error string `json:"error,omitempty"`
	// Messages is the number of mails in the folder.
	Messages uint32 `json:"messages"`
}

// Test connects to the mailbox, signs in and opens the folder.
func (s *Service) Test(ctx context.Context, id string) (Checked, error) {
	m, err := loadMailbox(ctx, s.o.DB, id)
	if err != nil {
		return Checked{}, err
	}
	password, err := s.password(m)
	if err != nil {
		return Checked{Error: "The stored password can't be read. Enter it again."}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	sess, err := s.o.Dial(ctx, m, password)
	if err != nil {
		return Checked{Error: failure(err)}, nil
	}
	defer sess.Close()
	folder, err := sess.Open(m.Folder)
	if err != nil {
		return Checked{Error: failure(err)}, nil
	}
	return Checked{OK: true, Messages: folder.Messages}, nil
}

// failure is an error as the console shows it: one line, clipped.
func failure(err error) string {
	return clip(oneLine(err.Error()), 300)
}

// Result counts what a poll did.
type Result struct {
	// Started says the poll only noted where the folder ends: the first
	// poll of a mailbox, or the first after its folder was rebuilt.
	Started  bool `json:"started"`
	Tickets  int  `json:"tickets"`
	Comments int  `json:"comments"`
	Ignored  int  `json:"ignored"`
	Failed   int  `json:"failed"`
}

// ErrBusy says the mailbox is being read right now.
var ErrBusy = errors.New("mail intake: the mailbox is being read")

// Poll reads the new mails of a mailbox once and notes how it went.
func (s *Service) Poll(ctx context.Context, id string) (Result, error) {
	s.mu.Lock()
	if s.polling[id] {
		s.mu.Unlock()
		return Result{}, ErrBusy
	}
	s.polling[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.polling, id)
		s.mu.Unlock()
	}()

	m, err := loadMailbox(ctx, s.o.DB, id)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	res, err := s.poll(ctx, m)
	now := s.o.Now().UnixMilli()
	// what happened is noted also when the console is shutting down
	note := context.WithoutCancel(ctx)
	if err != nil {
		_, _ = s.o.DB.Exec(note, `UPDATE mailintake_mailboxes SET last_poll_ms = ?, last_error = ? WHERE id = ?`, now, failure(err), id)
		return res, err
	}
	_, _ = s.o.DB.Exec(note, `UPDATE mailintake_mailboxes SET last_poll_ms = ?, last_ok_ms = ?, last_error = '' WHERE id = ?`, now, now, id)
	return res, nil
}

func (s *Service) setRead(ctx context.Context, m *Mailbox, validity, uid uint32) error {
	m.UIDValidity, m.LastUID = validity, uid
	_, err := s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE mailintake_mailboxes SET uid_validity = ?, last_uid = ? WHERE id = ?`,
		int64(validity), int64(uid), m.ID)
	return err
}

func (s *Service) poll(ctx context.Context, m *Mailbox) (Result, error) {
	var res Result
	password, err := s.password(m)
	if err != nil {
		return res, errors.New("the stored password can't be read; enter it again")
	}
	sess, err := s.o.Dial(ctx, m, password)
	if err != nil {
		return res, err
	}
	defer sess.Close()
	folder, err := sess.Open(m.Folder)
	if err != nil {
		return res, err
	}
	if m.UIDValidity == 0 || folder.UIDValidity != m.UIDValidity {
		// The first look, or the mail server numbered the folder anew:
		// start at its end. Old mail opens no tickets.
		if m.UIDValidity != 0 {
			s.logInfo("Mailbox " + m.Name + ": the folder was rebuilt on the mail server, reading from its end")
		}
		last := uint32(0)
		if folder.UIDNext > 0 {
			last = folder.UIDNext - 1
		}
		res.Started = true
		return res, s.setRead(ctx, m, folder.UIDValidity, last)
	}
	listed, err := sess.List(m.LastUID, batch)
	if err != nil {
		return res, err
	}
	var seen []uint32
	defer func() {
		if len(seen) > 0 {
			_ = sess.Seen(seen)
		}
	}()
	for _, l := range listed {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if l.Size > MaxMailSize {
			row := &Message{ID: "msg_" + uuid.NewString(), MailboxID: m.ID, Direction: In, UID: int64(l.UID),
				MessageID: "<" + itoa(int64(m.UIDValidity)) + "." + itoa(int64(l.UID)) + "@too-large>",
				Outcome:   OutcomeIgnored, Reason: ReasonTooLarge}
			_ = record(ctx, s.o.DB, row, s.tick())
			res.Ignored++
		} else {
			if full, err := s.full(ctx, m.ID); err != nil {
				return res, err
			} else if full {
				return res, errFull
			}
			raw, err := sess.Fetch(l.UID)
			if err != nil && !errors.Is(err, errGone) {
				return res, err
			}
			if err == nil {
				s.noteRead(m.ID, int64(len(raw)))
				err := s.take(ctx, m, l.UID, raw, &res)
				if errors.Is(err, errInWork) {
					s.logInfo("Mailbox " + m.Name + ": a mail is still being worked on, reading on at the next poll")
					return res, nil
				}
				if err != nil {
					return res, err
				}
				seen = append(seen, l.UID)
			}
		}
		if err := s.setRead(ctx, m, m.UIDValidity, l.UID); err != nil {
			return res, err
		}
	}
	return res, nil
}

// Origin is the origin of the events of what a mailbox's mails do.
func Origin(mailbox string) string { return "mail:" + mailbox }

// FromMail reports whether an event's origin is a mail, and of which
// mailbox.
func FromMail(origin string) (mailbox string, ok bool) {
	return strings.CutPrefix(origin, "mail:")
}

// take makes a ticket or a comment of one mail, or leaves it alone, and
// writes its row of the log. An error means the mail is tried again by
// the next poll.
func (s *Service) take(ctx context.Context, m *Mailbox, uid uint32, raw []byte, res *Result) error {
	now := s.tick()
	row := &Message{ID: "msg_" + uuid.NewString(), MailboxID: m.ID, Direction: In, UID: int64(uid)}
	p, err := Parse(raw)
	if err != nil {
		row.MessageID = "<" + itoa(int64(m.UIDValidity)) + "." + itoa(int64(uid)) + "@unreadable>"
		row.Outcome, row.Reason = OutcomeFailed, ReasonUnreadable
		res.Failed++
		return record(ctx, s.o.DB, row, now)
	}
	row.MessageID, row.Address, row.Subject = p.MessageID, p.FromAddr, p.Subject
	mine, err := claim(ctx, s.o.DB, row, now)
	if err != nil {
		return err
	}
	if !mine {
		// read before (the folder was rebuilt)
		return nil
	}
	// A mail once started is handled to its end, also when the console
	// stops meanwhile, but not past the time another poll takes it over
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workingStale)
	defer cancel()
	ignore := func(reason string) error {
		row.Outcome, row.Reason = OutcomeIgnored, reason
		res.Ignored++
		return finish(ctx, s.o.DB, row)
	}
	if p.FromAddr == "" {
		return ignore(ReasonNoSender)
	}
	if reason := Automatic(p); reason != "" {
		return ignore(reason)
	}
	if s.own(ctx, m, p.FromAddr) {
		return ignore(ReasonOwnMail)
	}
	// The mail's own row counts, so the first MaxPerSenderHour get through
	count, err := mailsFrom(ctx, s.o.DB, p.FromAddr, now.Add(-time.Hour))
	if err != nil {
		release(ctx, s.o.DB, row)
		return err
	}
	if count > MaxPerSenderHour {
		return ignore(ReasonRateLimited)
	}

	name := p.FromName
	if name == "" {
		name = p.FromAddr
	}
	name = clip(name, 200)
	t, bySubject, err := s.ticketFor(ctx, p)
	if err != nil {
		release(ctx, s.o.DB, row)
		return err
	}
	if t != nil {
		body := WithoutQuote(p.Text)
		if body == "" {
			body = s.say("mailintake.no_text", "(no text)", nil)
		}
		body = s.withDropped(body, p)
		if bySubject {
			body = s.say("mailintake.by_subject_only", "Added by the ticket number in the subject. The sender's address was not checked.", nil) + "\n\n" + body
		}
		comment, _, err := s.o.Tickets.Reply(ctx, Reply{TicketID: t.ID, Author: name, Email: p.FromAddr, Body: body, Origin: Origin(m.ID),
			Linked: func(ctx context.Context, id int64) error {
				row.Outcome, row.TicketID, row.CommentID = OutcomeComment, t.ID, id
				return finish(ctx, s.o.DB, row)
			},
		})
		if err != nil {
			release(ctx, s.o.DB, row)
			return err
		}
		s.attach(ctx, t.ID, comment, name, p)
		res.Comments++
		return nil
	}

	title := Title(p.Subject, p.Text)
	if title == "" {
		title = s.say("mailintake.no_subject", "(no subject)", nil)
	}
	id, err := s.o.Tickets.Open(ctx, NewTicket{
		Title: title, Description: s.withDropped(p.Text, p), Reporter: name, Email: p.FromAddr,
		Priority: m.Priority, Category: m.Category, Origin: Origin(m.ID),
		Linked: func(ctx context.Context, id int64) error {
			// before the ticket's event goes out: the confirmation finds
			// the mailbox and the mail it answers
			if err := linkTicket(ctx, s.o.DB, id, m.ID, now); err != nil {
				return err
			}
			row.Outcome, row.TicketID = OutcomeTicket, id
			return finish(ctx, s.o.DB, row)
		},
	})
	if err != nil {
		release(ctx, s.o.DB, row)
		return err
	}
	s.attach(ctx, id, 0, name, p)
	res.Tickets++
	return nil
}

// own reports whether a mail comes from the server itself: from the
// address of one of its mailboxes or from the address its mails come
// from.
func (s *Service) own(ctx context.Context, m *Mailbox, from string) bool {
	if strings.EqualFold(from, m.Address) {
		return true
	}
	if s.o.Mail != nil && strings.EqualFold(from, s.o.Mail.SenderAddress(ctx)) {
		return true
	}
	if all, err := listMailboxes(ctx, s.o.DB); err == nil {
		for _, other := range all {
			if strings.EqualFold(from, other.Address) {
				return true
			}
		}
	}
	return false
}

// ticketFor is the ticket a mail answers, nil for a mail that opens one.
// The mails it names in In-Reply-To and References count first: a mail
// that answers a mail of a ticket belongs to it, whoever sends it. A
// number in the subject ("[#12]") counts from the address the ticket is
// from, while the ticket is open and unless a mail server's verdict on the
// sender is dmarc=fail; bySubject says that the number alone ties the mail
// to the ticket. Any other mail opens a ticket of its own.
func (s *Service) ticketFor(ctx context.Context, p *Parsed) (t *Ticket, bySubject bool, err error) {
	named := append(append([]string{}, p.References...), p.InReplyTo...)
	id, err := ticketOfMessages(ctx, s.o.DB, named)
	if err != nil {
		return nil, false, err
	}
	if id > 0 {
		t, err := s.o.Tickets.Find(ctx, id)
		if err != nil || t != nil {
			return t, false, err
		}
	}
	if n := SubjectTicket(p.Subject); n > 0 && !FalseSender(p) {
		t, err := s.o.Tickets.Find(ctx, n)
		if err != nil {
			return nil, false, err
		}
		if t != nil && t.Email != "" && strings.EqualFold(t.Email, p.FromAddr) && t.Status != "resolved" && t.Status != "closed" {
			return t, true, nil
		}
	}
	return nil, false, nil
}

// withDropped adds a line that names the files of the mail that were not
// kept.
func (s *Service) withDropped(text string, p *Parsed) string {
	if len(p.Dropped) == 0 {
		return text
	}
	note := s.say("mailintake.files_not_kept", "Files of the mail that were not kept (too large, or more than 10): {names}",
		map[string]any{"names": clip(strings.Join(p.Dropped, ", "), 500)})
	return strings.TrimSpace(text + "\n\n" + note)
}

// attach keeps the mail's files with the ticket. A file that can't be
// kept is logged; the ticket or comment stands.
func (s *Service) attach(ctx context.Context, ticket, comment int64, by string, p *Parsed) {
	for _, f := range p.Files {
		if err := s.o.Tickets.Attach(ctx, ticket, comment, by, f); err != nil {
			s.logError("A file of a mail for ticket #"+itoa(ticket)+" was not kept:", err)
		}
	}
}

// PollAll reads every mailbox that is switched on.
func (s *Service) PollAll(ctx context.Context) {
	all, err := listMailboxes(ctx, s.o.DB)
	if err != nil {
		s.logError("Listing the mailboxes:", err)
		return
	}
	for _, m := range all {
		if !m.Enabled || ctx.Err() != nil {
			continue
		}
		res, err := s.Poll(ctx, m.ID)
		switch {
		case errors.Is(err, ErrBusy):
		case err != nil:
			s.logError("Mailbox "+m.Name+":", failure(err))
		case res.Tickets+res.Comments+res.Ignored+res.Failed > 0:
			s.logInfo("Mailbox " + m.Name + ": " + itoa(int64(res.Tickets)) + " new tickets, " + itoa(int64(res.Comments)) +
				" replies, " + itoa(int64(res.Ignored)) + " left alone, " + itoa(int64(res.Failed)) + " unreadable")
		}
	}
}

// Run polls the mailboxes until ctx ends, on the instance that holds the
// lease.
func (s *Service) Run(ctx context.Context) {
	first := time.NewTimer(15 * time.Second)
	defer first.Stop()
	tick := time.NewTicker(s.o.Every)
	defer tick.Stop()
	lastPrune := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-tick.C:
		}
		if s.o.Lease != nil && !s.o.Lease() {
			continue
		}
		s.PollAll(ctx)
		if now := s.o.Now(); now.Sub(lastPrune) > time.Hour {
			lastPrune = now
			s.Prune(ctx)
		}
	}
}

// Prune deletes the log's rows of mails that reached no ticket once they
// are older than 30 days. Mails of tickets stay: replies are matched
// against them.
//
// It runs every hour, also without a mailbox, and usually finds nothing:
// a read connection looks first, so the console's one write connection on
// SQLite isn't taken for a delete of nothing.
func (s *Service) Prune(ctx context.Context) {
	const old = ` FROM mailintake_messages WHERE ticket_id = 0 AND created_ms < ?`
	cut := s.o.Now().Add(-ignoredKept).UnixMilli()
	if found, err := s.o.DB.WorthWriting(ctx, `SELECT 1`+old+` LIMIT 1`, cut); err != nil || !found {
		return
	}
	_, _ = s.o.DB.Exec(ctx, `DELETE`+old, cut)
}
