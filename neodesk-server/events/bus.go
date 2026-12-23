// Package events provides a publish-subscribe event bus for real-time notifications.
// Admin clients can connect via WebSocket to receive live status changes, bans,
// blocklist updates, and other server events as they happen.
package events

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// EventType identifies the kind of event being broadcast.
type EventType string

const (
	EventPeerOnline    EventType = "peer_online"
	EventPeerDegraded  EventType = "peer_degraded"
	EventPeerCritical  EventType = "peer_critical"
	EventPeerOffline   EventType = "peer_offline"
	EventPeerBanned    EventType = "peer_banned"
	EventPeerUnbanned  EventType = "peer_unbanned"
	EventPeerDeleted   EventType = "peer_deleted"
	EventPeerRevoked   EventType = "peer_revoked"
	EventPeerRestored  EventType = "peer_restored"
	EventPeerIDChanged EventType = "peer_id_changed"
	// EventPeerStarted: a NeoDesk app said in its signed heartbeat that
	// its computer started recently (data: id, started_at in RFC 3339 by
	// the server's clock). Each start is announced once.
	EventPeerStarted       EventType = "peer_started"
	EventBlocklistAdd      EventType = "blocklist_add"
	EventBlocklistRemove   EventType = "blocklist_remove"
	EventServerStats       EventType = "server_stats"
	EventEnrollmentPending EventType = "enrollment_pending"
	// EventDeviceApproved: a pending device was let in (console approval,
	// a deploy token, a join request), with its id in "device_id"
	EventDeviceApproved EventType = "device_approved"
	// EventDeviceResponse: a response action on a device was asked for or
	// ended (api/response.go); data phase (requested, finished, found),
	// device_id, action, action_id, status, code, org_id
	EventDeviceResponse EventType = "device_response"
	EventHelpRequest    EventType = "help_request"
	// EventDeviceCredentialsEnded: a device's token was revoked or
	// replaced, its key replaced or the device banned; data "id" names the
	// device when it is known. The console closes the device's chat
	// sockets that lost their credential (L539).
	EventDeviceCredentialsEnded EventType = "device_credentials_ended"
	// EventSettingsChanged travels on the settings bus only (cluster
	// mode): data "what" names the settings an instance changed
	// (SettingsConfig and the others), "code" a language for SettingsI18n.
	EventSettingsChanged EventType = "settings_changed"
	// EventConnectionStarted: the signal server recorded a remote session
	// (data: session_id, host_id, peer_id, peer_name, username, transport,
	// relay_uuid). The same session can be reported again while its row
	// is debounced; session_id stays the same.
	EventConnectionStarted EventType = "connection_started"
	// EventConnectionEnded: a session through the relay ended (data:
	// relay_uuid).
	EventConnectionEnded EventType = "connection_ended"

	// EventFileTransfer: a device reported a file transfer of a remote
	// session (POST /api/audit/file). Data: host_id, peer_id, peer_name,
	// ip, direction ("from_device" or "to_device"), path, file_name (the
	// largest file the report names), file_count, size (bytes, the sum of
	// the files the report names).
	EventFileTransfer EventType = "file_transfer"
	// EventSessionAlarm: a device reported an alarm of a remote session
	// (POST /api/audit/alarm). Data: host_id, peer_id, ip, alarm (its
	// name), alarm_type (its number), details.
	EventSessionAlarm EventType = "session_alarm"
	// EventSessionRefused: the signal server refused a controller's
	// session request (the initiator isn't allowed, a policy switched the
	// feature off, the relay wasn't granted). Once per address, reason
	// and window. Data: target_id, initiator_id, ip, reason, feature,
	// suppressed (refusals left out since the last one).
	EventSessionRefused EventType = "session_refused"
	// EventFleetTaskStarted: a run of a fleet task started. Data: task_id,
	// task, type, org_id, batch, started_by, script_sha256, device_count
	// (devices it was queued for), skipped_count.
	EventFleetTaskStarted EventType = "fleet_task_started"
	// EventFleetRunFinished: a fleet task's run on one device ended.
	// Data: task_id, task, type, org_id, batch, run_id, device_id,
	// attempt, status, exit_code ("" when the device gave none),
	// script_sha256.
	EventFleetRunFinished EventType = "fleet_run_finished"

	// EventSecurity: something the server refused or noticed that a SIEM
	// should see. Data: kind (one of the Security* kinds), ip, device_id,
	// reason. The integrations cap these per address.
	EventSecurity EventType = "security"

	// EventWorkflowAlert and EventWorkflowMessage are the "Send alert"
	// and "Send message" steps of a fleet workflow that ran. Data:
	// workflow_id, workflow (its name), step, message, severity (alerts),
	// devices (the IDs the step was reached with, separated by ", "),
	// channels (the IDs of the notification channels picked, separated by
	// commas; none for every channel that takes the event), org_id,
	// started_by.
	EventWorkflowAlert   EventType = "workflow_alert"
	EventWorkflowMessage EventType = "workflow_message"
)

// What an EventSettingsChanged names.
const (
	SettingsConfig    = "config"    // server_config and the environment (reload)
	SettingsLDAP      = "ldap"      // the LDAP configuration
	SettingsOIDC      = "oidc"      // the OIDC configuration
	SettingsBlocklist = "blocklist" // the blocklist entries
	SettingsBranding  = "branding"  // the console's branding settings
	SettingsI18n      = "i18n"      // a language file
)

// SettingsChanged publishes on bus that what changed; a nil bus (one
// instance alone) does nothing.
func SettingsChanged(bus *Bus, what string, data map[string]string) {
	if bus == nil {
		return
	}
	d := map[string]string{"what": what}
	for k, v := range data {
		d[k] = v
	}
	bus.Publish(Event{Type: EventSettingsChanged, Data: d})
}

// OnSettingsChanged calls f for every change another instance published
// on bus, until ctx ends. A nil bus does nothing.
func OnSettingsChanged(ctx context.Context, bus *Bus, f func(what string, data map[string]string)) {
	if bus == nil {
		return
	}
	sub := bus.Subscribe(EventSettingsChanged)
	go func() {
		defer bus.Unsubscribe(sub)
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.Ch:
				if !ok {
					return
				}
				if ev.Remote {
					f(ev.Data["what"], ev.Data)
				}
			}
		}
	}()
}

// Event is a single notification pushed to subscribers.
type Event struct {
	Type      EventType         `json:"type"`
	Timestamp httpx.Time        `json:"timestamp"`
	Data      map[string]string `json:"data,omitempty"`
	// Remote is set on an event another instance of the installation
	// published (Bus.Join). A subscriber that acts on events, rather than
	// showing them, acts on the instance that holds what the event names.
	Remote bool `json:"-"`
}

// Subscriber is a channel that receives events.
type Subscriber struct {
	Ch     chan Event
	Filter EventType // empty string = all events
	id     int64
}

// Bus is the central event bus for broadcasting events to subscribers.
type Bus struct {
	mu          sync.RWMutex
	subscribers map[int64]*Subscriber
	nextID      int64
	// origin and out are set by Join: events published here also go to
	// the other instances.
	origin string
	out    chan []byte

	// Counts for the metrics (Published, DroppedSlow, DroppedCluster)
	published, droppedSlow, droppedCluster atomic.Int64
}

// Published is the number of events published here.
func (b *Bus) Published() int64 { return b.published.Load() }

// DroppedSlow is the number of events dropped for a subscriber whose
// channel was full, counted once per subscriber.
func (b *Bus) DroppedSlow() int64 { return b.droppedSlow.Load() }

// DroppedCluster is the number of events not sent to the other instances
// because the queue to them was full.
func (b *Bus) DroppedCluster() int64 { return b.droppedCluster.Load() }

// NewBus creates a new event bus.
func NewBus() *Bus {
	return &Bus{
		subscribers: make(map[int64]*Subscriber),
	}
}

// Subscribe registers a new subscriber. If filter is non-empty, only events
// matching that type will be sent. The returned Subscriber should be closed
// with Unsubscribe when done.
func (b *Bus) Subscribe(filter EventType) *Subscriber {
	return b.SubscribeBuffered(filter, 64)
}

// SubscribeBuffered is Subscribe with room for n events, for a subscriber
// that must not miss events in a burst (the integrations' queue).
func (b *Bus) SubscribeBuffered(filter EventType, n int) *Subscriber {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextID++
	sub := &Subscriber{
		Ch:     make(chan Event, n), // buffered to avoid blocking publishers
		Filter: filter,
		id:     b.nextID,
	}
	b.subscribers[sub.id] = sub
	return sub
}

// Unsubscribe removes a subscriber from the bus and closes its channel.
func (b *Bus) Unsubscribe(sub *Subscriber) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if _, ok := b.subscribers[sub.id]; ok {
		delete(b.subscribers, sub.id)
		close(sub.Ch)
	}
}

// Publish sends an event to all matching subscribers.
// Non-blocking: if a subscriber's channel is full, the event is dropped for that subscriber.
func (b *Bus) Publish(evt Event) {
	evt.Timestamp = httpx.TimeOf(time.Now())
	evt.Remote = false
	b.published.Add(1)
	b.deliver(evt)
	b.forward(evt)
}

func (b *Bus) deliver(evt Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, sub := range b.subscribers {
		if sub.Filter != "" && sub.Filter != evt.Type {
			continue
		}
		select {
		case sub.Ch <- evt:
		default:
			// Subscriber is slow — drop event to avoid blocking
			b.droppedSlow.Add(1)
			log.Printf("[events] Dropped event %s for slow subscriber %d", evt.Type, sub.id)
		}
	}
}

// Count returns the number of active subscribers.
func (b *Bus) Count() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subscribers)
}

// MarshalEvent serializes an event to JSON bytes.
func MarshalEvent(evt Event) []byte {
	data, _ := json.Marshal(evt)
	return data
}

// The kinds of EventSecurity the signal and relay servers publish.
const (
	// SecurityAddressBlocked: an address or device ID on the blocklist
	// tried to register (reason ip_blocked or id_blocked).
	SecurityAddressBlocked = "address_blocked"
	// SecurityBannedDevice: a banned device tried to register.
	SecurityBannedDevice = "banned_device"
	// SecurityKeyMismatch: a device's key or uuid doesn't match what it
	// registered with (reason key_mismatch, uuid_mismatch,
	// id_change_key_mismatch).
	SecurityKeyMismatch = "key_mismatch"
	// SecurityRateLimited: an address went past the registration limit.
	SecurityRateLimited = "rate_limited"
	// SecurityRelayRefused: the relay refused a leg (reason no_server_key,
	// connection_limit, unknown_session). For a relay node, with data
	// node_id, count and reported_by "node": a client connection it
	// refused, for the same reasons and with the address, or legs from
	// other nodes (reason node_<wire reason>, no address: nodes count
	// these without one).
	SecurityRelayRefused = "relay_refused"
)
