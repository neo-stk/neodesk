package catalogue

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// FieldType is the one type a field has in every release. The Wazuh
// indexer maps a field when it first sees it, and a later value of
// another type drops the whole alert without a word.
type FieldType string

const (
	// String is a JSON string. Yes and no are the strings "yes" and "no".
	String FieldType = "string"
	// Number is a JSON number without a fraction or exponent.
	Number FieldType = "number"
)

// Field is one field of the event NeoDesk sends to Wazuh.
type Field struct {
	// Path is the field's place in the JSON object, dotted
	// ("neodesk.event.type"). Wazuh shows it under data.<Path>.
	// "neodesk.device.fields.*" stands for the custom device fields, one
	// field per key.
	Path string
	Type FieldType
	// Values, when set, are the only values the field takes, written as
	// JSON gives them (a number as its digits).
	Values []string
	// Time marks a time in the form the console writes everywhere: RFC
	// 3339 in UTC with milliseconds ("2026-12-05T10:15:00.123Z").
	Time bool
	// Required fields are in every event.
	Required bool
	// ECS is the Elastic Common Schema field the value maps to, unchanged
	// in meaning and unit; "" when ECS has none. The mapping to Wazuh
	// 5.0's schema is built from it.
	ECS string
	// ECSWhen, when set, limits the ECS mapping to events where another
	// field has a value: "neodesk.actor.kind=account".
	ECSWhen string
	// Description is one line for the docs.
	Description string
}

// MaxLine is the limit of an event's line in bytes: a line must be
// shorter. The Wazuh agent drops lines over 65279 bytes; the rest is room
// for the newline and for the agent's own additions.
const MaxLine = 60000

// FieldsWildcard is the path of the custom device fields.
const FieldsWildcard = "neodesk.device.fields.*"

var yesNo = []string{"yes", "no"}

// fields is the field table of schema 1. A field is added at the end of
// its block and never renamed, retyped or given a new meaning; a change of
// that kind is a new schema.
var fields = []Field{
	{Path: "integration", Type: String, Values: []string{"neodesk"}, Required: true,
		Description: "Always neodesk; the content pack's root rule matches on it."},
	{Path: "neodesk.schema", Type: Number, Values: []string{"1"}, Required: true,
		Description: "Version of this field table, 1."},

	{Path: "neodesk.event.id", Type: String, Required: true, ECS: "event.id",
		Description: "Unique id of the event; the same event sent twice has the same id."},
	{Path: "neodesk.event.type", Type: String, Required: true, ECS: "event.code",
		Description: "The NeoDesk event type, such as session.started or audit.entry."},
	{Path: "neodesk.event.category", Type: String, Required: true,
		Description: "The catalogue category: session, signin, admin, fleet, device, security, response, alert, support or integration."},
	{Path: "neodesk.event.action", Type: String, Required: true, ECS: "event.action",
		Description: "The audit action for audit entries and sign-ins, otherwise the event type with an underscore for the dot."},
	{Path: "neodesk.event.outcome", Type: String, Values: []string{"success", "failure", "unknown"}, Required: true, ECS: "event.outcome",
		Description: "Whether what the event describes succeeded."},
	{Path: "neodesk.event.severity", Type: String, Required: true,
		Description: "NeoDesk's own severity: info, warning or critical."},
	{Path: "neodesk.event.time", Type: String, Time: true, Required: true, ECS: "@timestamp",
		Description: "When it happened. Wazuh's own timestamp is when the manager processed the event."},
	{Path: "neodesk.event.origin", Type: String, Values: []string{"server", "device"}, Required: true,
		Description: "Who wrote the event: the NeoDesk server, or the NeoDesk app on the device in its own audit file."},
	{Path: "neodesk.event.source", Type: String, Values: []string{"neodesk", "wazuh"}, Required: true, ECS: "event.provider",
		Description: "Where the event's data came from; wazuh marks what NeoDesk imported from Wazuh, which never goes back."},
	{Path: "neodesk.event.subject", Type: String,
		Description: "What the event is about in a few words, as notification titles show it."},
	{Path: "neodesk.event.reason", Type: String, ECS: "event.reason",
		Description: "Why it happened, such as why a session ended or was refused."},
	{Path: "neodesk.event.truncated", Type: String, Values: yesNo,
		Description: "yes when a long text of the event was cut to keep the line under the limit."},
	{Path: "neodesk.event.message", Type: String, ECS: "message",
		Description: "The text the event carries, such as the message of a workflow step."},
	{Path: "neodesk.event.reported_by", Type: String, Values: []string{"device", "node", "server"},
		Description: "Who says so: device for what a device reported about itself (the server checked the device's ID and uuid, not a signature), node for what a relay node counted itself (its identity is proven, its counts are its own), server for what the server saw."},
	{Path: "neodesk.event.suppressed", Type: Number,
		Description: "Events of the same kind and address left out by a cap since the last one sent."},
	{Path: "neodesk.event.summary", Type: String, Values: []string{"yes"},
		Description: "yes on the summary of events a cap left out with nothing after them: neodesk.event.suppressed counts them, and the event names only what the cap's key names."},

	{Path: "neodesk.event.nonce", Type: String,
		Description: "Random nonce on a delivery heartbeat, matched exactly in the indexer."},
	{Path: "neodesk.event.observed_by", Type: String, Values: []string{"service", "session_host"},
		Description: "Device audit file: who saw the event, the privileged NeoDesk service itself or the app in the signed-in person's session (Linux and macOS), whose record the service took over and can't check."},
	{Path: "neodesk.event.lost", Type: Number,
		Description: "Device audit file: events the device couldn't write before this line (client.audit.dropped)."},

	{Path: "neodesk.server.name", Type: String, ECS: "service.name",
		Description: "Name of the NeoDesk server that sent the event."},
	{Path: "neodesk.server.url", Type: String, ECS: "service.address",
		Description: "Address of the NeoDesk console."},
	{Path: "neodesk.server.version", Type: String, ECS: "service.version",
		Description: "Version of the NeoDesk server."},
	{Path: "neodesk.server.instance", Type: String, ECS: "service.node.name",
		Description: "UUID of the NeoDesk installation, shared by every node in its cluster."},
	{Path: "neodesk.server.rendezvous", Type: String,
		Description: "Device audit file: the ID server the device is set to, a DNS name or an IP address (IPv6 in brackets) with an optional port."},
	{Path: "neodesk.server.relay", Type: String,
		Description: "Device audit file: the relay server the device is set to, written like neodesk.server.rendezvous."},

	{Path: "neodesk.org.id", Type: String, ECS: "organization.id",
		Description: "Id of the organization the event belongs to."},
	{Path: "neodesk.org.name", Type: String, ECS: "organization.name",
		Description: "Name of the organization."},

	{Path: "neodesk.actor.id", Type: String, ECS: "user.id", ECSWhen: "neodesk.actor.kind=account",
		Description: "Id of the account, token or device that acted."},
	{Path: "neodesk.actor.name", Type: String, ECS: "user.name", ECSWhen: "neodesk.actor.kind=account",
		Description: "User name of the account that acted."},
	{Path: "neodesk.actor.full_name", Type: String, ECS: "user.full_name", ECSWhen: "neodesk.actor.kind=account",
		Description: "Display name of the account that acted."},
	{Path: "neodesk.actor.kind", Type: String,
		Description: "What acted: account, api_token, device, operator, schedule (a fleet schedule, named by its owner) or system."},
	{Path: "neodesk.actor.ip", Type: String, ECS: "source.ip",
		Description: "Address the action came from."},
	{Path: "neodesk.actor.user_agent", Type: String, ECS: "user_agent.original",
		Description: "Browser or app that sent the request."},

	{Path: "neodesk.device.id", Type: String, ECS: "host.id",
		Description: "NeoDesk id of the device."},
	{Path: "neodesk.device.name", Type: String, ECS: "host.name",
		Description: "Name of the device."},
	{Path: "neodesk.device.os", Type: String, ECS: "host.os.type",
		Description: "Operating system: windows, macos, linux, android or ios."},
	{Path: "neodesk.device.os_version", Type: String, ECS: "host.os.version",
		Description: "Version of the operating system."},
	{Path: "neodesk.device.ip", Type: String, ECS: "host.ip",
		Description: "Address the device last connected from."},
	{Path: "neodesk.device.version", Type: String,
		Description: "Version of the NeoDesk app on the device."},
	{Path: "neodesk.device.wazuh_agent_id", Type: String,
		Description: "Id of the Wazuh agent linked to the device."},
	{Path: "neodesk.device.link", Type: String,
		Description: "Address of the device in the NeoDesk console."},
	{Path: FieldsWildcard, Type: String,
		Description: "A custom device field by its key, when the target sends them; never a restricted field."},
	{Path: "neodesk.device.previous_id", Type: String,
		Description: "The device's NeoDesk id before it changed, in device.id_changed."},
	{Path: "neodesk.device.product", Type: String, Values: []string{"desktop", "companion", "support", "headless"},
		Description: "Device audit file: the app that wrote the line, NeoDesk Desktop, the Companion, an incoming-only support build or NeoDesk Headless."},

	{Path: "neodesk.session.id", Type: String,
		Description: "Id of the remote session."},
	{Path: "neodesk.session.kind", Type: String,
		Description: "Kind of session: remote, file, terminal, port_forward or camera."},
	{Path: "neodesk.session.transport", Type: String,
		Description: "How the controller asked for the session: punch_hole (a direct connection first) or request_relay. The end's value is the final one."},
	{Path: "neodesk.session.relay", Type: String,
		Description: "How the server relayed the session: central, lan, node:<id> or nodes:<a>,<b>; empty when it admitted no relay. The end's value is the final one."},
	{Path: "neodesk.session.unattended", Type: String, Values: []string{"yes", "no", "unknown"},
		Description: "How the device says it let the session in: yes with the permanent password, no when a person clicked or switched sides; yes also when the server vouched for the caller itself; unknown when neither says."},
	{Path: "neodesk.session.from_id", Type: String,
		Description: "NeoDesk id of the device the session came from; empty for the console's web client."},
	{Path: "neodesk.session.from_name", Type: String,
		Description: "Name of the operator or device the session came from."},
	{Path: "neodesk.session.from_ip", Type: String, ECS: "client.ip",
		Description: "Address of the operator's device."},
	{Path: "neodesk.session.duration_s", Type: Number,
		Description: "Length of the session in seconds, in the event of its end."},
	{Path: "neodesk.session.target", Type: String,
		Description: "Where a tunnel (kind port_forward) leads as the device sees it: host and port, such as 127.0.0.1:3389. Every connection of the session goes there."},
	{Path: "neodesk.session.connections", Type: Number,
		Description: "How many connections a tunnel (kind port_forward) carried in the session, in the event of its end."},
	{Path: "neodesk.session.recording_id", Type: String,
		Description: "Id of the session's recording."},
	{Path: "neodesk.session.rating", Type: String,
		Description: "The rating a quick support feedback gave, as text."},
	{Path: "neodesk.session.alarm", Type: String,
		Description: "What a device's alarm says it refused or saw, such as ip_not_allowed or session_scope_violation."},
	{Path: "neodesk.session.feature", Type: String,
		Description: "The feature a policy switched off, for a session refused because of it."},
	{Path: "neodesk.session.ref", Type: String,
		Description: "Device audit file: the NeoDesk server's reference of the session (nds:...), when the server sent one."},
	{Path: "neodesk.session.route", Type: String, Values: []string{"relay", "p2p", "direct"},
		Description: "Device audit file: how the session reached the device, through a relay, peer to peer after the ID server brought both sides together, or straight to the device's own port."},
	{Path: "neodesk.session.rendezvous_server", Type: String,
		Description: "Device audit file: the ID server that brought the session, a DNS name or an IP address (IPv6 in brackets) with an optional port; absent for a direct session."},
	{Path: "neodesk.session.relay_server", Type: String,
		Description: "Device audit file: the relay server of a relayed session, written like neodesk.session.rendezvous_server."},
	{Path: "neodesk.session.control", Type: String, Values: yesNo,
		Description: "Device audit file: yes when the caller may use keyboard and mouse, no for view only."},
	{Path: "neodesk.session.auth", Type: String, Values: []string{"permanent_password", "one_time_password", "click", "unattended", "server_vouched", "switch_sides", "unknown"},
		Description: "Device audit file: how the session was let in."},
	{Path: "neodesk.session.second_factor", Type: String, Values: []string{"totp", "trusted_device"},
		Description: "Device audit file: the second factor the session gave."},
	{Path: "neodesk.session.terminal_id", Type: String,
		Description: "Device audit file: number of the terminal within its session, as text."},

	{Path: "neodesk.link", Type: String,
		Description: "Address in the NeoDesk console of what the event is about."},

	{Path: "neodesk.target_user.id", Type: String, ECS: "user.target.id",
		Description: "Id of the account the action was about."},
	{Path: "neodesk.target_user.name", Type: String, ECS: "user.target.name",
		Description: "User name of the account the action was about."},

	{Path: "neodesk.alert.id", Type: String,
		Description: "Id of the NeoDesk alert."},
	{Path: "neodesk.alert.rule_id", Type: String, ECS: "rule.id",
		Description: "Id of the NeoDesk alert rule."},
	{Path: "neodesk.alert.rule_name", Type: String, ECS: "rule.name",
		Description: "Name of the NeoDesk alert rule."},
	{Path: "neodesk.alert.severity", Type: String,
		Description: "The alert's own severity: info, warning or critical."},
	{Path: "neodesk.alert.state", Type: String,
		Description: "raised or acknowledged."},
	{Path: "neodesk.alert.message", Type: String,
		Description: "The alert's message."},

	{Path: "neodesk.ticket.id", Type: String,
		Description: "Id of the ticket."},
	{Path: "neodesk.ticket.title", Type: String,
		Description: "Title of the ticket."},
	{Path: "neodesk.ticket.status", Type: String,
		Description: "Status of the ticket after the change."},
	{Path: "neodesk.ticket.previous_status", Type: String,
		Description: "Status of the ticket before the change."},
	{Path: "neodesk.ticket.priority", Type: String,
		Description: "Priority of the ticket."},
	{Path: "neodesk.ticket.changed", Type: String,
		Description: "What changed, comma-separated: status, priority, assignee, comments."},
	{Path: "neodesk.ticket.origin", Type: String,
		Description: "Where the change came from: console, device or mail."},

	{Path: "neodesk.audit.seq", Type: Number,
		Description: "Number of the entry in the audit log's hash chain."},
	{Path: "neodesk.audit.hash", Type: String,
		Description: "SHA-256 of the entry and the hash before it, hex."},
	{Path: "neodesk.audit.prev_hash", Type: String,
		Description: "Hash of the entry before it in the chain."},
	{Path: "neodesk.audit.action", Type: String,
		Description: "The audit action, such as role_changed; the content pack's rules match on it."},
	{Path: "neodesk.audit.details", Type: String,
		Description: "The entry's details as the audit log shows them, masked."},

	{Path: "neodesk.task.id", Type: String,
		Description: "Id of the fleet task or workflow."},
	{Path: "neodesk.task.kind", Type: String,
		Description: "Kind of task: script, restart, update, install, file_deploy, registry or workflow."},
	{Path: "neodesk.task.name", Type: String,
		Description: "Name of the task or workflow."},
	{Path: "neodesk.task.run_id", Type: String,
		Description: "Id of the task's run on one device."},
	{Path: "neodesk.task.status", Type: String,
		Description: "State of the run."},
	{Path: "neodesk.task.device_count", Type: Number,
		Description: "Number of devices the task was sent to."},
	{Path: "neodesk.task.exit_code", Type: Number,
		Description: "Exit code of the run on the device."},
	{Path: "neodesk.task.script_sha256", Type: String,
		Description: "SHA-256 of the script the task runs, hex."},
	{Path: "neodesk.task.batch", Type: String,
		Description: "Number of the task's run."},
	{Path: "neodesk.task.attempt", Type: Number,
		Description: "Attempt of the run on the device, 1 for the first."},
	{Path: "neodesk.task.skipped_count", Type: Number,
		Description: "Devices the run left out: busy with an earlier run, or outside the starter's scope."},

	{Path: "neodesk.signin.method", Type: String,
		Description: "How the person signed in: password, ldap, oidc, saml or passkey."},
	{Path: "neodesk.signin.second_factor", Type: String,
		Description: "The second factor given or failed: totp, recovery or passkey."},
	{Path: "neodesk.signin.channel", Type: String,
		Description: "Where: console, client (the desktop app's account sign-in) or operator (NeoDesk Desktop's operator sign-in)."},

	{Path: "neodesk.file.name", Type: String, ECS: "file.name",
		Description: "Name of the file transferred, when the policy allows file names."},
	{Path: "neodesk.file.path", Type: String, ECS: "file.path",
		Description: "Path of the file on the device, when the policy allows file names."},
	{Path: "neodesk.file.direction", Type: String,
		Description: "upload (to the device) or download (from the device)."},
	{Path: "neodesk.file.size", Type: Number, ECS: "file.size",
		Description: "Size of the file in bytes."},
	{Path: "neodesk.file.sha256", Type: String, ECS: "file.hash.sha256",
		Description: "SHA-256 of the file, hex."},
	{Path: "neodesk.file.count", Type: Number,
		Description: "How many files the transfer had; neodesk.file.size is then their size together, sent only when the device listed every file."},

	{Path: "neodesk.security.claimed_id", Type: String,
		Description: "A device ID the request named that nobody proved; the event's device is set only for a device the server knows."},
	{Path: "neodesk.security.count", Type: Number,
		Description: "How often it happened where it is counted, such as device tokens refused in the window."},
	{Path: "neodesk.security.node_id", Type: String,
		Description: "The relay node that refused a connection (security.relay_refused): a client's, with its address, or one from another node, counted without the address."},
	{Path: "neodesk.security.waiting_s", Type: Number,
		Description: "How long a join request has waited, in seconds."},

	{Path: "neodesk.change.setting", Type: String, Values: []string{"permanent_password", "approve_mode", "verification_method", "rendezvous_server", "relay_server", "api_server", "audit_file", "audit_file_names", "response_state", "server_decision"},
		Description: "Device audit file: the setting of the device that changed."},
	{Path: "neodesk.change.action", Type: String, Values: []string{"set", "changed", "removed"},
		Description: "Device audit file: whether the setting was set, changed or removed."},
	{Path: "neodesk.change.old", Type: String,
		Description: "Device audit file: the value before, as a host for a server, the mode's name, on or off for a switch or the server's unattended access decision, the parts released for the response state; never the permanent password."},
	{Path: "neodesk.change.new", Type: String,
		Description: "Device audit file: the value after, written like neodesk.change.old."},
}

var fieldByPath = func() map[string]*Field {
	m := make(map[string]*Field, len(fields))
	for i := range fields {
		m[fields[i].Path] = &fields[i]
	}
	return m
}()

// Fields returns the field table in its order, as copies.
func Fields() []Field {
	out := make([]Field, len(fields))
	for i, f := range fields {
		f.Values = append([]string(nil), f.Values...)
		out[i] = f
	}
	return out
}

// key is the form of every key of the event: lowercase letters, digits
// and underscores, starting with a letter. A custom device field's key
// has the same form and at most maxCustomKey bytes (devicefields.ValidKey).
var key = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

const maxCustomKey = 40

// timeForm is the only form of a time: the console's httpx.Time.
var timeForm = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$`)

// fieldOf finds the field of a leaf's path.
func fieldOf(path string) *Field {
	if f := fieldByPath[path]; f != nil {
		return f
	}
	if k, ok := strings.CutPrefix(path, "neodesk.device.fields."); ok && len(k) <= maxCustomKey && key.MatchString(k) {
		return fieldByPath[FieldsWildcard]
	}
	return nil
}

// isBlock reports whether path is an object of the field table, one that
// has fields under it.
func isBlock(path string) bool {
	if path == "" {
		return true
	}
	p := path + "."
	for _, f := range fields {
		if strings.HasPrefix(f.Path, p) {
			return true
		}
	}
	return false
}

// Check reports what in one line of an event breaks the field table: a
// key the table doesn't have or that is written twice, a value of
// another type, a value outside a field's list, a time in another form, an
// empty block, a missing required field, anything after the object, a
// line of MaxLine bytes or more. The line is one JSON object without a
// line break; true, false, null and lists are never values, and a block
// with nothing in it is left out. It returns nil when the line is good,
// and otherwise every problem it found.
func Check(line []byte) error {
	c := checker{seen: map[string]bool{}}
	if len(line) >= MaxLine {
		c.fail("", "line is %d bytes, the limit is under %d", len(line), MaxLine)
	}
	if bytes.ContainsAny(line, "\r\n") {
		c.fail("", "line holds a line break")
	}
	// Go's decoder turns bytes that are not UTF-8 and unpaired surrogate
	// escapes into U+FFFD without a word, so the raw line is read first.
	for _, msg := range raw(line) {
		c.fail("", "%s", msg)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := c.object(dec, ""); err != nil {
		c.fail("", "not one JSON object: %v", err)
		return errors.Join(c.errs...)
	}
	if t, err := dec.Token(); err != io.EOF {
		if err == nil {
			c.fail("", "more after the object: %v", t)
		} else {
			c.fail("", "more after the object: %v", err)
		}
	}
	for _, f := range fields {
		if f.Required && !c.seen[f.Path] {
			c.fail(f.Path, "missing")
		}
	}
	return errors.Join(c.errs...)
}

type checker struct {
	seen map[string]bool
	errs []error
}

func (c *checker) fail(path, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if path != "" {
		msg = path + ": " + msg
	}
	c.errs = append(c.errs, errors.New(msg))
}

// object reads an object whose "{" is next and checks its members; the
// error is for JSON that is broken.
func (c *checker) object(dec *json.Decoder, prefix string) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("%v where an object belongs", t)
	}
	return c.members(dec, prefix)
}

// members reads the members of an object whose "{" was read, and its "}".
func (c *checker) members(dec *json.Decoder, prefix string) error {
	keys := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		k := t.(string)
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if keys[k] {
			c.fail(path, "written twice")
		}
		keys[k] = true
		if !key.MatchString(k) {
			c.fail(path, "%q is not a key: lowercase letters, digits and underscores", k)
		}
		if err := c.member(dec, path); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return err
	}
	if len(keys) == 0 {
		if prefix == "" {
			c.fail("", "empty object")
		} else {
			c.fail(prefix, "empty block: leave it out")
		}
	}
	return nil
}

// member checks the value of one key, which is next.
func (c *checker) member(dec *json.Decoder, path string) error {
	f := fieldOf(path)
	block := f == nil && isBlock(path)
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); ok {
		switch {
		case d == '{' && block:
			return c.members(dec, path)
		case d == '{' && f != nil:
			c.fail(path, "an object where a value belongs")
		case d == '{':
			c.fail(path, "not a block of the field table")
		case f == nil && !block:
			c.fail(path, "not in the field table")
		default:
			c.fail(path, "a list")
		}
		return skip(dec, 1)
	}
	switch {
	case f == nil && block:
		c.fail(path, "a value where a block belongs")
		return nil
	case f == nil:
		c.fail(path, "not in the field table")
		return nil
	}
	c.seen[f.Path] = true
	if msg := f.check(t); msg != "" {
		c.fail(path, "%s", msg)
	}
	return nil
}

// skip reads to the end of a value whose opening delimiters (depth of
// them) were read.
func skip(dec *json.Decoder, depth int) error {
	for depth > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := t.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			default:
				depth--
			}
		}
	}
	return nil
}

// check reports what is wrong with a value of the field, "" when nothing.
func (f *Field) check(v any) string {
	switch f.Type {
	case String:
		s, ok := v.(string)
		if !ok {
			return kindOf(v) + " where a string belongs"
		}
		if len(f.Values) > 0 && !contains(f.Values, s) {
			return fmt.Sprintf("%q is not one of %s", s, strings.Join(f.Values, ", "))
		}
		if f.Time {
			if _, err := time.Parse(time.RFC3339, s); err != nil || !timeForm.MatchString(s) {
				return fmt.Sprintf("%q is not a time like 2026-12-05T10:15:00.123Z", s)
			}
		}
	case Number:
		n, ok := v.(json.Number)
		if !ok {
			return kindOf(v) + " where a number belongs"
		}
		if _, err := strconv.ParseInt(n.String(), 10, 64); err != nil {
			return fmt.Sprintf("%s is not a whole number", n)
		}
		if n.String() == "-0" {
			return "-0 is not a number the encoder writes"
		}
		if len(f.Values) > 0 && !contains(f.Values, n.String()) {
			return fmt.Sprintf("%s is not one of %s", n, strings.Join(f.Values, ", "))
		}
	}
	return ""
}

func kindOf(v any) string {
	switch v.(type) {
	case string:
		return "a string"
	case json.Number:
		return "a number"
	case bool:
		return "true or false"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// CompareFields lists what a newer field table breaks of an older one: a
// field that is gone, or that has another type, another time form, fewer
// allowed values, or became required; and a new field whose path the
// older table's custom device fields already gave another type. Every
// field keeps its type for ever, so the content job holds the table of a
// change to the table on main with it.
func CompareFields(older, newer []Field) []string {
	byPath := map[string]Field{}
	for _, f := range newer {
		byPath[f.Path] = f
	}
	oldPaths := map[string]Field{}
	var wildcard *Field
	for i, f := range older {
		oldPaths[f.Path] = f
		if f.Path == FieldsWildcard {
			wildcard = &older[i]
		}
	}
	var out []string
	for _, o := range older {
		n, ok := byPath[o.Path]
		switch {
		case !ok:
			out = append(out, o.Path+": gone")
			continue
		case n.Type != o.Type:
			out = append(out, fmt.Sprintf("%s: type %s, was %s", o.Path, n.Type, o.Type))
		case n.Time != o.Time:
			out = append(out, o.Path+": time form changed")
		}
		if n.Required && !o.Required {
			out = append(out, o.Path+": now required")
		}
		if len(n.Values) > 0 {
			for _, v := range o.Values {
				if !contains(n.Values, v) {
					out = append(out, fmt.Sprintf("%s: value %q no longer allowed", o.Path, v))
				}
			}
			if len(o.Values) == 0 {
				out = append(out, o.Path+": now limited to "+strings.Join(n.Values, ", "))
			}
		}
	}
	for _, n := range newer {
		if _, ok := oldPaths[n.Path]; ok || wildcard == nil {
			continue
		}
		if k, ok := strings.CutPrefix(n.Path, "neodesk.device.fields."); ok && k != "*" && n.Type != wildcard.Type {
			out = append(out, fmt.Sprintf("%s: type %s, but custom device fields were %s", n.Path, n.Type, wildcard.Type))
		}
		if n.Required {
			out = append(out, n.Path+": a new field can't be required")
		}
	}
	return out
}

// raw reports what is wrong with the bytes of a line before they are
// decoded: bytes that are not UTF-8, a \u escape of half a surrogate
// pair, white space before or after the object, a key written with an
// escape. The encoder writes none of these.
func raw(line []byte) []string {
	var out []string
	if !utf8.Valid(line) {
		out = append(out, "bytes that are not UTF-8")
	}
	if len(line) > 0 && (line[0] != '{' || line[len(line)-1] != '}') {
		out = append(out, "something before the { or after the } of the object")
	}
	badEscape, escapedKey := false, false
	for i := 0; i < len(line); i++ {
		if line[i] != '"' {
			continue
		}
		escaped := false
		j := i + 1
		for ; j < len(line) && line[j] != '"'; j++ {
			if line[j] != '\\' {
				continue
			}
			escaped = true
			j++
			if j >= len(line) || line[j] != 'u' {
				continue
			}
			r, ok := hex4(line, j+1)
			j += 4
			switch {
			case !ok:
				badEscape = true
			case r >= 0xD800 && r <= 0xDBFF:
				low, ok := rune(0), j+2 < len(line) && line[j+1] == '\\' && line[j+2] == 'u'
				if ok {
					low, ok = hex4(line, j+3)
				}
				if !ok || low < 0xDC00 || low > 0xDFFF {
					badEscape = true
				} else {
					j += 6
				}
			case r >= 0xDC00 && r <= 0xDFFF:
				badEscape = true
			}
		}
		k := j + 1
		for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
			k++
		}
		if escaped && k < len(line) && line[k] == ':' {
			escapedKey = true
		}
		i = j
	}
	if badEscape {
		out = append(out, "a \\u escape that is half a surrogate pair or not four hex digits")
	}
	if escapedKey {
		out = append(out, "a key written with an escape")
	}
	return out
}

func hex4(b []byte, at int) (rune, bool) {
	if at+4 > len(b) {
		return 0, false
	}
	v, err := strconv.ParseUint(string(b[at:at+4]), 16, 32)
	return rune(v), err == nil
}
