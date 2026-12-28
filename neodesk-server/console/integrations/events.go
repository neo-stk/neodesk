package integrations

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Type names an event. The names are part of the webhook payload and stay
// as they are; new ones are added, none are renamed.
type Type string

// The events integrations can receive.
const (
	AlertRaised       Type = "alert.raised"
	AlertAcknowledged Type = "alert.acknowledged"
	// AlertSummary is what an alert rule recorded in its quiet hours, in
	// one event when they end; it goes to the rule's channels.
	AlertSummary Type = "alert.summary"
	// MaintenanceStarted and MaintenanceEnded are the start and end of a
	// run of a maintenance window.
	MaintenanceStarted Type = "maintenance.started"
	MaintenanceEnded   Type = "maintenance.ended"
	DeviceOnline       Type = "device.online"
	DeviceOffline      Type = "device.offline"
	DeviceDeleted      Type = "device.deleted"
	DeviceIDChanged    Type = "device.id_changed"
	JoinRequested      Type = "device.join_requested"
	HelpRequestOpened  Type = "help_request.opened"
	HelpRequestClosed  Type = "help_request.closed"
	TicketCreated      Type = "ticket.created"
	TicketChanged      Type = "ticket.changed"
	TicketCommented    Type = "ticket.commented"
	TicketClosed       Type = "ticket.closed"
	SessionStarted     Type = "session.started"
	SessionEnded       Type = "session.ended"
	// SessionFileTransfer and SessionAlarm are what a device reports
	// about a remote session: files sent or received, an alarm (an
	// address it refused, too many password attempts). They carry
	// reported_by "device": the server checked the device's ID and uuid,
	// not a signature.
	SessionFileTransfer Type = "session.file_transfer"
	SessionAlarm        Type = "session.alarm"
	// SessionRefused is a session request the signal server refused: the
	// controller isn't allowed (the reasons of connection_denied), a
	// policy switched the feature off, the relay wasn't granted. It is not
	// every failed attempt: a device that is offline, a device that
	// refuses the session itself and a console that doesn't vouch for an
	// unattended caller are none. One event per address and reason a
	// minute; suppressed counts the ones left out, per address and reason.
	SessionRefused Type = "session.refused"
	// FleetTaskStarted is a run of a fleet task that started,
	// FleetRunFinished its end on one device.
	FleetTaskStarted     Type = "fleet.task_started"
	FleetRunFinished     Type = "fleet.run_finished"
	QuickSupportFeedback Type = "quick_support.feedback"
	ChatWaiting          Type = "chat.waiting"
	// WorkflowAlert and WorkflowMessage are the "Send alert" and "Send
	// message" steps of a fleet workflow.
	WorkflowAlert   Type = "workflow.alert"
	WorkflowMessage Type = "workflow.message"
	// AuditEntry is an entry of the audit log that is no sign-in, as it
	// is stored (masked), with its place in the hash chain.
	AuditEntry Type = "audit.entry"
	// The sign-ins: audit entries of sign-in steps, with how the person
	// signed in. Every audit entry is either an AuditEntry or one of these.
	SignInSucceeded            Type = "signin.succeeded"
	SignInFailed               Type = "signin.failed"
	SignInBlocked              Type = "signin.blocked"
	SignInLockedOut            Type = "signin.locked_out"
	SignInSecondFactorRequired Type = "signin.second_factor_required"
	SignInSecondFactorFailed   Type = "signin.second_factor_failed"
	// WebhookTest is what the test button sends. It goes to the one
	// integration tested and can't be subscribed to.
	WebhookTest Type = "webhook.test"
	// IntegrationHeartbeat is an internal event sent only to the Wazuh
	// target being tested.
	IntegrationHeartbeat Type = "integration.heartbeat"
)

// Types are the events an integration can subscribe to, in the order the
// console lists them.
var Types = []Type{
	AlertRaised, AlertAcknowledged,
	DeviceOnline, DeviceOffline, DeviceDeleted, DeviceIDChanged, JoinRequested,
	HelpRequestOpened, HelpRequestClosed,
	TicketCreated, TicketChanged, TicketCommented, TicketClosed,
	SessionStarted, SessionEnded, SessionFileTransfer, SessionAlarm, SessionRefused,
	QuickSupportFeedback, ChatWaiting,
	WorkflowAlert, WorkflowMessage,
	FleetTaskStarted, FleetRunFinished,
	AuditEntry,
	SignInSucceeded, SignInFailed, SignInBlocked, SignInLockedOut,
	SignInSecondFactorRequired, SignInSecondFactorFailed,
	SecurityAddressBlocked, SecurityBannedDevice, SecurityKeyMismatch, SecurityRateLimited, SecurityRelayRefused,
	SecurityNewDevice, SecurityJoinRequestWaiting, SecurityDeviceTokenRefused,
	SecurityRaisedRoleUsed, SecuritySessionSweep, SecurityFirstFleetTask, SecurityAuditChainBroken,
	AlertSummary,
	MaintenanceStarted, MaintenanceEnded,
}

// KnownType reports whether t is one of Types.
func KnownType(t Type) bool {
	for _, k := range Types {
		if k == t {
			return true
		}
	}
	return false
}

// PayloadVersion is the version of the event payload. A change that
// removes or renames a field raises it; added fields don't.
const PayloadVersion = 1

// Device is the device an event is about.
type Device struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Fields are the device's values of the fields admins defined, by key
	// as JSON gives them ("customer": "Acme", "warranty_until":
	// "2027-01-31"). Only webhooks and syslog targets with JSON get them,
	// filled per target when it is delivered (FieldsFor): never a
	// restricted field, and for a target of an organization only the
	// fields of the server and of that organization. The queue never
	// stores them.
	Fields map[string]any `json:"fields,omitempty"`
}

// Event is something that happened, as integrations receive it. Emit
// fills ID and OccurredAt when they are empty.
type Event struct {
	ID         string     `json:"id"`
	Type       Type       `json:"type"`
	OccurredAt httpx.Time `json:"occurred_at"`
	// OrganizationID is the organization the event belongs to, when it is
	// known; the device's organizations are looked up when it is empty. Of
	// a device in several it is the first by ID, and otherOrgs has the
	// rest: a target of an organization gets a copy that names only that
	// one (ForOrganization).
	OrganizationID string  `json:"organization_id,omitempty"`
	Device         *Device `json:"device,omitempty"`
	// Subject is what the event is about in a few words, for the
	// notification channels' titles ("CPU above 90 %", "Printer broken").
	Subject string `json:"subject,omitempty"`
	// Link is the address of the alert, device, ticket or page in the
	// console; Emit makes it absolute.
	Link string         `json:"link,omitempty"`
	Data map[string]any `json:"data,omitempty"`
	// Source is where the event's data came from: "" for NeoDesk itself,
	// SourceWazuh for what NeoDesk imported from Wazuh (a Wazuh alert
	// raised as a NeoDesk alert). The Wazuh target never sends an event of
	// SourceWazuh back, so nothing loops between the two.
	Source string `json:"source,omitempty"`
	// Only names the one sink the event is for ("" for all): what only the
	// ticket sync has to know.
	Only string `json:"only,omitempty"`

	// Key, when set, makes Emit keep only the first event with this key
	// (a session row the signal server reports twice).
	Key string `json:"-"`

	// otherOrgs are the further organizations of the event's device. The
	// queue keeps them; no delivery has them.
	otherOrgs []string

	// rawData is data as the queue stored it, for ExactData.
	rawData json.RawMessage
}

// UnmarshalJSON reads an event as the queue stores it and keeps its data
// as written too, for ExactData. Data itself holds numbers as float64,
// as the readers of events expect.
func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	var p struct {
		plain
		Data json.RawMessage `json:"data,omitempty"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*e = Event(p.plain)
	e.Data, e.rawData = nil, nil
	if len(p.Data) > 0 && string(p.Data) != "null" {
		if err := json.Unmarshal(p.Data, &e.Data); err != nil {
			return err
		}
		e.rawData = append(json.RawMessage(nil), p.Data...)
	}
	return nil
}

// ExactData is the event's data with every number as it was written
// (json.Number): a float64 can't hold every whole number above 2^53, and
// Data read from the queue has float64. Objects are map[string]any and
// lists []any. An event that was not read from the queue gives Data
// written as JSON and read back the same way; a value JSON can't hold is
// left out.
func (e Event) ExactData() map[string]any {
	if e.rawData != nil {
		if m, err := decodeExact(e.rawData); err == nil {
			// data changed after it was read: the raw copy is stale
			if obj, ok := m.(map[string]any); ok && reflect.DeepEqual(asRead(obj), any(e.Data)) {
				return obj
			}
		}
	}
	out := make(map[string]any, len(e.Data))
	for k, v := range e.Data {
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		if x, err := decodeExact(b); err == nil {
			out[k] = x
		}
	}
	return out
}

// asRead is exact data as Data holds it: numbers as float64.
func asRead(v any) any {
	switch v := v.(type) {
	case json.Number:
		f, _ := v.Float64()
		return f
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = asRead(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = asRead(x)
		}
		return out
	}
	return v
}

func decodeExact(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var x any
	err := dec.Decode(&x)
	return x, err
}

// SourceWazuh marks an event made of data imported from Wazuh
// (Event.Source).
const SourceWazuh = "wazuh"

// Payload is the JSON body of a webhook delivery.
type Payload struct {
	Version    int       `json:"version"`
	DeliveryID string    `json:"delivery_id"`
	Event      Event     `json:"event"`
	Server     ServerRef `json:"server"`
}

// ServerRef names the NeoDesk server that sent a delivery.
type ServerRef struct {
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
}

// In reports whether the event belongs to an organization.
func (e Event) In(org string) bool {
	return org != "" && (e.OrganizationID == org || slices.Contains(e.otherOrgs, org))
}

// Organizations are the organizations the event belongs to.
func (e Event) Organizations() []string {
	if e.OrganizationID == "" {
		return nil
	}
	return append([]string{e.OrganizationID}, e.otherOrgs...)
}

// ForOrganization is the copy of the event for an organization's target:
// it names that organization and no other. An event that isn't in the
// organization keeps the one it names.
func (e Event) ForOrganization(org string) Event {
	if e.In(org) {
		e.OrganizationID = org
	}
	e.otherOrgs = nil
	return e
}

// queuedOrgs is what the queue keeps next to an event's own members.
type queuedOrgs struct {
	OtherOrgs []string `json:"other_organization_ids,omitempty"`
}

func (e Event) marshal() ([]byte, error) {
	return json.Marshal(struct {
		Event
		queuedOrgs
	}{e, queuedOrgs{e.otherOrgs}})
}

func unmarshalEvent(b []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	var q queuedOrgs
	err := json.Unmarshal(b, &q)
	e.otherOrgs = q.OtherOrgs
	return e, err
}

// Links into the console, relative to its address.
func DeviceLink(id string) string { return "/devices?open=" + queryEscape(id) }
func TicketLink(id string) string { return "/tickets?ticket=" + queryEscape(id) }
func ChatLink(conv string) string { return "/chat?c=" + queryEscape(conv) }
func HelpRequestsLink() string    { return "/help-requests" }
func RegistrationsLink() string   { return "/registrations" }
func AlertsLink() string          { return "/automation" }
func WorkflowsLink() string       { return "/fleet?tab=builder" }
func FleetLink() string           { return "/fleet" }
func AuditLink() string           { return "/security-audit" }
func ServerEventsLink() string    { return "/security-audit?tab=events" }
func MaintenanceLink() string     { return "/automation?tab=maintenance" }

// IntegrationsLink is the Integrations tab of the settings.
func IntegrationsLink() string { return "/settings?tab=integrations" }
