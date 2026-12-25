package catalogue

import (
	"sort"
	"strings"
)

// DefaultBase is the first Wazuh rule id of the content pack. The export
// takes another base for servers whose range is taken.
const DefaultBase = 117000

// Size is how many rule ids the content pack uses from its base: offsets
// run from 0 to Size-1.
const Size = 1000

// Kind tells what a row describes.
type Kind string

const (
	// Event is a row of an event type of the event queue
	// (integrations.Type).
	Event Kind = "event"
	// AuditAction is a row of an action of the audit log or of the signal
	// server's server events.
	AuditAction Kind = "audit_action"
)

// Category is what a row is about. Each has a level 0 rule under the
// root rule and a Wazuh group neodesk_<category>.
type Category string

const (
	Session     Category = "session"     // remote sessions to devices
	SignIn      Category = "signin"      // sign-ins and the console's own sessions, two factor, passwords
	Admin       Category = "admin"       // accounts, roles, organizations, settings of the server
	Fleet       Category = "fleet"       // fleet tasks, workflows, commands, app releases for devices
	Device      Category = "device"      // devices joining, leaving, changing; access to them
	Security    Category = "security"    // what the server refused or detected
	Response    Category = "response"    // actions taken on a device because of an alert
	Alert       Category = "alert"       // NeoDesk's alerts, alert rules, maintenance windows
	Support     Category = "support"     // tickets, help requests, chat
	Integration Category = "integration" // the delivery to Wazuh itself
)

// Feed is where an audit action is written, which decides how it can
// reach Wazuh.
type Feed string

const (
	// AuditLog is the console's sealed audit_log table. The audit feed
	// sends its entries as audit.entry or signin.* events, with their
	// place in the hash chain.
	AuditLog Feed = "audit_log"
	// ServerEvents is the signal server's server_events table. The server
	// events feed sends its rows as audit.entry, without a place in the
	// hash chain; an action another event type sends (Row.CarriedBy) is
	// left out.
	ServerEvents Feed = "server_events"
)

// Predicate is one condition of a rule on a field of the event: the field
// has the value, or with Negate has another value. A field the event
// doesn't have fails both, as in Wazuh.
type Predicate struct {
	Field  string
	Value  string
	Negate bool
}

// NoParent is the parent of the root rule, and of rows whose events
// nothing sends yet: the content pack has no rule for them.
const NoParent = -1

// RootOffset is the offset of the level 0 root rule that matches every
// NeoDesk event.
const RootOffset = 0

// Rule is the root rule or a category rule: level 0 rules that only sort
// events on their way down the tree.
type Rule struct {
	Offset      int
	Parent      int
	Match       []Predicate
	Category    Category // "" for the root rule
	Description string
}

// Root returns the root rule.
func Root() Rule {
	return Rule{Offset: RootOffset, Parent: NoParent, Description: "NeoDesk events",
		Match: []Predicate{{Field: "integration", Value: "neodesk"}}}
}

var categoryOffsets = []struct {
	c      Category
	offset int
	desc   string
}{
	{Session, 1, "NeoDesk remote sessions"},
	{SignIn, 2, "NeoDesk sign-ins"},
	{Admin, 3, "NeoDesk administration"},
	{Fleet, 4, "NeoDesk fleet tasks"},
	{Device, 5, "NeoDesk devices"},
	{Security, 6, "NeoDesk security detections"},
	{Response, 7, "NeoDesk responses"},
	{Alert, 8, "NeoDesk alerts"},
	{Support, 9, "NeoDesk support"},
	{Integration, 10, "NeoDesk integration events"},
}

// auditEntry is the event type of the audit log's entries that are no
// sign-in. Its rule hangs under the root, not under a category: its
// entries carry their action's own category.
const auditEntry = "audit.entry"

// Categories returns the category rules in offset order. A category rule
// matches the category of every event but audit.entry, whose rule sits
// beside them under the root.
func Categories() []Rule {
	out := make([]Rule, len(categoryOffsets))
	for i, c := range categoryOffsets {
		out[i] = Rule{Offset: c.offset, Parent: RootOffset, Category: c.c, Description: c.desc, Match: []Predicate{
			{Field: "neodesk.event.category", Value: string(c.c)},
			{Field: "neodesk.event.type", Value: auditEntry, Negate: true},
		}}
	}
	return out
}

func categoryOffset(c Category) int {
	for _, x := range categoryOffsets {
		if x.c == c {
			return x.offset
		}
	}
	return NoParent
}

// Block is a range of rule id offsets kept for one kind of rule.
type Block struct {
	Name        string
	First, Last int
}

// Contains reports whether offset is inside the block.
func (b Block) Contains(offset int) bool { return offset >= b.First && offset <= b.Last }

var blocks = [...]Block{
	{"root and categories", 0, 49},
	{"event types", 50, 199},
	{"audit actions", 200, 899},
	{"correlation rules", 900, 999},
}

// Blocks returns the blocks of rule id offsets in offset order.
func Blocks() []Block { return append([]Block(nil), blocks[:]...) }

// RootBlock is the block of the root rule and the category rules.
func RootBlock() Block { return blocks[0] }

// EventBlock is the block of the event type rows.
func EventBlock() Block { return blocks[1] }

// AuditActionBlock is the block of the audit action rows.
func AuditActionBlock() Block { return blocks[2] }

// CorrelationBlock is kept for the correlation rules of the content pack.
func CorrelationBlock() Block { return blocks[3] }

// BlockOf is the block of a kind's rows.
func BlockOf(k Kind) Block {
	switch k {
	case Event:
		return EventBlock()
	case Correlation:
		return CorrelationBlock()
	}
	return AuditActionBlock()
}

// Compliance holds the compliance tags of a rule. Wazuh 4.x takes them as
// prefixed group names (pci_dss_10.2.4, gdpr_IV_32.2, hipaa_164.312.b,
// nist_800_53_AC.7, tsc_CC6.1) and makes rule.pci_dss and the others of
// them; the pack generator writes the prefixes.
type Compliance struct {
	PCIDSS    []string // PCI DSS 3.2.1 requirement
	GDPR      []string // GDPR article
	HIPAA     []string // HIPAA section
	NIST80053 []string // NIST SP 800-53 control
	TSC       []string // AICPA trust services criteria
}

// Empty reports whether the rule has no compliance tag.
func (c Compliance) Empty() bool {
	return len(c.PCIDSS)+len(c.GDPR)+len(c.HIPAA)+len(c.NIST80053)+len(c.TSC) == 0
}

func (c Compliance) clone() Compliance {
	cp := func(s []string) []string { return append([]string(nil), s...) }
	return Compliance{cp(c.PCIDSS), cp(c.GDPR), cp(c.HIPAA), cp(c.NIST80053), cp(c.TSC)}
}

// Row is one event type or audit action with its Wazuh rule.
type Row struct {
	// Offset is the rule id minus the base. It is given once and never to
	// anything else, also after this row is gone: people write their own
	// rules on top of ours.
	Offset int
	// Key is the event type, or the audit action as the table stores it.
	Key  string
	Kind Kind
	// Type is the event type the row's events go out as: Key for an event
	// type, audit.entry or a signin.* type for an audit action, "" for one
	// of the server events that nothing sends: another event type carries
	// it, or no code writes it any more.
	Type     string
	Category Category
	// Level is the Wazuh rule level: 3 for routine work, 5 to 8 for
	// changes to access, 10 and up for detections.
	Level int
	// Description is the rule description in plain English, without the
	// "NeoDesk: " the content pack puts before it.
	Description string
	// MITRE are ATT&CK technique ids, only on rows that describe
	// something suspicious.
	MITRE      []string
	Compliance Compliance
	// Groups are the rule's Wazuh groups: neodesk, neodesk_<category>,
	// and Wazuh's authentication_success or authentication_failed for
	// sign-ins.
	Groups []string
	// Parent is the offset of the rule this one is a child of, NoParent
	// when nothing sends the row's events yet.
	Parent int
	// Match is what the rule checks on top of its parent's conditions.
	Match []Predicate
	// Feeds are where an audit action is written; nil for event types.
	Feeds []Feed
	// Historical marks an audit action no code writes any more. Its row
	// stays because entries written before can still be forwarded.
	Historical bool
	// About marks an action of the audit log whose every entry names the
	// account it is about (target_user).
	About bool
	// Anonymous marks an action of the audit log whose entries name no
	// acting account: a failed sign-in, a job of the server.
	Anonymous bool
	// CarriedBy is the event type of the queue that sends the incident an
	// action of the server events records (session.refused for
	// connection_denied), "" when none does. The content pack writes one
	// rule for the incident: the event type's.
	CarriedBy string
	// Device marks an event type the NeoDesk app writes to the device
	// audit file (neodesk.event.origin device), not the server: its
	// sample is the app's own (DeviceEvents).
	Device bool
	// Location, when set, is a PCRE2 pattern the event's location must
	// match (Wazuh's <location>): a device row takes only lines the agent
	// read from the device audit file (DeviceAuditLocation).
	Location string
}

func (r Row) clone() Row {
	r.MITRE = append([]string(nil), r.MITRE...)
	r.Groups = append([]string(nil), r.Groups...)
	r.Match = append([]Predicate(nil), r.Match...)
	r.Feeds = append([]Feed(nil), r.Feeds...)
	r.Compliance = r.Compliance.clone()
	return r
}

// Rows returns every row in rule id order, as copies.
func Rows() []Row {
	out := make([]Row, len(all))
	for i, r := range all {
		out[i] = r.clone()
	}
	return out
}

// Lookup returns the row of an event type or audit action.
func Lookup(kind Kind, key string) (Row, bool) {
	r, ok := byKey[kind][key]
	if !ok {
		return Row{}, false
	}
	return r.clone(), true
}

// Vector is a row's sample as a test vector: the event line, and the
// rule the content pack must raise for it.
type Vector struct {
	Key  string
	Kind Kind
	// Event is one line of JSON in the field table's form, without the
	// newline.
	Event  []byte
	Offset int
	Level  int
	Groups []string
}

// Vectors returns a vector per row that has a rule (a parent), in rule id
// order.
func Vectors() []Vector {
	var out []Vector
	for _, r := range all {
		if r.Parent == NoParent {
			continue
		}
		out = append(out, Vector{Key: r.Key, Kind: r.Kind, Event: Sample(r), Offset: r.Offset, Level: r.Level,
			Groups: append([]string(nil), r.Groups...)})
	}
	return out
}

// all is every row in offset order; byKey finds them.
var all, byKey = build()

func build() ([]Row, map[Kind]map[string]Row) {
	rows := make([]Row, 0, len(eventRows)+len(deviceRows)+len(auditRows))
	for _, d := range eventRows {
		rows = append(rows, d.row(Event, nil))
	}
	for _, d := range deviceRows {
		rows = append(rows, d.row(Event, nil))
	}
	idx := map[Kind]map[string]Row{Event: {}, AuditAction: {}}
	for _, r := range rows {
		idx[Event][r.Key] = r
	}
	for _, d := range auditRows {
		rows = append(rows, d.row(AuditAction, idx[Event]))
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Offset < rows[j].Offset })
	addCountGroups(rows)
	for _, r := range rows {
		idx[r.Kind][r.Key] = r
	}
	return rows, idx
}

// def is a row as the tables write it.
type def struct {
	offset     int
	key        string
	category   Category
	level      int
	tags       Compliance
	desc       string
	mitre      []string
	feeds      []Feed // nil: the audit log
	historical bool
	target     bool // About
	noUser     bool // Anonymous
	carried    string
	fromDevice bool     // Device
	groups     []string // groups beyond neodesk and neodesk_<category>
}

// device marks an event type of the device audit file.
func (d def) device() def {
	d.fromDevice = true
	return d
}

// alsoIn puts the row's rule into more Wazuh groups than its category's.
func (d def) alsoIn(groups ...string) def {
	d.groups = append(append([]string(nil), d.groups...), groups...)
	return d
}

// about marks an action whose entries always name the account they are
// about.
func (d def) about() def {
	d.target = true
	return d
}

// anonymous marks an action whose entries name no acting account.
func (d def) anonymous() def {
	d.noUser = true
	return d
}

// serverEvents marks an action that only the signal server's server
// events have.
func (d def) serverEvents() def {
	d.feeds = []Feed{ServerEvents}
	return d
}

// bothFeeds marks an action written to the audit log and to the server
// events.
func (d def) bothFeeds() def {
	d.feeds = []Feed{AuditLog, ServerEvents}
	return d
}

// carriedBy names the event type that sends the incident a server
// events action records (Row.CarriedBy).
func (d def) carriedBy(eventType string) def {
	d.carried = eventType
	return d
}

// historic marks an action no code writes any more.
func (d def) historic() def {
	d.historical = true
	return d
}

// row completes a def: its type, place in the tree and groups.
func (d def) row(k Kind, types map[string]Row) Row {
	r := Row{Offset: d.offset, Key: d.key, Kind: k, Category: d.category, Level: d.level,
		Description: d.desc, MITRE: d.mitre, Compliance: d.tags, Historical: d.historical, About: d.target, Anonymous: d.noUser,
		CarriedBy: d.carried, Device: d.fromDevice}
	if d.fromDevice {
		r.Location = DeviceAuditLocation
	}
	switch {
	case k == Event && d.key == auditEntry:
		r.Type, r.Parent = d.key, RootOffset
		r.Match = []Predicate{{Field: "neodesk.event.type", Value: d.key}}
	case k == Event:
		r.Type, r.Parent = d.key, categoryOffset(d.category)
		r.Match = []Predicate{{Field: "neodesk.event.type", Value: d.key}}
	default:
		r.Feeds = d.feeds
		if r.Feeds == nil {
			r.Feeds = []Feed{AuditLog}
		}
		r.Parent = NoParent
		switch {
		case r.Feeds[0] == AuditLog:
			r.Type = auditType(d.key)
			r.Parent = types[r.Type].Offset
		case !d.historical && d.carried == "":
			r.Type = auditEntry
			r.Parent = types[r.Type].Offset
		}
		r.Match = []Predicate{{Field: "neodesk.audit.action", Value: d.key}}
	}
	r.Groups = append([]string{"neodesk", "neodesk_" + string(d.category)}, d.groups...)
	switch {
	case r.Type == "signin.succeeded":
		r.Groups = append(r.Groups, "authentication_success")
	case strings.HasPrefix(r.Type, "signin.") && r.Type != "signin.second_factor_required":
		r.Groups = append(r.Groups, "authentication_failed")
	}
	return r
}

// signInActions are the audit actions that go out as signin.* events,
// as integrations.AuditType sorts them; every other action of the audit
// log goes out as audit.entry. TestAuditRowsHangUnderTheirType holds the
// two together.
var signInActions = map[string]string{
	"login":                           "signin.succeeded",
	"operator_login":                  "signin.succeeded",
	"api_login_success":               "signin.succeeded",
	"api_login_success_totp_bypassed": "signin.succeeded",
	"login_failed":                    "signin.failed",
	"api_login_failed":                "signin.failed",
	"api_login_banned_device":         "signin.failed",
	"login_blocked":                   "signin.blocked",
	"api_login_blocked":               "signin.blocked",
	"login_locked_out":                "signin.locked_out",
	"login_second_factor":             "signin.second_factor_required",
	"api_login_tfa_required":          "signin.second_factor_required",
	"totp_failed":                     "signin.second_factor_failed",
	"api_tfa_failed":                  "signin.second_factor_failed",
	"totp_unavailable":                "signin.second_factor_failed",
}

// auditType is the event type an action of the audit log goes out as.
func auditType(action string) string {
	if t, ok := signInActions[action]; ok {
		return t
	}
	return auditEntry
}

// row is a row as the tables write it: offset, key, category, level,
// compliance tags, description and, only for something suspicious, MITRE
// ATT&CK technique ids.
func row(offset int, key string, c Category, level int, tags Compliance, desc string, mitre ...string) def {
	return def{offset: offset, key: key, category: c, level: level, tags: tags, desc: desc, mitre: mitre}
}
