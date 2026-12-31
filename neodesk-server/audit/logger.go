// Package audit provides structured audit logging for admin-visible operations.
// Each event is recorded with a timestamp, actor, action type, and details.
// Events are kept in the database for RetentionDays (UseStore), or in
// memory (ring buffer) without one, and optionally written to a file.
package audit

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Action represents the type of auditable operation.
type Action string

const (
	ActionPeerBanned            Action = "peer_banned"
	ActionPeerUnbanned          Action = "peer_unbanned"
	ActionPeerDeleted           Action = "peer_deleted"
	ActionPeerRevoked           Action = "peer_revoked"
	ActionPeerRestored          Action = "peer_restored"
	ActionPeerUpdated           Action = "peer_updated"
	ActionPeerIDChanged         Action = "peer_id_changed"
	ActionPeerTagsUpdated       Action = "peer_tags_updated"
	ActionConnectionModeChanged Action = "connection_mode_changed"
	// ActionEnrollmentPending is logged when an unknown device is placed into
	// the pending enrollment queue (managed mode) awaiting operator approval.
	ActionEnrollmentPending Action = "enrollment_pending"
	// ActionPeerRegistrationRejected is logged when a registration attempt is
	// rejected by the signal server (soft-deleted, banned, blocklisted,
	// enrollment policy, renamed ID). Used for forensic visibility of
	// attempted identity replays (GHSA-3v82-3gf8-fxx8). The "reason" field
	// in details carries the specific cause.
	ActionPeerRegistrationRejected Action = "peer_registration_rejected"
	// ActionConnectionDenied is logged when PunchHole/RequestRelay is refused
	// because the initiator is not an authorized/enrolled peer.
	ActionConnectionDenied Action = "connection_denied"
	// ActionConnectionAllowed is logged when PunchHole/RequestRelay passes
	// initiator authorization, including operator-only session checks.
	ActionConnectionAllowed      Action = "connection_allowed"
	ActionBlocklistAdd           Action = "blocklist_add"
	ActionBlocklistRemove        Action = "blocklist_remove"
	ActionConfigChanged          Action = "config_changed"
	ActionAdminLogin             Action = "admin_login"
	ActionServerStart            Action = "server_start"
	ActionServerStop             Action = "server_stop"
	ActionBlocklistReload        Action = "blocklist_reload"
	ActionStatusTransition       Action = "status_transition"
	ActionAuthLogin              Action = "auth_login"
	ActionAuthLoginFailed        Action = "auth_login_failed"
	ActionUserCreated            Action = "user_created"
	ActionUserUpdated            Action = "user_updated"
	ActionUserDeleted            Action = "user_deleted"
	ActionAPIKeyCreated          Action = "apikey_created"
	ActionAPIKeyRevoked          Action = "apikey_revoked"
	ActionSysinfoUpdated         Action = "sysinfo_updated"
	ActionSysinfoError           Action = "sysinfo_error"
	ActionTelemetrySnapshotError Action = "telemetry_snapshot_error"
	ActionTelemetryCommandResult Action = "telemetry_command_result"
	ActionTelemetryCommandQueued Action = "telemetry_command_queued"
	// Fleet work someone asked for, once per action whatever the number
	// of devices; what the server queues by itself (resource rollout,
	// daily scans, schedules, retries) is not audited.
	ActionFleetTaskCreated     Action = "fleet_task_created"
	ActionFleetTaskChanged     Action = "fleet_task_changed"
	ActionFleetTaskDeleted     Action = "fleet_task_deleted"
	ActionFleetTaskRetried     Action = "fleet_task_retried"
	ActionFleetTaskStarted     Action = "fleet_task_started"
	ActionFleetTaskCancelled   Action = "fleet_task_cancelled"
	ActionFleetResourceChanged Action = "fleet_resource_changed"
	ActionFleetScanRequested   Action = "fleet_scan_requested"
	ActionFleetWorkflowRun     Action = "fleet_workflow_run"
	// Help requests and chat (raised by agent devices via CDAP).
	ActionHelpRequestCreated Action = "help_request_created"
	ActionHelpRequestUpdated Action = "help_request_updated"
	ActionChatMessage        Action = "chat_message"
	// Org peer credential vault — never include password material in Details.
	ActionOrgPeerCredentialSet   Action = "org_peer_credential_set"
	ActionOrgPeerCredentialClear Action = "org_peer_credential_clear"
	ActionOrgPeerCredentialFetch Action = "org_peer_credential_fetch"
	ActionGuestSessionOpened     Action = "guest_session_opened"
	ActionGuestSessionClosed     Action = "guest_session_closed"
	// A device reports a USB drive plugged in, or a disc put into a disc
	// drive, while its resource rules log them (#710).
	ActionUSBStoragePluggedIn Action = "usb_storage_plugged_in"
	ActionDiscDriveUsed       Action = "disc_drive_used"
	// Audit records of a device that were refused for their size and are
	// lost, as the device reports them (LogMissingRecord).
	ActionAuditRecordsMissing Action = "audit_records_missing"
	// An administrator of a computer allowed its server to use full rights
	// there, or took that back, as the computer reports it (LogServerRight).
	ActionServerAllowed   Action = "server_allowed"
	ActionServerWithdrawn Action = "server_withdrawn"
)

// Event represents a single audit log entry.
type Event struct {
	Timestamp httpx.Time        `json:"timestamp"`
	Action    Action            `json:"action"`
	Actor     string            `json:"actor"` // "api", "admin", "system", IP address, etc.
	Target    string            `json:"target,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
}

// Logger is the audit event logger.
// With a store it queues events for a writer that keeps them in the
// database; without one it maintains a ring buffer of recent events. It
// optionally writes to a file.
type Logger struct {
	mu      sync.RWMutex
	events  []Event
	maxSize int // ring buffer capacity
	cursor  int // next write position
	total   int64
	// logged counts every event Log took since start, for the metrics
	logged   atomic.Int64
	file     *os.File
	filePath string

	// missing is held from looking for an entry to its making
	// (LogMissingRecord)
	missing sync.Mutex

	// qmu guards the store and the queue: Log and the readers send under
	// the read lock, Close closes the queue under the write lock.
	qmu        sync.RWMutex
	store      Store
	queue      chan queued
	closed     bool
	writerDone chan struct{}
}

const defaultMaxEvents = 10000
const maxRecentLimit = 500

// ViaConsole is the detail "via" of a failed sign-in that the console has
// in its own audit log too.
const ViaConsole = "console"

// NewLogger creates a new audit logger.
// If filePath is non-empty, events are also appended to that file as JSON lines.
func NewLogger(filePath string) *Logger {
	l := &Logger{
		events:   make([]Event, defaultMaxEvents),
		maxSize:  defaultMaxEvents,
		filePath: filePath,
	}

	if filePath != "" {
		// Only the server's user may read the file: it holds addresses,
		// user names and device ids. An existing file is narrowed too.
		f, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			log.Printf("[audit] Failed to open audit log file %s: %v", filePath, err)
		} else {
			if err := f.Chmod(0o600); err != nil {
				log.Printf("[audit] Failed to restrict audit log file %s: %v", filePath, err)
			}
			l.file = f
		}
	}

	return l
}

// Log records an audit event.
func (l *Logger) Log(action Action, actor, target string, details map[string]string) {
	event := Event{
		Timestamp: httpx.TimeOf(time.Now()),
		Action:    action,
		Actor:     actor,
		Target:    target,
		Details:   details,
	}

	l.logged.Add(1)
	stored := l.enqueue(event)

	l.mu.Lock()
	if !stored {
		l.events[l.cursor] = event
		l.cursor = (l.cursor + 1) % l.maxSize
		l.total++
	}

	// Write to file if configured (inside lock to prevent interleaved writes)
	if l.file != nil {
		data, err := json.Marshal(event)
		if err == nil {
			l.file.Write(append(data, '\n'))
		}
	}
	l.mu.Unlock()

	log.Printf("[audit] %s actor=%s target=%s %v", action, actor, target, redactDetailsForLog(details))
}

// missingEvery is how long one entry counts a device's lost audit records.
const missingEvery = time.Hour

// missingKinds are the details that count the kinds of records.
var missingKinds = map[string]string{"conn": "sessions", "file": "file_transfers", "alarm": "alarms"}

// LogMissingRecord notes that an audit record of the device was refused for
// its size: its kind (conn, file or alarm), its size in bytes, 0 for
// unknown, and when it happened. The first one makes an entry, the others
// of the hour after it are counted in it. Without a store each is an entry.
func (l *Logger) LogMissingRecord(device, kind string, size int64, at time.Time) error {
	add := func(old map[string]string) map[string]string { return countMissing(old, kind, size, at) }
	l.missing.Lock()
	defer l.missing.Unlock()
	store := l.storeOf()
	if store == nil {
		l.Log(ActionAuditRecordsMissing, device, device, add(nil))
		return nil
	}
	counted, err := store.UpdateServerEvent(string(ActionAuditRecordsMissing), device, time.Now().Add(-missingEvery), add)
	if err != nil {
		return err
	}
	if !counted {
		l.Log(ActionAuditRecordsMissing, device, device, add(nil))
	}
	return nil
}

// countMissing is the entry's details with one more record in them.
func countMissing(old map[string]string, kind string, size int64, at time.Time) map[string]string {
	out := make(map[string]string, len(old)+5)
	for k, v := range old {
		out[k] = v
	}
	number := func(key string) int64 { n, _ := strconv.ParseInt(out[key], 10, 64); return n }
	for _, key := range []string{"count", missingKinds[kind]} {
		out[key] = strconv.FormatInt(number(key)+1, 10)
	}
	if size > number("largest_bytes") {
		out["largest_bytes"] = strconv.FormatInt(size, 10)
	}
	// In UTC and one length, so they compare as text
	when := at.UTC().Format(time.RFC3339)
	if first := out["first_at"]; first == "" || when < first {
		out["first_at"] = when
	}
	if when > out["last_at"] {
		out["last_at"] = when
	}
	return out
}

// NameSeparator stands between the names of the detail connected_accounts.
const NameSeparator = ", "

// rightRepeat is how long a device can send its report of a server right
// again (clientaudit.MaxHeld).
const rightRepeat = 7 * 24 * time.Hour

// LogServerRight notes that an administrator of the device allowed the server
// to use full rights there, or took that back. An app whose answer got lost
// sends the report again, days later when it was off meanwhile: with the time
// on the computer and the way of the device's last such entry it is the same
// one and makes no other.
func (l *Logger) LogServerRight(device string, allowed bool, details map[string]string) error {
	action := ActionServerWithdrawn
	if allowed {
		action = ActionServerAllowed
	}
	if store := l.storeOf(); store != nil {
		repeated := false
		_, err := store.UpdateServerEvent(string(action), device, time.Now().Add(-rightRepeat), func(last map[string]string) map[string]string {
			repeated = last["computer_time"] == details["computer_time"] && last["way"] == details["way"]
			return last
		})
		if err != nil || repeated {
			return err
		}
	}
	l.Log(action, device, device, details)
	return nil
}

func redactDetailsForLog(details map[string]string) map[string]string {
	if len(details) == 0 {
		return nil
	}
	out := make(map[string]string, len(details))
	for k, v := range details {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "password") || strings.Contains(lk, "secret") ||
			strings.Contains(lk, "token") || strings.Contains(lk, "api_key") || lk == "key" {
			out[k] = "***"
		} else {
			out[k] = v
		}
	}
	return out
}

func clampRecentLimit(n int) int {
	if n <= 0 {
		return 0
	}
	if n > maxRecentLimit {
		return maxRecentLimit
	}
	return n
}

// Page returns the events newest first, those of action when it is not
// "", skipping offset and at most limit (up to 500), and how many there
// are of them: the stored ones with a store, else the ones in memory (all
// logged since start without an action).
func (l *Logger) Page(action Action, limit, offset int) ([]Event, int64, error) {
	return l.PageFor(nil, action, limit, offset)
}

// PageFor is Page with only the events view reads, in the list and in the
// count.
func (l *Logger) PageFor(view *db.AuditView, action Action, limit, offset int) ([]Event, int64, error) {
	limit = clampRecentLimit(limit)
	if offset < 0 {
		offset = 0
	}
	if store := l.storeOf(); store != nil {
		return storedPage(store, view, action, limit, offset)
	}

	l.mu.RLock()
	defer l.mu.RUnlock()
	if view == nil && action == "" && limit == 0 {
		return nil, l.total, nil
	}
	count := int(l.total)
	if count > l.maxSize {
		count = l.maxSize
	}
	var events []Event
	matching := int64(0)
	for i := 0; i < count; i++ {
		e := l.events[(l.cursor-1-i+l.maxSize)%l.maxSize]
		if action != "" && e.Action != action || !e.seenBy(view) {
			continue
		}
		matching++
		if matching > int64(offset) && len(events) < limit {
			events = append(events, e)
		}
	}
	if view == nil && action == "" {
		matching = l.total
	}
	return events, matching, nil
}

// Recent returns the most recent n events (newest first). A store that
// fails gives none, with a log line.
func (l *Logger) Recent(n int) []Event {
	events, _, err := l.Page("", n, 0)
	if err != nil {
		log.Printf("[audit] reading the server events: %v", err)
	}
	return events
}

// RecentByAction returns the most recent n events filtered by action type.
func (l *Logger) RecentByAction(action Action, n int) []Event {
	events, _, err := l.Page(action, n, 0)
	if err != nil {
		log.Printf("[audit] reading the server events: %v", err)
	}
	if events == nil {
		events = []Event{}
	}
	return events
}

// Total returns the number of events: the stored ones with a store, else
// the ones logged since start.
func (l *Logger) Total() int64 {
	_, total, err := l.Page("", 0, 0)
	if err != nil {
		log.Printf("[audit] counting the server events: %v", err)
	}
	return total
}

// Logged returns the number of events logged since start, whether they
// were stored or not. It only grows, unlike Total, which the retention
// lowers.
func (l *Logger) Logged() int64 {
	return l.logged.Load()
}

// Close stores what is queued, stops the writer and closes the audit log
// file.
func (l *Logger) Close() error {
	l.stopWriter()
	if l.file != nil {
		return l.file.Close()
	}
	return nil
}

// String returns a human-readable summary.
func (l *Logger) String() string {
	return fmt.Sprintf("AuditLogger(total=%d, file=%s)", l.Total(), l.filePath)
}
