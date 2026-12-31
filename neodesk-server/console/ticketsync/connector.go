package ticketsync

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxAttachmentSize is the largest ticket attachment synced in either
// direction: 25 MB, matching the tickets package limit.
const MaxAttachmentSize = 25_000_000

// MaxDeliveryFiles is how large the files sent with one ticket or comment
// are together: 30 MB, what a computer or a mail brings at once.
const MaxDeliveryFiles = 30_000_000

// ErrWebhookUnauthorized reports a missing, invalid or unknown webhook
// signature.
var ErrWebhookUnauthorized = errors.New("ticketsync: webhook signature invalid or missing")

// ErrRetryable reports a temporary failure in an external system.
type ErrRetryable struct {
	Status     int
	Message    string
	Excerpt    string
	RetryAfter time.Duration
}

func (e *ErrRetryable) Error() string { return e.Message }

// ErrPermanent reports a refusal from an external system that retrying
// will not fix. Disable marks a 410 Gone response.
type ErrPermanent struct {
	Status  int
	Message string
	Excerpt string
	Disable bool
	// TooLarge marks an answer larger than the connector reads.
	TooLarge bool
}

func (e *ErrPermanent) Error() string { return e.Message }

// ofTheSystem reports whether an error may say something about the external
// system or the token and not about the one ticket or file asked for: no
// answer, 429, 5xx, 401, 403 and 410.
func ofTheSystem(err error) bool {
	var later *ErrRetryable
	if errors.As(err, &later) {
		return true
	}
	var refused *ErrPermanent
	if !errors.As(err, &refused) {
		return false
	}
	switch refused.Status {
	case 0, http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired, http.StatusRequestTimeout, http.StatusGone:
		return true
	}
	return false
}

// Valid local ticket values used when validating reverse mappings.
var (
	LocalStatuses   = []string{"open", "in_progress", "resolved", "closed"}
	LocalPriorities = []string{"low", "medium", "high", "critical"}
	InternalModes   = []string{InternalKeep, InternalOff}
)

// Internal note modes: an internal note stays internal on the other side, or
// isn't sent and taken at all. No mode makes one public.
const (
	InternalKeep = "internal"
	InternalOff  = "off"
)

// Mapping translates statuses, priorities, assignees and internal notes
// between NeoDesk and an external ticket system.
type Mapping struct {
	StatusToRemote       map[string]string `json:"status_to_remote"`
	StatusFromRemote     map[string]string `json:"status_from_remote"`
	PriorityToRemote     map[string]string `json:"priority_to_remote"`
	PriorityFromRemote   map[string]string `json:"priority_from_remote"`
	AssigneeMap          map[string]string `json:"assignee_map"`
	MatchAssigneeByEmail bool              `json:"match_assignee_by_email"`
	InternalNotes        string            `json:"internal_notes"`
}

func (m Mapping) clone() Mapping {
	return Mapping{
		StatusToRemote:       copyStringMap(m.StatusToRemote),
		StatusFromRemote:     copyStringMap(m.StatusFromRemote),
		PriorityToRemote:     copyStringMap(m.PriorityToRemote),
		PriorityFromRemote:   copyStringMap(m.PriorityFromRemote),
		AssigneeMap:          copyStringMap(m.AssigneeMap),
		MatchAssigneeByEmail: m.MatchAssigneeByEmail,
		InternalNotes:        m.InternalNotes,
	}
}

func copyStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// RemoteStatus maps a NeoDesk ticket status to the external system's name.
func (m Mapping) RemoteStatus(local string) string {
	return lookupCaseInsensitive(m.StatusToRemote, local)
}

// LocalStatus maps an external ticket status to a NeoDesk status.
func (m Mapping) LocalStatus(remote string) string {
	return lookupCaseInsensitive(m.StatusFromRemote, remote)
}

// RemotePriority maps a NeoDesk ticket priority to the external system's name.
func (m Mapping) RemotePriority(local string) string {
	return lookupCaseInsensitive(m.PriorityToRemote, local)
}

// LocalPriority maps an external ticket priority to a NeoDesk priority.
func (m Mapping) LocalPriority(remote string) string {
	return lookupCaseInsensitive(m.PriorityFromRemote, remote)
}

// RemoteAssignee returns the explicitly mapped external agent identifier
// (email or login) for a NeoDesk username, or "".
func (m Mapping) RemoteAssignee(username string) string {
	if username == "" {
		return ""
	}
	if v, ok := m.AssigneeMap[username]; ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return lookupCaseInsensitive(m.AssigneeMap, username)
}

// LocalAssignee returns the explicitly mapped NeoDesk username for an
// external agent identifier (email or login), or "".
func (m Mapping) LocalAssignee(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return ""
	}
	for user, ext := range m.AssigneeMap {
		if strings.EqualFold(strings.TrimSpace(ext), remote) {
			return user
		}
	}
	return ""
}

func lookupCaseInsensitive(m map[string]string, key string) string {
	key = strings.TrimSpace(key)
	if key == "" || len(m) == 0 {
		return ""
	}
	if v, ok := m[key]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range m {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ExternalLink is shown on a NeoDesk ticket detail response.
type ExternalLink struct {
	ConnectionID   string `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	Kind           string `json:"kind"`
	RemoteID       string `json:"remote_id"`
	RemoteNumber   string `json:"remote_number,omitempty"`
	RemoteURL      string `json:"remote_url"`
}

// ConnectorInfo describes a registered ticket sync connector and its defaults.
type ConnectorInfo struct {
	Kind            string         `json:"kind"`
	Label           string         `json:"label"`
	SecretKeys      []string       `json:"secret_keys"`
	DefaultSettings map[string]any `json:"default_settings"`
	DefaultMapping  Mapping        `json:"default_mapping"`
	SupportsWebhook bool           `json:"supports_webhook"`
}

// TestResult is the outcome of testing a connection against its remote API.
type TestResult struct {
	OK         bool     `json:"ok"`
	Error      string   `json:"error,omitempty"`
	User       string   `json:"user,omitempty"`
	Groups     []string `json:"groups,omitempty"`
	GroupFound bool     `json:"group_found,omitempty"`
	Warning    string   `json:"warning,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// DiscoveryOption is a selectable option loaded from an external system.
type DiscoveryOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

// Discovery holds remote metadata used to populate mapping forms.
type Discovery struct {
	Groups     []DiscoveryOption `json:"groups"`
	States     []DiscoveryOption `json:"states"`
	Priorities []DiscoveryOption `json:"priorities"`
	Agents     []DiscoveryOption `json:"agents"`
	Warning    string            `json:"warning,omitempty"`
}

// ClientContext passes a connection, its opened secrets and its guarded
// HTTP client to connector operations.
type ClientContext struct {
	Connection *Connection
	Secrets    map[string]string
	HTTP       *http.Client
}

// AttachmentData is an attachment moving between NeoDesk and an external system.
type AttachmentData struct {
	LocalID  int64
	RemoteID string
	Name     string
	Type     string
	Data     []byte
}

// CreateTicketRequest creates a ticket in the external system.
type CreateTicketRequest struct {
	LocalID        int64
	LocalURL       string
	Title          string
	Description    string
	Status         string
	Priority       string
	Category       string
	DeviceID       string
	DeviceName     string
	Reporter       string
	RequesterEmail string
	Creator        string
	CreatorEmail   string
	AssignedTo     string
	AssigneeEmail  string
	Attachments    []AttachmentData
}

// RemoteTicket is the ticket created in the external system.
type RemoteTicket struct {
	RemoteID               string
	RemoteNumber           string
	RemoteURL              string
	InitialRemoteCommentID string
	State                  string
	Priority               string
	Owner                  string
	Title                  string
	Attachments            []SyncedAttachmentRef
}

// SyncedAttachmentRef links a local attachment ID to the remote ID created.
type SyncedAttachmentRef struct {
	LocalID  int64
	RemoteID string
}

// UpdateTicketRequest updates mapped fields on a linked remote ticket.
// Nil fields are left unchanged; an empty non-nil AssignedTo unassigns.
type UpdateTicketRequest struct {
	Title         *string
	Status        *string
	Priority      *string
	AssignedTo    *string
	AssigneeEmail string
}

// RemoteTicketState reports the remote state values after an update.
type RemoteTicketState struct {
	State    string
	Priority string
	// Owner is the owner that was set; "" when the external system has no
	// agent for the one asked for, and its owner stayed
	Owner string
	Title string
	// UpdatedAt is the ticket's time after the change
	UpdatedAt string
}

// AddCommentRequest posts a comment/article to a linked remote ticket.
type AddCommentRequest struct {
	Author      string
	Body        string
	Internal    bool
	Attachments []AttachmentData
}

// RemoteComment is the article/comment created on the external ticket.
type RemoteComment struct {
	RemoteCommentID string
	Attachments     []SyncedAttachmentRef
}

// AddAttachmentRequest attaches a file to a linked remote ticket.
type AddAttachmentRequest struct {
	UploadedBy string
	// Internal keeps the file from the customer
	Internal   bool
	Attachment AttachmentData
}

// RemoteAttachment is the remote article and attachment created.
type RemoteAttachment struct {
	RemoteCommentID    string
	RemoteAttachmentID string
}

// RemoteAttachmentMeta describes an attachment on an incoming remote article.
type RemoteAttachmentMeta struct {
	RemoteID string
	Name     string
	Type     string
	Size     int64
}

// RemoteCommentChange is an incoming comment/article from the external system.
type RemoteCommentChange struct {
	RemoteCommentID string
	Author          string
	Body            string
	Internal        bool
	// FromAgent says an agent of the external system wrote it. A comment
	// whose sender is a customer, the system or unknown has false.
	FromAgent bool
	// ByMail says the comment is a mail, and MailedTo whom it went to
	ByMail   bool
	MailedTo []string
	// CreatedAt is when it was written, by the external system's clock
	CreatedAt   string
	Attachments []RemoteAttachmentMeta
}

// RemoteChange is a ticket snapshot and any articles received via webhook
// or polling.
type RemoteChange struct {
	RemoteID     string
	RemoteNumber string
	RemoteURL    string
	Title        string
	// Description is the text of the first public article; "" without one
	Description   string
	Group         string
	State         string
	Priority      string
	Owner         string
	CustomerName  string
	CustomerEmail string
	CreatedAt     string
	UpdatedAt     string
	// Whole says that every article is there, not only the one of an event
	Whole          bool
	HasState       bool
	HasPriority    bool
	HasOwner       bool
	HasTitle       bool
	HasAttachments bool
	// ReadWhole says an event brought a comment without all that says who may
	// see it: the ticket has to be read instead.
	ReadWhole bool
	// TooLarge says the ticket's comments are missing here, because
	// together they are larger than the connector reads.
	TooLarge bool
	Comments []RemoteCommentChange
}

// PollRequest asks for a page of the tickets that changed, the oldest change
// first.
type PollRequest struct {
	// Cursor is where the page before ended, "" for the very first one, which
	// starts at Since. First marks the first page of a poll: it goes back a
	// little, for a change that was saved late.
	Cursor string
	Since  time.Time
	First  bool
	// Links are the linked tickets by their ID in the external system
	Links map[string]Link
	// Waiting are tickets whose next try isn't due: one that didn't change
	// since the cursor is left out
	Waiting map[string]bool
	// ImportNew also asks for tickets that aren't linked and were created
	// after ImportSince
	ImportNew   bool
	ImportSince time.Time
}

// PollPage is what a page brought.
type PollPage struct {
	Changes []RemoteChange
	// Failed are tickets whose articles couldn't be read, with the reason
	Failed map[string]error
	Cursor string
	More   bool
}

// ErrRemoteGone reports a ticket that the external system no longer has.
var ErrRemoteGone = errors.New("the ticket was deleted in the external system")

// WebhookRequest holds the exact raw wire body and headers of an incoming webhook.
type WebhookRequest struct {
	Headers http.Header
	RawBody []byte
}

// Connector defines the contract implemented by each external ticket system.
type Connector interface {
	Kind() string
	Label() string
	SecretKeys() []string
	SupportsWebhook() bool
	DefaultMapping() Mapping
	DefaultSettings() map[string]any
	Validate(c *Connection, secrets map[string]string) error
	Test(ctx context.Context, c *Connection, secrets map[string]string, client *http.Client) (TestResult, error)
	Discover(ctx context.Context, c *Connection, secrets map[string]string, client *http.Client) (Discovery, error)
	CreateTicket(ctx context.Context, c ClientContext, req CreateTicketRequest) (RemoteTicket, error)
	UpdateTicket(ctx context.Context, c ClientContext, remoteID string, req UpdateTicketRequest) (RemoteTicketState, error)
	AddComment(ctx context.Context, c ClientContext, remoteID string, req AddCommentRequest) (RemoteComment, error)
	AddAttachment(ctx context.Context, c ClientContext, remoteID string, req AddAttachmentRequest) (RemoteAttachment, error)
	// VerifyWebhook checks a delivery's signature and nothing else;
	// ErrWebhookUnauthorized when it is missing or wrong.
	VerifyWebhook(c ClientContext, req WebhookRequest) error
	PollChanges(ctx context.Context, c ClientContext, req PollRequest) (PollPage, error)
	// FetchTicket reads one ticket with all its articles; ErrRemoteGone when
	// there is none.
	FetchTicket(ctx context.Context, c ClientContext, remoteID string) (RemoteChange, error)
	ParseWebhook(ctx context.Context, c ClientContext, req WebhookRequest) ([]RemoteChange, error)
	// MadeByNeoDesk reports whether CreateTicket made the ticket, through
	// this connection or another one.
	MadeByNeoDesk(ctx context.Context, c ClientContext, remoteID string) (bool, error)
	DownloadAttachment(ctx context.Context, c ClientContext, remoteTicketID, remoteCommentID, remoteAttachmentID string) (AttachmentData, error)
	TicketURL(c *Connection, remoteID string) string
	// FindTicket looks for the external ticket an earlier CreateTicket made
	// without its answer arriving; nil when there is none.
	FindTicket(ctx context.Context, c ClientContext, req CreateTicketRequest) (*RemoteTicket, error)
	// The texts of the articles the calls above write: an article with such a
	// text is NeoDesk's own.
	TicketText(req CreateTicketRequest) string
	CommentText(req AddCommentRequest) string
	AttachmentText(req AddAttachmentRequest) string
}

var (
	connectorsMu sync.RWMutex
	connectors   = map[string]Connector{}
)

// RegisterConnector registers a ticket sync connector by its Kind().
func RegisterConnector(c Connector) {
	if c == nil || c.Kind() == "" {
		return
	}
	connectorsMu.Lock()
	defer connectorsMu.Unlock()
	connectors[c.Kind()] = c
}

// ConnectorFor returns the registered connector for kind, or nil.
func ConnectorFor(kind string) Connector {
	connectorsMu.RLock()
	defer connectorsMu.RUnlock()
	return connectors[kind]
}

// ConnectorKinds lists all registered connectors sorted by kind.
func ConnectorKinds() []ConnectorInfo {
	connectorsMu.RLock()
	defer connectorsMu.RUnlock()
	out := make([]ConnectorInfo, 0, len(connectors))
	for _, c := range connectors {
		out = append(out, ConnectorInfo{
			Kind:            c.Kind(),
			Label:           c.Label(),
			SecretKeys:      append([]string(nil), c.SecretKeys()...),
			DefaultSettings: cloneAnyMap(c.DefaultSettings()),
			DefaultMapping:  c.DefaultMapping().clone(),
			SupportsWebhook: c.SupportsWebhook(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// LocalTicket is the NeoDesk ticket data ticket sync reads.
type LocalTicket struct {
	ID             int64
	Title          string
	Description    string
	Status         string
	Priority       string
	Category       string
	DeviceID       string
	DeviceName     string
	CreatedBy      string
	AssignedTo     string
	Source         string
	Reporter       string
	RequesterEmail string
}

// NewLocalTicket opens a NeoDesk ticket from an external ticket.
type NewLocalTicket struct {
	Title          string
	Description    string
	Status         string
	Priority       string
	Category       string
	Reporter       string
	RequesterEmail string
	AssignedTo     string
	Origin         string
	Linked         func(ctx context.Context, id int64) error
}

// LocalTicketPatch changes fields on an existing NeoDesk ticket.
type LocalTicketPatch struct {
	Title      *string
	Status     *string
	Priority   *string
	AssignedTo *string
}

// NewLocalComment adds a comment to a NeoDesk ticket from an external system.
type NewLocalComment struct {
	TicketID int64
	Author   string
	Body     string
	Internal bool
	// FromAgent says an agent of the external system wrote it: the app on
	// the ticket's computer lists the public ones of agents only.
	FromAgent bool
	// ForRequester says it goes on to the person who asked: by mail, or to
	// the computer the ticket came from.
	ForRequester bool
	// Mailed says the external system mailed it to them already: it is shown
	// to them and not mailed again.
	Mailed bool
	Origin string
	Linked func(ctx context.Context, id int64) error
}

// LocalAttachmentMeta describes an attachment stored on a NeoDesk ticket.
type LocalAttachmentMeta struct {
	ID         int64
	CommentID  int64
	Filename   string
	Mimetype   string
	SizeBytes  int64
	UploadedBy string
	// Internal is a file the requester doesn't get to see in NeoDesk: one
	// staff put on the ticket itself, or one of an internal note
	Internal bool
}

// LocalAttachment holds an attachment's metadata and bytes.
type LocalAttachment struct {
	LocalAttachmentMeta
	Data []byte
}

// Tickets is the ticket store interface implemented by routes/tickets.
type Tickets interface {
	Find(ctx context.Context, id int64) (*LocalTicket, error)
	Open(ctx context.Context, req NewLocalTicket) (int64, error)
	Update(ctx context.Context, id int64, patch LocalTicketPatch, origin string) error
	AddComment(ctx context.Context, req NewLocalComment) (int64, error)
	Attach(ctx context.Context, ticketID, commentID int64, by string, f AttachmentData, origin string, linked func(ctx context.Context, id int64) error) (int64, error)
	ReadAttachment(ctx context.Context, attachmentID int64) (*LocalAttachment, error)
	TicketAttachments(ctx context.Context, ticketID int64) ([]LocalAttachmentMeta, error)
	UserByEmail(ctx context.Context, email string) (string, error)
	UserEmail(ctx context.Context, username string) (string, error)
	UserDisplayName(ctx context.Context, username string) string
}
