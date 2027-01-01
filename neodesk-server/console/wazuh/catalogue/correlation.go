package catalogue

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Correlation is the kind of a correlation rule: a rule over several
// events, or over one event and a list NeoDesk keeps in Wazuh.
const Correlation Kind = "correlation"

// CorrelationGroup selects correlation alerts at any rule base.
const CorrelationGroup = "neodesk_correlation"

// Ref names a row by kind and key. Children also takes the rows that hang
// under it in the rule tree (the actions of a sign-in type).
type Ref struct {
	Kind     Kind
	Key      string
	Children bool
	// Chained takes only children with a place in the audit log's hash
	// chain, not the entries of the server events.
	Chained bool
}

// takes reports whether a ref with Children takes c, a child of its row.
func (ref Ref) takes(c Row) bool { return !ref.Chained || c.chained() }

// chained reports whether the row's events have a place in the audit
// log's hash chain: all but the actions only the server events have.
func (r Row) chained() bool { return r.Kind != AuditAction || r.Feeds[0] != ServerEvents }

func ev(key string) Ref     { return Ref{Kind: Event, Key: key} }
func evTree(key string) Ref { return Ref{Kind: Event, Key: key, Children: true} }
func act(key string) Ref    { return Ref{Kind: AuditAction, Key: key} }
func acts(keys ...string) []Ref {
	out := make([]Ref, len(keys))
	for i, k := range keys {
		out[i] = act(k)
	}
	return out
}

// Lookups of a CDB list, as Wazuh 4.x names them.
const (
	MatchKey    = "match_key"
	NotMatchKey = "not_match_key"
)

// ListCheck is a lookup of a field of the event in one of the lists the
// pack ships (Lists).
type ListCheck struct {
	Field  string
	List   string
	Lookup string
}

// FieldPattern is a condition on a field of the event as a PCRE2 pattern,
// written into the rule as it is.
type FieldPattern struct {
	Field   string
	Pattern string
}

// Constant is a threshold or time of a correlation rule with the reason
// for its value; the README states them.
type Constant struct {
	Name   string
	Value  string
	Reason string
}

// CorrelationRow is a rule over several events: Wazuh counts earlier
// events (Frequency and CountGroup, or After), or looks a field up in a
// list, or checks the manager's clock.
type CorrelationRow struct {
	// Offset is the rule id minus the base, in CorrelationBlock, given
	// once like every offset.
	Offset int
	// Key names the rule in the ledger.
	Key         string
	Category    Category
	Level       int
	Description string
	MITRE       []string
	Compliance  Compliance
	// Groups are the shared NeoDesk and correlation groups, the category
	// group and the rule's own groups.
	Groups []string
	// On are the rows whose rules the rule hangs on (if_sid): an event
	// that reaches one of them is checked against this rule.
	On []Ref
	// OnGroup, when set, is a group every rule of On carries: the rule
	// hangs on them with if_group instead of a list of ids. Wazuh cuts an
	// if_sid longer than its string limit (error 1104 in logtest, a
	// warning on reload), which a rule on all audit actions would reach.
	OnGroup string
	// Frequency is how many events, the current one included, must have
	// matched within Timeframe; 0 for a rule that doesn't count.
	Frequency int
	// Counts are the rows whose events are counted. With one rule it is
	// named directly (if_matched_sid); with several, CountGroup is a
	// group every counted rule carries (if_matched_group), added to the
	// rows here unless they have it already.
	Counts     []Ref
	CountGroup string
	// After is the offset of the rule of the pack that must have fired
	// within Timeframe before (if_matched_sid): a correlation rule, or the
	// row Follows names; NoParent when none.
	After int
	// FollowsGroup, when set, is a group one of whose rules must have
	// raised an alert on the same Wazuh agent within Timeframe before
	// (if_matched_group): SessionLetInGroup for the rules that follow a
	// session a device let in, whichever of its rules answered (the
	// session's own, an unknown server, a direct session). Wazuh 4.x looks
	// only at earlier events of the same agent (measured on 4.14.11 with
	// two agents).
	FollowsGroup string
	// Stock are rules of Wazuh's own ruleset the rule hangs on (if_sid),
	// by their ids: what the Wazuh agent reports itself, such as a
	// Windows event or a syslog line. Wazuh drops the rule with a
	// warning when a site's ruleset lacks them.
	Stock []int
	// MinWazuh, when set, is the first Wazuh version that has the rules
	// of Stock: an older one drops the rule with a warning (7620).
	MinWazuh string
	// Endpoint puts the rule into the endpoint file, which Wazuh loads
	// after its own rule files: an endpoint rule hangs on Wazuh's rules or
	// reads what the device decoder adds to a line of a device audit
	// file (DecodedFields).
	Endpoint bool
	// Timeframe is the window in seconds of Frequency, CountGroup or
	// After.
	Timeframe int
	// Same are fields the counted events share with the current one,
	// Different fields each of them has another value in.
	Same, Different []string
	// Patterns are more conditions on the current event.
	Patterns []FieldPattern
	// Lists are lookups the current event must pass.
	Lists []ListCheck
	// Time and Weekday are conditions on the manager's clock, as Wazuh
	// writes them: "!07:00 - 19:00", "weekends".
	Time, Weekday string
	Constants     []Constant
	// Catches and Misses say in plain words what the rule finds and what
	// it can't, for the README.
	Catches, Misses string
	// Sequences are its test cases: events in order with the rule each
	// must raise.
	Sequences []Sequence
	// Queue marks a rule whose sequences go through the manager's event
	// queue as agents' events (contrib/wazuh/endpoint.py), not logtest:
	// logtest can't decode Windows events.
	Queue bool
	// Pending lists the rows of On and Counts that have no rule yet. A
	// pending rule is in the ledger but not in the pack.
	Pending []Ref
	// Held, when set, says what the rule still needs: it stays out of the
	// pack even when its rows exist.
	Held string
}

// Active reports whether the pack writes the rule: it isn't held and
// every row it hangs on and counts has a rule.
func (c CorrelationRow) Active() bool { return len(c.Pending) == 0 && c.Held == "" }

// Sequence is a test of a correlation rule: events sent in order through
// one logtest session, each with the rule it must raise.
type Sequence struct {
	Name string
	// Fires says whether the sequence ends in the correlation rule; a
	// sequence that must not fire ends in a row's own rule.
	Fires bool
	// JSONOnly marks a sequence whose events only arrive as JSON lines
	// (a device audit file), not in a syslog frame.
	JSONOnly bool
	// Lists sets lists for the sequence: nil leaves them as they are
	// (the sequence doesn't depend on them); each named list gets exactly
	// these lines "key:value" (Placeholder alone: the list as shipped).
	Lists map[string][]string
	Steps []Step
}

// Step is one event of a sequence and the rule it must raise.
type Step struct {
	// Event is a NeoDesk event line, unless Stock is set.
	Event []byte
	// Stock, when set, is an event the Wazuh agent reports itself, sent
	// instead of Event; it raises Wazuh's own rule StockRule when Offset
	// is NoParent.
	Stock     *StockEvent
	StockRule int
	// Agent names the Wazuh agent the step comes from within its
	// sequence ("a", "b"); steps of one agent share it.
	Agent string
	// Offset is the rule the event must raise, unless one of Clocks
	// holds.
	Offset int
	// Clocks are conditions of the manager's clock, tried in order: the
	// first that holds names the rule instead of Offset.
	Clocks []ClockCase
}

// StockEvent is an event as a Wazuh agent sends it to the manager: the
// queue it is sent on ("f" for a Windows event channel, "1" for a line
// of a file), the location (the file, or EventChannel) and the message.
type StockEvent struct {
	Queue, Location, Message string
}

// DecodedFields are the fields the pack's device decoder adds to a line
// of a device audit file: the host of the session's ID server and relay
// without their port and brackets, so a CDB list of host names finds
// them. They are Wazuh's, not part of the line, and only lines read from
// a file or sent through the API (log_format json) have them.
var DecodedFields = []string{"neodesk_hosts.rendezvous", "neodesk_hosts.relay"}

// ClockCase is a condition of the manager's clock as Wazuh writes it
// ("time !07:00 - 19:00", "weekday weekends") and the rule that holds
// under it.
type ClockCase struct {
	Clock  string
	Offset int
}

// The correlation rules' thresholds. Each is stated with its reason in
// the rule's Constants and in contrib/wazuh/README.md.
const (
	failedSignIns        = 6
	failedSignInWindow   = 300
	successAfterWindow   = 900
	removedDevices       = 10
	removedDevicesWindow = 600
	taskDevicesPattern   = `^(?:[5-9][0-9]|[1-9][0-9]{2,})\z`
	workHours            = "!07:00 - 19:00"
	weekend              = "weekends"
	auditReuseWindow     = 21600
	afterSessionWindow   = 1800
	adminGroups          = `^(?:sudo|wheel|admin)\z`
)

// SessionLetInGroup is the group of the rules a session a device let in
// raises (its own row, an unknown server, a direct session): the rules
// that follow a session look for any of them on the same agent.
const SessionLetInGroup = "neodesk_session_let_in"

// EndpointGroup is the group of the endpoint rules: detections on a
// device, which can raise NeoDesk alerts like any Wazuh alert (W84).
const EndpointGroup = "neodesk_endpoint"

// The lists the pack ships. NeoDesk fills them through Wazuh's API later;
// the pack ships each with a header and no entries.
const (
	ListServers         = "neodesk-servers"
	ListCriticalDevices = "neodesk-critical-devices"
	ListOperators       = "neodesk-operators"
	ListDeviceAgents    = "neodesk-device-agents"
	ListWorkHours       = "neodesk-work-hours"
)

// ListMaintained is the entry NeoDesk writes into a list a rule checks
// for an account's absence (not_match_key). Every event has integration
// = neodesk, so a rule that also looks up integration in the list does
// nothing while the list is empty, instead of alerting on every event.
const ListMaintained = "neodesk:maintained"

// List is one CDB list of the pack: a text file of lines "key:value" in
// etc/lists that Wazuh compiles.
type List struct {
	Name string
	// Key and Value say what a line holds; KeyPattern and ValuePattern
	// are what NeoDesk and people may write there (CDB keys can't hold
	// every character, see the README).
	Key, Value               string
	KeyPattern, ValuePattern string
	Description              string
	// Maintained marks a list a rule checks for absence: it carries
	// ListMaintained once NeoDesk keeps it.
	Maintained bool
}

// Key and value patterns of the lists. A CDB key ends at the first colon
// unless the whole key is in double quotes, and a double quote inside a
// key breaks the lookup (measured on 4.14.11). Wazuh's API takes a list
// (PUT /lists/files) only when every line is key:value with an unquoted
// key free of spaces, colons and quotes or a quoted one of letters,
// digits, _, -, : and spaces, and a value free of colons and quotes
// (validate_cdb_list in framework/wazuh/core/cdb_list.py at v4.14.11 and
// v4.10.5; APIListLine). The patterns stay inside that.
const (
	idPattern     = `^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`
	digitsPattern = `^[0-9]{1,20}$`
	hostPattern   = `^(?:[a-z0-9][a-z0-9.-]{0,252}|[0-9.]{7,15}|"[0-9a-f:]{2,39}")$`
	namePattern   = `^[^:"\x00-\x1f\x7f]{0,200}$`
)

// Placeholder is the one entry every list ships with. Wazuh's API refuses
// an empty list (error 1112) and lines without a colon (1800), so a list
// can't ship with a header or no lines. Its key starts with an underscore,
// which no key pattern of the lists allows: no device id, account id, host
// name or agent id can match it, and the rules stay quiet. NeoDesk drops
// it when it fills a list.
const Placeholder = "_neodesk_none:no entries yet"

// APIListLine is the pattern Wazuh's API holds every line of a list to
// (validate_cdb_list at v4.14.11 and v4.10.5), written for Go.
const APIListLine = `^(?:"[\w\-: ]+?"|[^:"\s]+):(?:"[\w\-: ]*?"|[^:"]*)$`

var lists = []List{
	{Name: ListServers, Key: "host name or address of a NeoDesk server or relay (IPv6 in double quotes)", Value: "server or relay",
		KeyPattern: hostPattern, ValuePattern: `^(?:server|relay)$`, Maintained: true,
		Description: "The NeoDesk servers and relays of this installation, for the endpoint rules of the device audit file."},
	{Name: ListCriticalDevices, Key: "NeoDesk device id", Value: "device name, for people reading the list",
		KeyPattern: idPattern, ValuePattern: namePattern,
		Description: "Devices whose remote sessions always raise an alert."},
	{Name: ListOperators, Key: "NeoDesk account id", Value: "user name, for people reading the list",
		KeyPattern: digitsPattern, ValuePattern: namePattern, Maintained: true,
		Description: "Accounts that already started fleet tasks; a large task by an account not in it raises an alert."},
	{Name: ListDeviceAgents, Key: "Wazuh agent id", Value: "NeoDesk device id",
		KeyPattern: digitsPattern, ValuePattern: idPattern,
		Description: "Which Wazuh agent runs on which NeoDesk device."},
	{Name: ListWorkHours, Key: "NeoDesk device id", Value: "device name, for people reading the list",
		KeyPattern: idPattern, ValuePattern: namePattern,
		Description: "Devices that are used only in working hours; a session outside them raises an alert."},
}

// Lists returns the lists the pack ships, in file order.
func Lists() []List { return append([]List(nil), lists...) }

// The device ids, accounts and addresses of the sequences. The ids of
// listed devices are no NeoDesk device ids, so an install's check can't
// meet them in a site's own lists.
const (
	seqServer    = "desk.example.com"
	seqCritical  = "vector-critical-device"
	seqWorkHours = "vector-work-hours-device"
	seqOther     = "vector-unlisted-device"
)

// correlationRows are the correlation rules, in offset order. Offsets
// come from CorrelationBlock (900 to 999).
//
// Every counting rule is scoped to one NeoDesk server: it compares
// neodesk.server.instance (same_field), so two NeoDesk servers that send
// to one Wazuh never add up. A field the event lacks fails same_field, so
// these rules need the target to send the instance with every event.
var correlationRows = []CorrelationRow{
	{
		Offset: 900, Key: "signin.failures_from_one_address", Category: SignIn, Level: 10,
		Description: "Many failed sign-ins from one address", MITRE: []string{"T1110"}, Compliance: tAuthFail,
		Groups:    []string{"authentication_failures"},
		On:        []Ref{evTree("signin.failed"), evTree("signin.blocked"), evTree("signin.second_factor_failed")},
		Frequency: failedSignIns, Counts: signInFailures, CountGroup: "authentication_failed", Timeframe: failedSignInWindow,
		Same: []string{"neodesk.actor.ip", instance}, After: NoParent,
		Patterns: []FieldPattern{{Field: "neodesk.actor.ip", Pattern: nonEmpty}},
		Constants: []Constant{
			{"failed sign-ins", fmt.Sprint(failedSignIns), "more than a person mistyping a password a few times, and below NeoDesk's own limits (10 per account and address, 30 per address in 15 minutes), so Wazuh sees the attempt while NeoDesk still lets it through"},
			{"time frame", fmt.Sprint(failedSignInWindow, " s"), "a burst of guesses, not a day of typos"},
		},
		Catches: "Password guessing from one address, also across several accounts (spraying): failed passwords, sign-ins blocked while an account or address is locked, and wrong second factors, at the console and the client, counted per NeoDesk server.",
		Misses:  "Guessing spread over many addresses (each IPv6 address counts on its own, not by /64), and slower than six tries in five minutes. Wazuh counts again after each alert: the 12th failure raises it again. Events without an address don't count.",
	},
	{
		Offset: 901, Key: "signin.success_after_failures", Category: SignIn, Level: 11,
		Description: "Signed in from an address right after many failed sign-ins from it", MITRE: []string{"T1110"}, Compliance: tAuthFail,
		Groups:    []string{"authentication_success"},
		On:        []Ref{evTree("signin.succeeded")},
		Frequency: failedSignIns, Counts: signInFailures, CountGroup: "authentication_failed", Timeframe: successAfterWindow,
		Same: []string{"neodesk.actor.ip", instance}, After: NoParent,
		Patterns: []FieldPattern{{Field: "neodesk.actor.ip", Pattern: nonEmpty}},
		Constants: []Constant{
			{"failed sign-ins before it", fmt.Sprint(failedSignIns - 1), "the sign-in and the five failures before it make the six of rule 900"},
			{"time frame", fmt.Sprint(successAfterWindow, " s"), "NeoDesk's own window for failed sign-ins (15 minutes)"},
		},
		Catches: "A guessed password: the first sign-in that works from an address with five or more failed sign-ins in the 15 minutes before, on the same NeoDesk server. It fires once: the failures it counted don't count again, so the colleagues signing in from the same office address afterwards stay quiet.",
		Misses:  "A success after fewer than five failures, from another address than the failures, or more than 15 minutes later. The level is 11 because Wazuh doesn't look at earlier events whose alert is at or above the rule's own level, and rule 900 rates the failures it counted 10.",
	},
	{
		Offset: 902, Key: "device.mass_removal", Category: Device, Level: 7,
		Description: "Many devices deleted or banned by one account (a bulk delete counts once)", Compliance: tDevice,
		On:        removals,
		Frequency: removedDevices, Counts: removals, CountGroup: "neodesk_device_removal", Timeframe: removedDevicesWindow,
		Same: []string{"neodesk.actor.id", instance}, After: NoParent,
		Constants: []Constant{
			{"deletions and bans", fmt.Sprint(removedDevices), "more than cleaning up a few old devices by hand"},
			{"time frame", fmt.Sprint(removedDevicesWindow, " s"), "an account removing many devices at once"},
		},
		Catches: "One account (or API token) deleting or banning devices one after another on one NeoDesk server.",
		Misses:  "A bulk delete is one audit entry and counts once, whatever number of devices it removed (its own rule raises it). Removals by several accounts are counted per account. Devices deleted or banned straight at the API server (peer_deleted, peer_banned) don't count: a removal in the console writes those entries too and would count twice.",
	},
	{
		Offset: 903, Key: "fleet.large_task_by_new_account", Category: Fleet, Level: 12,
		Description: "Fleet task for many devices started by an account that never started one", MITRE: []string{"T1072"}, Compliance: tFleet,
		On:       []Ref{ev("fleet.task_started")},
		Patterns: []FieldPattern{{Field: "neodesk.task.device_count", Pattern: taskDevicesPattern}},
		Lists: []ListCheck{
			{Field: "integration", List: ListOperators, Lookup: MatchKey},
			{Field: "neodesk.actor.id", List: ListOperators, Lookup: NotMatchKey},
		},
		After: NoParent,
		// Held: NeoDesk remembers itself who started a fleet task before and
		// sends security.first_fleet_task, which has a rule of its own.
		Held: "NeoDesk detects it: security.first_fleet_task",
		Constants: []Constant{
			{"devices", "50 or more", "a task larger than the trials and small groups a new admin starts with"},
		},
		Catches: "Nothing: Wazuh's rules have no memory of who started a fleet task before. NeoDesk has, and sends security.first_fleet_task.",
		Misses:  "Not written: the rule of security.first_fleet_task answers.",
	},
	{
		Offset: 904, Key: "session.outside_work_hours", Category: Session, Level: 7, Compliance: tSession,
		Description: "Remote session outside working hours to a device used only in them",
		On:          []Ref{ev("session.started")},
		Lists:       []ListCheck{{Field: "neodesk.device.id", List: ListWorkHours, Lookup: MatchKey}},
		Time:        workHours, After: NoParent,
		Constants: []Constant{
			{"working hours", "07:00 to 19:00", "a working day with room at both ends, on the Wazuh manager's clock and time zone; Wazuh counts both ends as inside, so 19:01 is the first minute outside"},
		},
		Catches: "A session to a device in neodesk-work-hours before 07:00 or after 19:00 on the manager's clock. When a session is at night on a weekend, this rule answers.",
		Misses:  "Devices not in the list (the list ships empty). The hours are the manager's local time when it processes the event, not the device's time zone. A device that is also in neodesk-critical-devices raises rule 906, which has the higher level.",
	},
	{
		Offset: 905, Key: "session.on_weekend", Category: Session, Level: 7, Compliance: tSession,
		Description: "Remote session on a weekend to a device used only in working hours",
		On:          []Ref{ev("session.started")},
		Lists:       []ListCheck{{Field: "neodesk.device.id", List: ListWorkHours, Lookup: MatchKey}},
		Weekday:     weekend, After: NoParent,
		Constants: []Constant{
			{"working days", "Monday to Friday", "Wazuh's weekday option, on the manager's clock"},
		},
		Catches: "A session to a device in neodesk-work-hours on a Saturday or Sunday during the day on the manager's clock (Wazuh takes the weekday from when it last received an event, which is now on a manager that gets events).",
		Misses:  "Devices not in the list, public holidays, and weekend nights, which rule 904 takes. A device that is also in neodesk-critical-devices raises rule 906.",
	},
	{
		Offset: 906, Key: "session.critical_device", Category: Session, Level: 8, Compliance: tSession,
		Description: "Remote session to a critical device",
		On:          []Ref{ev("session.started")},
		Lists:       []ListCheck{{Field: "neodesk.device.id", List: ListCriticalDevices, Lookup: MatchKey}},
		After:       NoParent,
		Catches:     "Every session to a device in neodesk-critical-devices, the device group the connection names.",
		Misses:      "Nothing while the list is empty. For a device also in neodesk-work-hours it answers outside working hours too: its level is higher than rules 904 and 905.",
	},
	{
		Offset: 907, Key: "audit.sequence_reused", Category: Admin, Level: 7, Compliance: tAuditCheck,
		Description: "Two different audit entries with the same sequence number: check the audit log",
		On:          auditChain, OnGroup: "neodesk_audit_chain",
		Frequency: 2, Counts: auditChain, CountGroup: "neodesk_audit_chain", Timeframe: auditReuseWindow,
		Same: []string{"neodesk.audit.seq", "neodesk.server.url", instance}, Different: []string{"neodesk.audit.hash"}, After: NoParent,
		Constants: []Constant{
			{"time frame", fmt.Sprint(auditReuseWindow, " s"), "a database put back to a backup of the same working day; Wazuh keeps every audit entry of the window in memory"},
		},
		Catches: "An audit log of one NeoDesk server that went backwards: an entry under a number Wazuh already got with other contents. It is an integrity anomaly to look at, not proof of tampering: a restore from a backup followed by new entries produces it too.",
		Misses:  "Wazuh can't compare numbers, so a log that only lost entries at its end, or went back further than six hours, isn't seen. The same entry delivered twice has the same hash and doesn't count. Entries another correlation rule already counted (the failed sign-ins of rule 900, the removals of rule 902) aren't compared: Wazuh hides an event from rules at or below the level of the rule that counted it.",
	},
	{
		// T1219, not its sub-technique T1219.002 (remote desktop software):
		// Wazuh 4.14.11's ATT&CK database lacks the sub-technique and
		// leaves the id out of the alert (measured).
		Offset: 908, Key: "session.unknown_id_server", Category: Session, Level: 12, Endpoint: true, Groups: []string{SessionLetInGroup},
		Description: "A device let in a session that came through an ID server not in neodesk-servers", MITRE: []string{"T1219"}, Compliance: tDetect,
		On: []Ref{ev("client.session.started")},
		Lists: []ListCheck{
			{Field: "integration", List: ListServers, Lookup: MatchKey},
			{Field: "neodesk_hosts.rendezvous", List: ListServers, Lookup: NotMatchKey},
		},
		After:   NoParent,
		Catches: "A NeoDesk or RustDesk-family client that reached the device through an ID server of someone else: the device's own audit file names the ID server that brought the session, and it isn't one of the hosts in neodesk-servers. The device decoder takes the host without its port.",
		Misses:  "Nothing while neodesk-servers lacks the line neodesk:maintained: an empty list would make every session unknown, so the rule stays quiet until someone keeps the list. Direct sessions to the device's own port name no server: rules 916 and 917 show them. A line from syslog or another file than the device audit file raises no device rule, so none of these.",
	},
	{
		Offset: 909, Key: "session.unknown_relay", Category: Session, Level: 12, Endpoint: true, Groups: []string{SessionLetInGroup},
		Description: "A device let in a session that came through a relay not in neodesk-servers", MITRE: []string{"T1219"}, Compliance: tDetect,
		On: []Ref{ev("client.session.started")},
		Lists: []ListCheck{
			{Field: "integration", List: ListServers, Lookup: MatchKey},
			{Field: "neodesk_hosts.relay", List: ListServers, Lookup: NotMatchKey},
		},
		After:   NoParent,
		Catches: "A relayed session whose relay isn't one of the hosts in neodesk-servers, also when the ID server is: someone else's relay sees the session's traffic. When the ID server is unknown too, rule 908 answers.",
		Misses:  "Nothing while neodesk-servers lacks the line neodesk:maintained. Peer-to-peer and direct sessions use no relay.",
	},
	{
		Offset: 910, Key: "device.admin_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "A member added to the Administrators group of a Windows device soon after a session let in there", MITRE: []string{"T1098"}, Compliance: tPrivilege,
		Stock: []int{60154}, FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		// 60154 also answers a member removed (4733): only an addition
		Patterns: []FieldPattern{{Field: "win.system.eventID", Pattern: `^4732\z`}},
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
		},
		Catches: "Wazuh's rule 60154 for event 4732 (a member added to the local Administrators group, S-1-5-32-544; 60154 also answers a removal, 4733, which this rule leaves out) on an agent whose device let in a session within the 30 minutes before. It needs the agent to read the Security channel with audit of security group management on (Windows does by default on servers, not always on desktops).",
		Misses:  "A new administrator made more than 30 minutes after the session started, or on another agent. Wazuh looks only at the same agent's earlier events. When a site's ruleset lacks rule 60154 (rule_exclude), Wazuh drops this rule with a warning.",
	},
	{
		Offset: 911, Key: "device.sudo_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "A user added to an admin group with usermod on a Linux device soon after a session let in there", MITRE: []string{"T1098"}, Compliance: tPrivilege,
		Stock: []int{2946}, MinWazuh: "4.14.0", FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		Patterns: []FieldPattern{{Field: "group", Pattern: adminGroups}},
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
			{"groups", "sudo, wheel, admin", "the groups whose members may become root on Debian, Ubuntu, Red Hat and their kin"},
		},
		Catches: "Wazuh's rule 2946 (usermod added a user to a group) for the sudo, wheel or admin group on an agent whose device let in a session within the 30 minutes before. The agent must read the authentication log (auth.log or secure).",
		Misses:  "Wazuh 4.10 has no rule 2946 and drops this rule with a warning; rule 915 covers gpasswd there. A user made root another way (an edited sudoers file, a new user with uid 0), or the change more than 30 minutes after the session started. macOS has no stock rule for this.",
	},

	{
		Offset: 912, Key: "device.log_cleared_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "A Windows event log cleared on a device soon after a session let in there", MITRE: []string{"T1070.001"}, Compliance: tAuditCheck,
		Stock: []int{63103, 63104}, FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
		},
		Catches: "Wazuh's rules 63103 (the Security log cleared, event 1102) and 63104 (another log cleared, event 104) on an agent whose device let in a session within the 30 minutes before.",
		Misses:  "Linux and macOS: Wazuh has no stock rule for a cleared log there. A log cleared more than 30 minutes after the session started.",
	},
	{
		Offset: 913, Key: "device.protection_off_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "Defender protection switched off on a Windows device soon after a session let in there", MITRE: []string{"T1562.001"}, Compliance: tDetect,
		Stock: []int{62152, 62157, 62159}, FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
		},
		Catches: "Wazuh's rules 62152, 62157 and 62159 (Defender's real-time protection or scanning switched off, events 5001, 5010, 5012) on an agent whose device let in a session within the 30 minutes before. The agent must read Defender's channel.",
		Misses:  "Other antivirus products, Linux and macOS (no stock rules), and protection switched off more than 30 minutes after the session started.",
	},
	{
		Offset: 914, Key: "device.firewall_off_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "The Windows firewall switched off on a device soon after a session let in there", MITRE: []string{"T1562.004"}, Compliance: tDetect,
		Stock: []int{67005}, FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
		},
		Catches: "Wazuh's rule 67005 (the Windows firewall switched off, event 2003) on an agent whose device let in a session within the 30 minutes before. The agent must read the firewall's channel.",
		Misses:  "Other firewalls, Linux and macOS, and a firewall switched off more than 30 minutes after the session started.",
	}, {
		Offset: 915, Key: "device.gpasswd_after_session", Category: Device, Level: 13, Endpoint: true,
		Description: "A user added to an admin group with gpasswd on a Linux device soon after a session let in there", MITRE: []string{"T1098"}, Compliance: tPrivilege,
		Stock: []int{2960}, FollowsGroup: SessionLetInGroup, Timeframe: afterSessionWindow, After: NoParent, Queue: true,
		Patterns: []FieldPattern{{Field: "group", Pattern: adminGroups}},
		Constants: []Constant{
			{"time frame", fmt.Sprint(afterSessionWindow, " s"), "what someone does right after getting in; a change late in a long session is not tied to it"},
			{"groups", "sudo, wheel, admin", "the groups whose members may become root on Debian, Ubuntu, Red Hat and their kin"},
		},
		Catches: "Wazuh's rule 2960 (gpasswd added a user to a group) for the sudo, wheel or admin group on an agent whose device let in a session within the 30 minutes before. The agent must read the authentication log.",
		Misses:  "A user made root another way, or the change more than 30 minutes after the session started. macOS has no stock rule for this.",
	}, {
		Offset: 916, Key: "session.direct", Category: Session, Level: 5, Endpoint: true, Groups: []string{SessionLetInGroup},
		Description: "A device let in a direct session to its own port, through no ID server or relay", Compliance: tSession,
		On:       []Ref{ev("client.session.started")},
		Patterns: []FieldPattern{{Field: "neodesk.session.route", Pattern: `^direct\z`}},
		After:    NoParent,
		Constants: []Constant{
			{"route", "direct", "the device's own word for a session that reached its port without any server"},
		},
		Catches: "A session that reached the device's own port without an ID server or relay: no server saw it, so only the device's audit file tells of it.",
		Misses:  "Nothing on its own; rule 917 answers instead once neodesk-servers is kept.",
	},
	{
		Offset: 917, Key: "session.direct_past_the_servers", Category: Session, Level: 10, Endpoint: true, Groups: []string{SessionLetInGroup},
		Description: "A device let in a direct session that bypassed the servers in neodesk-servers", MITRE: []string{"T1219"}, Compliance: tDetect,
		On:       []Ref{ev("client.session.started")},
		Patterns: []FieldPattern{{Field: "neodesk.session.route", Pattern: `^direct\z`}},
		Lists:    []ListCheck{{Field: "integration", List: ListServers, Lookup: MatchKey}},
		After:    NoParent,
		Constants: []Constant{
			{"route", "direct", "the device's own word for a session that reached its port without any server"},
		},
		Catches: "A direct session on a device whose administrators vouch for their servers by keeping neodesk-servers: the session came past every server they named.",
		Misses:  "Nothing while neodesk-servers lacks the line neodesk:maintained (rule 916 answers at level 5 then).",
	},
}

// instance is the field that scopes the counting rules to one NeoDesk
// server.
const instance = "neodesk.server.instance"

// nonEmpty is a pattern a field with any value passes: explicit empty
// strings don't count together.
const nonEmpty = `^.+\z`

var (
	signInFailures = []Ref{evTree("signin.failed"), evTree("signin.blocked"), evTree("signin.locked_out"), evTree("signin.second_factor_failed")}
	removals       = acts("device_deleted", "devices_bulk_deleted", "device_banned", "device_delete", "device_ban")
	auditChain     = []Ref{{Kind: Event, Key: auditEntry, Children: true, Chained: true}, evTree("signin.succeeded"), evTree("signin.failed"), evTree("signin.blocked"),
		evTree("signin.locked_out"), evTree("signin.second_factor_required"), evTree("signin.second_factor_failed")}
)

// Resolve gives the offsets of the rules a list of rows has: each row
// with a rule, and with Children the rows that hang under it. Rows
// without a rule and keys without a row are left out; missing lists the
// keys without a row.
func Resolve(refs []Ref) (offsets []int, missing []Ref) {
	seen := map[int]bool{}
	add := func(o int) {
		if !seen[o] {
			seen[o] = true
			offsets = append(offsets, o)
		}
	}
	for _, ref := range refs {
		r, ok := byKey[ref.Kind][ref.Key]
		if !ok {
			missing = append(missing, ref)
			continue
		}
		if r.Parent == NoParent {
			continue
		}
		add(r.Offset)
		if ref.Children {
			for _, c := range all {
				if c.Parent == r.Offset && ref.takes(c) {
					add(c.Offset)
				}
			}
		}
	}
	sort.Ints(offsets)
	return offsets, missing
}

func (c CorrelationRow) clone() CorrelationRow {
	c.MITRE = append([]string(nil), c.MITRE...)
	c.Compliance = c.Compliance.clone()
	c.Groups = append([]string(nil), c.Groups...)
	c.On = append([]Ref(nil), c.On...)
	c.Counts = append([]Ref(nil), c.Counts...)
	c.Same = append([]string(nil), c.Same...)
	c.Different = append([]string(nil), c.Different...)
	c.Patterns = append([]FieldPattern(nil), c.Patterns...)
	c.Lists = append([]ListCheck(nil), c.Lists...)
	c.Constants = append([]Constant(nil), c.Constants...)
	c.Pending = append([]Ref(nil), c.Pending...)
	c.Stock = append([]int(nil), c.Stock...)
	seqs := make([]Sequence, len(c.Sequences))
	for i, s := range c.Sequences {
		steps := make([]Step, len(s.Steps))
		for j, st := range s.Steps {
			st.Clocks = append([]ClockCase(nil), st.Clocks...)
			steps[j] = st
		}
		s.Steps = steps
		if s.Lists != nil {
			m := map[string][]string{}
			for k, v := range s.Lists {
				m[k] = append([]string{}, v...) // an empty list stays empty, not left alone
			}
			s.Lists = m
		}
		seqs[i] = s
	}
	c.Sequences = seqs
	return c
}

// Correlations returns the correlation rules in offset order, as copies,
// with their groups, pending rows and sequences filled in.
func Correlations() []CorrelationRow {
	out := make([]CorrelationRow, len(correlations))
	for i, c := range correlations {
		out[i] = c.clone()
	}
	return out
}

// correlations are correlationRows completed by buildCorrelations.
var correlations = buildCorrelations()

func buildCorrelations() []CorrelationRow {
	out := make([]CorrelationRow, len(correlationRows))
	for i, c := range correlationRows {
		c = c.clone()
		c.Groups = append([]string{"neodesk", "neodesk_" + string(c.Category), CorrelationGroup}, c.Groups...)
		_, m1 := Resolve(c.On)
		_, m2 := Resolve(c.Counts)
		c.Pending = append(m1, m2...)
		if c.Endpoint {
			c.Groups = append(c.Groups, EndpointGroup)
		}
		if c.Active() {
			c.Sequences = sequencesOf(c)
		}
		out[i] = c
	}
	return out
}

// addCountGroups puts each correlation's CountGroup on the rows it
// counts, so Wazuh's if_matched_group finds them. Called by build.
func addCountGroups(rows []Row) {
	for _, c := range correlationRows {
		if c.CountGroup == "" {
			continue
		}
		counted := map[string]bool{}
		for _, ref := range c.Counts {
			counted[string(ref.Kind)+" "+ref.Key] = true
		}
		parents := map[int]Ref{}
		for _, r := range rows {
			if counted[string(r.Kind)+" "+r.Key] {
				for _, ref := range c.Counts {
					if ref.Kind == r.Kind && ref.Key == r.Key && ref.Children {
						parents[r.Offset] = ref
					}
				}
			}
		}
		for i, r := range rows {
			ref, child := parents[r.Parent]
			if !counted[string(r.Kind)+" "+r.Key] && !(child && ref.takes(r)) {
				continue
			}
			if !slices.Contains(r.Groups, c.CountGroup) {
				rows[i].Groups = append(rows[i].Groups, c.CountGroup)
			}
		}
	}
}

// with returns an event line with fields set: a path to a value, nil
// removes it. Missing objects on the way are made.
func with(line []byte, set map[string]any) []byte {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		panic(err)
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, path := range keys {
		parts := strings.Split(path, ".")
		obj := m
		for _, p := range parts[:len(parts)-1] {
			next, ok := obj[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				obj[p] = next
			}
			obj = next
		}
		if set[path] == nil {
			delete(obj, parts[len(parts)-1])
		} else {
			obj[parts[len(parts)-1]] = set[path]
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

// rowSample is the sample of a row with fields set, and the row's offset.
func rowSample(kind Kind, key string, set map[string]any) ([]byte, int) {
	r, ok := byKey[kind][key]
	if !ok {
		panic("catalogue: no row " + string(kind) + " " + key)
	}
	return with(Sample(r), set), r.Offset
}

// step is a step that raises the row's own rule, or the correlation rule
// at offset when it is not NoParent.
func step(kind Kind, key string, set map[string]any, offset int) Step {
	e, own := rowSample(kind, key, set)
	if offset == NoParent {
		offset = own
	}
	return Step{Event: e, Offset: offset}
}

func repeat(n int, f func(i int) Step) []Step {
	out := make([]Step, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

// ip is an address of the documentation range 203.0.113.0/24.
func ip(n int) string { return fmt.Sprintf("203.0.113.%d", n) }

// sequencesOf are the test cases of an active correlation rule: one that
// fires, and the near misses that must not.
func sequencesOf(c CorrelationRow) []Sequence {
	none := NoParent
	at := func(addr, server string) map[string]any {
		return map[string]any{"neodesk.actor.ip": addr, instance: server}
	}
	failKeys := []string{"login_failed", "api_login_failed", "totp_failed", "api_login_blocked", "api_tfa_failed"}
	// failures are n failed sign-ins; the last of six raises 900
	failures := func(n int, set func(i int) map[string]any) []Step {
		return repeat(n, func(i int) Step {
			if i == failedSignIns-1 && set(0)["neodesk.actor.ip"] == set(i)["neodesk.actor.ip"] && set(0)[instance] == set(i)[instance] && set(i)["neodesk.actor.ip"] != nil {
				return step(AuditAction, failKeys[i%len(failKeys)], set(i), 900)
			}
			return step(AuditAction, failKeys[i%len(failKeys)], set(i), none)
		})
	}
	// atTheAPIServer is a sign-in step the server events feed sent as typ
	atTheAPIServer := func(typ, addr string, offset int) Step {
		return step(Event, typ, map[string]any{"neodesk.actor": map[string]any{"ip": addr}, instance: "nd-1",
			"neodesk.audit": map[string]any{"action": "auth_login_failed", "details": "target=o***a"}, "neodesk.event.action": "auth_login_failed"}, offset)
	}
	one := func(addr string) func(int) map[string]any {
		return func(int) map[string]any { return at(addr, "nd-1") }
	}
	switch c.Offset {
	case 900:
		return []Sequence{
			{Name: "failed sign-ins from one address", Fires: true, Steps: failures(failedSignIns, one(ip(10)))},
			{Name: "one failed sign-in short", Steps: failures(failedSignIns-1, one(ip(11)))},
			{Name: "as many failed sign-ins from different addresses", Steps: failures(failedSignIns, func(i int) map[string]any { return at(ip(20+i), "nd-1") })},
			{Name: "as many failed sign-ins from one address on two NeoDesk servers", Steps: failures(failedSignIns, func(i int) map[string]any {
				return at(ip(12), []string{"nd-1", "nd-2"}[i%2])
			})},
			{Name: "as many failed sign-ins without an address", Steps: failures(failedSignIns, func(int) map[string]any {
				return map[string]any{"neodesk.actor": nil}
			})},
			{Name: "failed sign-ins at the API server from one address", Fires: true, Steps: repeat(failedSignIns, func(i int) Step {
				if i == failedSignIns-1 {
					return atTheAPIServer("signin.second_factor_failed", ip(13), 900)
				}
				return atTheAPIServer([]string{"signin.failed", "signin.second_factor_failed"}[i%2], ip(13), none)
			})},
			{Name: "as many second factors asked for by the API server from one address", Steps: repeat(failedSignIns, func(int) Step {
				return atTheAPIServer("signin.second_factor_required", ip(14), none)
			})},
		}
	case 901:
		success := func(addr, server string, offset int) Step {
			return step(AuditAction, "login", at(addr, server), offset)
		}
		return []Sequence{
			{Name: "sign-ins after failed sign-ins from the same address: only the first raises it", Fires: true,
				Steps: append(failures(failedSignIns, one(ip(30))), success(ip(30), "nd-1", c.Offset), success(ip(30), "nd-1", none))},
			{Name: "a sign-in after failed sign-ins from the same address", Fires: true,
				Steps: append(failures(failedSignIns, one(ip(34))), success(ip(34), "nd-1", c.Offset))},
			{Name: "a sign-in after one failed sign-in too few", Steps: append(failures(failedSignIns-2, one(ip(31))), success(ip(31), "nd-1", none))},
			{Name: "a sign-in from another address than the failed ones", Steps: append(failures(failedSignIns, one(ip(32))), success(ip(33), "nd-1", none))},
			{Name: "a sign-in on another NeoDesk server than the failed ones", Steps: append(failures(failedSignIns, one(ip(35))), success(ip(35), "nd-2", none))},
		}
	case 902:
		removal := func(actor func(i int) string, server func(i int) string, fires bool) func(int) Step {
			return func(i int) Step {
				key := []string{"device_deleted", "device_banned", "devices_bulk_deleted"}[i%3]
				set := map[string]any{"neodesk.actor.id": actor(i), "neodesk.actor.ip": ip(40), instance: server(i)}
				if fires && i == removedDevices-1 {
					return step(AuditAction, key, set, c.Offset)
				}
				return step(AuditAction, key, set, none)
			}
		}
		account := func(int) string { return "41" }
		nd1 := func(int) string { return "nd-1" }
		return []Sequence{
			{Name: "devices deleted and banned by one account", Fires: true, Steps: repeat(removedDevices, removal(account, nd1, true))},
			{Name: "one removal short", Steps: repeat(removedDevices-1, removal(account, nd1, false))},
			{Name: "as many removals by different accounts", Steps: repeat(removedDevices, removal(func(i int) string { return fmt.Sprint(50 + i) }, nd1, false))},
			{Name: "as many removals by one account on two NeoDesk servers", Steps: repeat(removedDevices, removal(account, func(i int) string {
				return []string{"nd-1", "nd-2"}[i%2]
			}, false))},
		}
	case 904, 905:
		session := func(device string) Step {
			return step(Event, "session.started", map[string]any{"neodesk.device.id": device, "neodesk.actor.name": "vector-hours"}, none)
		}
		// A session at night on a weekend raises 904: of two rules of
		// the same level, Wazuh tries the one loaded first
		listed := session(seqWorkHours)
		listed.Clocks = []ClockCase{{Clock: "time " + workHours, Offset: 904}, {Clock: "weekday " + weekend, Offset: 905}}
		hours := map[string][]string{ListWorkHours: {seqWorkHours + ":Front desk"}}
		return []Sequence{
			{Name: "a session to a device of the list, by the manager's clock", Fires: true, Lists: hours, Steps: []Step{listed}},
			{Name: "a session to a device not in the list", Lists: hours, Steps: []Step{session(seqOther)}},
			{Name: "a session while the list holds only its placeholder", Lists: map[string][]string{ListWorkHours: {Placeholder}}, Steps: []Step{session(seqWorkHours)}},
		}
	case 906:
		session := func(device string, offset int) Step {
			return step(Event, "session.started", map[string]any{"neodesk.device.id": device, "neodesk.actor.name": "vector-critical"}, offset)
		}
		return []Sequence{
			{Name: "a session to a critical device", Fires: true,
				Lists: map[string][]string{ListCriticalDevices: {seqCritical + ":Domain controller"}, ListWorkHours: {Placeholder}},
				Steps: []Step{session(seqCritical, c.Offset)}},
			{Name: "a session to a device not in the list", Lists: map[string][]string{ListCriticalDevices: {seqCritical + ":Domain controller"}},
				Steps: []Step{session(seqOther, none)}},
			{Name: "a session while the list holds only its placeholder", Lists: map[string][]string{ListCriticalDevices: {Placeholder}}, Steps: []Step{session(seqCritical, none)}},
		}
	case 908, 909:
		session := func(set map[string]any, offset int) Step {
			return step(Event, "client.session.started", set, offset)
		}
		via := func(rendezvous, relay string) map[string]any {
			return map[string]any{"neodesk.session.rendezvous_server": rendezvous, "neodesk.session.relay_server": relay}
		}
		kept := map[string][]string{ListServers: {ListMaintained, seqServer + ":server", `"2001:db8::7":relay`}}
		unkept := map[string][]string{ListServers: {seqServer + ":server", `"2001:db8::7":relay`}}
		shipped := map[string][]string{ListServers: {Placeholder}}
		own := NoParent
		if c.Offset == 908 {
			return []Sequence{
				{Name: "a session through an ID server not in the list", Fires: true, JSONOnly: true, Lists: kept,
					Steps: []Step{session(via("other.example.net:21116", seqServer+":21117"), c.Offset)}},
				{Name: "a session through a listed ID server and relay", JSONOnly: true, Lists: kept,
					Steps: []Step{session(via(seqServer+":21116", seqServer+":21117"), own)}},
				{Name: "a session through a listed ID server written with a trailing dot", JSONOnly: true, Lists: kept,
					Steps: []Step{session(via(seqServer+".:21116", seqServer+".:21117"), own)}},
				{Name: "a session through a listed ID server written with a scheme", JSONOnly: true, Lists: kept,
					Steps: []Step{session(via("wss://"+seqServer+":21116", "wss://"+seqServer), own)}},
				{Name: "a session through an unknown ID server while the list holds only its placeholder", JSONOnly: true, Lists: shipped,
					Steps: []Step{session(via("other.example.net:21116", seqServer+":21117"), own)}},
				{Name: "a session through an unknown ID server while the list has hosts but not neodesk:maintained", JSONOnly: true, Lists: unkept,
					Steps: []Step{session(via("other.example.net:21116", seqServer+":21117"), own)}},
				// rule 917 answers a direct session while the list is kept
				{Name: "a direct session to the device's own port", JSONOnly: true, Lists: kept,
					Steps: []Step{session(map[string]any{"neodesk.session.route": "direct", "neodesk.session.rendezvous_server": nil,
						"neodesk.session.relay_server": nil}, 917)}},
			}
		}
		return []Sequence{
			{Name: "a session through a listed ID server and a relay not in the list", Fires: true, JSONOnly: true, Lists: kept,
				Steps: []Step{session(via(seqServer+":21116", "relay.example.net:21117"), c.Offset)}},
			{Name: "a session through a listed IPv6 relay", JSONOnly: true, Lists: kept,
				Steps: []Step{session(via(seqServer+":21116", "[2001:db8::7]:21117"), own)}},
			{Name: "a peer-to-peer session without a relay", JSONOnly: true, Lists: kept,
				Steps: []Step{session(map[string]any{"neodesk.session.route": "p2p", "neodesk.session.rendezvous_server": seqServer + ":21116",
					"neodesk.session.relay_server": nil}, own)}},
			{Name: "a session through an unknown relay while the list holds only its placeholder", JSONOnly: true, Lists: shipped,
				Steps: []Step{session(via(seqServer+":21116", "relay.example.net:21117"), own)}},
		}
	case 910, 911, 912, 913, 914, 915:
		session := func(agent string) Step {
			st := step(Event, "client.session.started", nil, none)
			st.Agent = agent
			return st
		}
		// stock is an event the agent reports itself: it raises the rule
		// when fires, otherwise Wazuh's own rule
		stock := func(agent string, ev StockEvent, own int, fires bool) Step {
			st := Step{Stock: &ev, Agent: agent, Offset: none, StockRule: own}
			if fires {
				st.Offset, st.StockRule = c.Offset, 0
			}
			return st
		}
		var hit, miss StockEvent
		var hitRule, missRule, aloneRule int
		var more []Sequence
		switch c.Offset {
		case 910:
			hit, hitRule = windowsGroupAdd("S-1-5-32-544", "Administrators"), 60154
			miss, missRule = windowsGroupAdd("S-1-5-32-545", "Users"), 60170
			aloneRule = 60154
			direct := step(Event, "client.session.started", map[string]any{"neodesk.session.route": "direct",
				"neodesk.session.rendezvous_server": nil, "neodesk.session.relay_server": nil}, 916)
			direct.Agent = "a"
			unknown := step(Event, "client.session.started", map[string]any{"neodesk.session.rendezvous_server": "other.example.net:21116"}, 908)
			unknown.Agent = "a"
			more = append(more,
				Sequence{Name: "a session, then a member removed from the Administrators group",
					Steps: []Step{session("a"), stock("a", windowsGroupRemove("S-1-5-32-544", "Administrators"), 60154, false)}},
				Sequence{Name: "a direct session, then the change", Fires: true,
					Lists: map[string][]string{ListServers: {Placeholder}},
					Steps: []Step{direct, stock("a", hit, hitRule, true)}},
				Sequence{Name: "a session through an unknown ID server, then the change", Fires: true,
					Lists: map[string][]string{ListServers: {ListMaintained, seqServer + ":server"}},
					Steps: []Step{unknown, stock("a", hit, hitRule, true)}})
		case 911:
			hit, hitRule = linuxLine("usermod[4242]: add 'vector-user' to group 'sudo'"), 2947
			miss, missRule = linuxLine("useradd[4241]: new user: name=vector-user, UID=1001, GID=1001, home=/home/vector-user, shell=/bin/bash"), 5902
			aloneRule = 2947
		case 915:
			// 2960 itself is level 2 and writes no alert; 2961 is its
			// child for the group sudo
			hit, hitRule = linuxLine("gpasswd[4243]: user vector-user added by root to group sudo"), 2961
			miss, missRule = linuxLine("useradd[4241]: new user: name=vector-user, UID=1001, GID=1001, home=/home/vector-user, shell=/bin/bash"), 5902
			aloneRule = 2961
			more = append(more, Sequence{Name: "gpasswd adds a user to wheel after a session", Fires: true,
				Steps: []Step{session("a"), stock("a", linuxLine("gpasswd[4244]: user vector-user added by root to group wheel"), 2960, true)}})
		case 912:
			hit, hitRule = windowsEvent("Microsoft-Windows-Eventlog", 1102, "Security", "0x4020000000000000", 4, [][2]string{{"SubjectUserName", "vector-user"}}), 63103
			miss, missRule = firewallRuleAdded(), 67006
			aloneRule = 63103
			more = append(more, Sequence{Name: "another log cleared after a session", Fires: true,
				Steps: []Step{session("a"), stock("a", windowsEvent("Microsoft-Windows-Eventlog", 104, "System", "0x8000000000000000", 4,
					[][2]string{{"SubjectUserName", "vector-user"}, {"Channel", "Application"}}), 63104, true)}})
		case 913:
			hit, hitRule = defenderOff(), 62152
			miss, missRule = firewallRuleAdded(), 67006
			aloneRule = 62152
		case 914:
			hit, hitRule = windowsEvent("Microsoft-Windows-Windows Firewall With Advanced Security", 2003,
				"Microsoft-Windows-Windows Firewall With Advanced Security/Firewall", "0x8000020000000000", 4,
				[][2]string{{"SettingType", "1"}, {"SettingValueString", "No"}, {"SettingValue", "0"}}), 67005
			miss, missRule = firewallRuleAdded(), 67006
			aloneRule = 67005
		}
		return append([]Sequence{
			{Name: "a session, then the change on the same agent", Fires: true, Steps: []Step{session("a"), stock("a", hit, hitRule, true)}},
			{Name: "the change without a session before it", Steps: []Step{stock("a", hit, aloneRule, false)}},
			{Name: "a session on one agent, the change on another", Steps: []Step{session("a"), stock("b", hit, aloneRule, false)}},
			{Name: "a session, then another change on the same agent", Steps: []Step{session("a"), stock("a", miss, missRule, false)}},
		}, more...)
	case 916, 917:
		direct := func(offset int) Step {
			return step(Event, "client.session.started", map[string]any{"neodesk.session.route": "direct",
				"neodesk.session.rendezvous_server": nil, "neodesk.session.relay_server": nil}, offset)
		}
		relayed := step(Event, "client.session.started", nil, NoParent)
		kept := map[string][]string{ListServers: {ListMaintained, seqServer + ":server", seqServer + ":relay"}}
		shipped := map[string][]string{ListServers: {Placeholder}}
		if c.Offset == 916 {
			return []Sequence{
				{Name: "a direct session while the list is not kept", Fires: true, JSONOnly: true, Lists: shipped, Steps: []Step{direct(916)}},
				{Name: "a relayed session through the listed servers", JSONOnly: true, Lists: kept, Steps: []Step{relayed}},
			}
		}
		return []Sequence{
			{Name: "a direct session while the list is kept", Fires: true, JSONOnly: true, Lists: kept, Steps: []Step{direct(917)}},
			{Name: "a direct session while the list is not kept", JSONOnly: true, Lists: shipped, Steps: []Step{direct(916)}},
			{Name: "a relayed session through the listed servers", JSONOnly: true, Lists: kept, Steps: []Step{relayed}},
		}
	case 907:
		entry := func(seq int, hash, server string, offset int) Step {
			return step(AuditAction, "audit_log_exported", map[string]any{"neodesk.audit.seq": seq,
				"neodesk.audit.hash": strings.Repeat(hash, 32), "neodesk.server.url": "https://desk.example.com", instance: server}, offset)
		}
		return []Sequence{
			{Name: "the same sequence number with another hash", Fires: true,
				Steps: []Step{entry(9001, "a1", "nd-1", none), entry(9002, "a2", "nd-1", none), entry(9001, "b1", "nd-1", c.Offset)}},
			{Name: "the same entry sent twice", Steps: []Step{entry(9101, "c1", "nd-1", none), entry(9101, "c1", "nd-1", none)}},
			{Name: "the same sequence number from another NeoDesk server behind the same address", Steps: []Step{entry(9201, "d1", "nd-1", none), entry(9201, "d2", "nd-2", none)}},
		}
	}
	return nil
}
