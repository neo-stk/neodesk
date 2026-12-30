package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client is what NeoDesk asks of one Wazuh server. v4 implements it for
// Wazuh 4.x; nothing outside that file names a 4.x endpoint, index,
// error number or version rule. Later parts add alerts by cursor,
// states, groups, enrolment, active response and content files to it.
type Client interface {
	// Login signs the API user in, or keeps the token it has while that
	// is valid. Every API call signs in by itself; Login is for the test.
	Login(ctx context.Context) error
	// Info reads the version and whether Wazuh is a cluster.
	Info(ctx context.Context) (Info, error)
	// Supported says why NeoDesk can't work with version v, "" when it
	// can.
	Supported(v Version) string
	// Untested says that version v is older than the oldest version
	// NeoDesk is tested with, "" when it isn't: a warning, not a refusal.
	Untested(v Version) string
	// Capabilities says what NeoDesk can do with a server of version v,
	// and why not where it can't.
	Capabilities(v Version) []Capability
	// Roles is what NeoDesk's API and indexer users need on version v.
	Roles(v Version, group string) Roles
	// PatternAvailable says whether version v has an index pattern's
	// indices, and why not.
	PatternAvailable(p IndexPattern, v Version) (bool, string)
	// OwnPermissions reads what the connection's API user may do.
	OwnPermissions(ctx context.Context) (Grants, error)
	// Agents reads a page of the agents.
	Agents(ctx context.Context, q AgentQuery) (*AgentPage, error)
	// AgentLabels reads the labels a connected agent runs with, from the
	// agent itself: one request per agent. An agent that is not connected
	// answers ErrAgentNotActive.
	AgentLabels(ctx context.Context, id string) (map[string]string, error)
	// ManagerAgent is the id of the manager's own agent, which every
	// complete list of the agents holds; "" for a version without one.
	ManagerAgent() string
	// RegisterAgent registers an agent of this name with this key (64 hex
	// digits) and gives its id (ErrAgentNameTaken when the name is in use).
	RegisterAgent(ctx context.Context, name, key string) (*Registration, error)
	// AgentKey reads the key of a registered agent, whose name must be
	// name.
	AgentKey(ctx context.Context, id, name string) (*Registration, error)
	// AssignAgentGroup puts an agent into a group.
	AssignAgentGroup(ctx context.Context, id, group string) error
	// RemoveAgentGroup takes an agent out of a group again.
	RemoveAgentGroup(ctx context.Context, id, group string) error
	// AgentGroupExists reports whether Wazuh has an agent group of this
	// name.
	AgentGroupExists(ctx context.Context, group string) (bool, error)
	// CreateAgentGroup makes an agent group; one that exists already is
	// no error.
	CreateAgentGroup(ctx context.Context, group string) error
	// UpgradeAgents has Wazuh upgrade agents to version through its own
	// upgrade module: a task for each agent it took, the refusal of each
	// it didn't (at most MaxUpgradeBatch agents).
	UpgradeAgents(ctx context.Context, ids []string, version Version) ([]UpgradeTask, error)
	// UpgradeResults reads the last upgrade task of each agent.
	UpgradeResults(ctx context.Context, ids []string) ([]UpgradeResult, error)
	// RemoveAgent deletes an agent in Wazuh, whatever its state and age.
	RemoveAgent(ctx context.Context, id string) error

	// IngestEvents submits a batch and identifies the lines Wazuh could
	// not accept. reserve is called for every POST that uses the event
	// target's separate budget.
	IngestEvents(ctx context.Context, lines []string, reserve func(context.Context) error) ([]EventReceipt, error)
	// IndexerLogin signs the indexer user in and answers its name.
	IndexerLogin(ctx context.Context) (string, error)
	// IndexerHealth reads the indexer cluster's health.
	IndexerHealth(ctx context.Context) (IndexerHealth, error)
	// FindEvent looks for a recent NeoDesk alert by heartbeat nonce.
	// An empty nonce looks for any NeoDesk alert in the time range.
	FindEvent(ctx context.Context, nonce string, from, to time.Time) (EventHit, error)
	// ReadIndex checks that the indexer user may read an index pattern.
	ReadIndex(ctx context.Context, p IndexPattern) (IndexAccess, error)
	// Alerts reads one page of the alerts of level MinLevel or higher
	// whose time is in [From, To], oldest first, after a position.
	Alerts(ctx context.Context, q AlertQuery) (*AlertPage, error)

	DeviceStateAvailable(v Version, kind string) bool
	VulnerabilitySummary(context.Context, string, []stateAgent) (map[string]VulnerabilityState, error)
	SCASummary(context.Context, stateAgent) (SCAState, error)
	InventorySummary(context.Context, Version, string, []stateAgent) (map[string]InventoryState, error)
	StateList(context.Context, Version, string, stateAgent, StateListQuery) (StateList, error)

	// SetUp creates or repairs, with an admin login it does not keep,
	// the objects of plan on the sides the login names. It writes nothing
	// before it has checked that no object of the plan's names exists
	// that the connection did not make; each object made or changed is
	// reported to record at once.
	SetUp(ctx context.Context, admin AdminLogin, plan SetupPlan, record Recorder) ([]SetupStep, error)
	// Teardown removes the objects a setup made, with an admin login.
	Teardown(ctx context.Context, admin AdminLogin, owned Owned, record Recorder) ([]SetupStep, error)

	// ReadFile reads a content file of the manager's own folder for its
	// kind (etc/rules, etc/decoders, etc/lists); found is false when there
	// is none of that name.
	ReadFile(ctx context.Context, kind FileKind, name string) (data []byte, found bool, err error)
	// PutFile uploads a content file; overwrite replaces one of the same
	// name. Wazuh checks a rule or decoder file before it takes it.
	PutFile(ctx context.Context, kind FileKind, name string, data []byte, overwrite bool) error
	// DeleteFile removes a content file; found is false when there was
	// none.
	DeleteFile(ctx context.Context, kind FileKind, name string) (found bool, err error)
	// Validate checks the manager's configuration and ruleset as they are
	// on disk (on a cluster: packcluster.go).
	Validate(ctx context.Context) (*Validation, error)
	// CanReload reports whether version v loads changed rules without a
	// restart of the manager.
	CanReload(v Version) bool
	// Reload has analysisd load the rules and decoders on disk, on every
	// manager; only for a version CanReload allows.
	Reload(ctx context.Context) (*Reload, error)
	// Logtest runs one event through Wazuh's logtest. An event without a
	// token starts a session, which loads the rules and decoders as they
	// are on disk; the answer's token continues it.
	Logtest(ctx context.Context, ev LogtestEvent) (*LogtestResult, error)
	// CloseLogtest ends a logtest session.
	CloseLogtest(ctx context.Context, token string) error
	// DeclaredLists reads which CDB lists the manager's configuration
	// declares, by node ("" for a single manager), by file name.
	DeclaredLists(ctx context.Context) ([]string, error)
	// AnalysisdStarted reads when analysisd started: a restart changes it.
	AnalysisdStarted(ctx context.Context) (string, error)
	// RuleParents reads the parents (if_sid) of rules by id.
	RuleParents(ctx context.Context, ids []int) (map[int][]int, error)

	// ActiveResponseCommands reads the commands the manager offers for
	// its active response, with the executable each runs.
	ActiveResponseCommands(ctx context.Context) ([]ARManagerCommand, error)
	// RunActiveResponse runs an executable of the manager's commands on an
	// agent, with data as the alert's fields it reads (srcip, dstuser).
	RunActiveResponse(ctx context.Context, agentID, executable string, data map[string]string) error
}

// ListName is a list's name as Wazuh goes by it: analysisd reads
// etc/lists/NAME and etc/lists/NAME.cdb as the same list, so a
// declaration and a rule's lookup compare without ".cdb".
func ListName(name string) string { return strings.TrimSuffix(name, ".cdb") }

// FileKind is a kind of content file Wazuh's API keeps by name.
type FileKind string

// The kinds of content file.
const (
	FileRules    FileKind = "rules"
	FileDecoders FileKind = "decoders"
	FileLists    FileKind = "lists"
)

// Warning is a warning Wazuh gave while it loaded the rules and decoders:
// its number, the numbers it names (rule ids), and NeoDesk's own sentence
// for it. Wazuh's text is not kept.
type Warning struct {
	Code    int    `json:"code"`
	IDs     []int  `json:"ids"`
	Message string `json:"message"`
}

// Key tells two warnings apart: the number and the ids.
func (w Warning) Key() string {
	b := strings.Builder{}
	b.WriteString(strconv.Itoa(w.Code))
	for _, id := range w.IDs {
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(id))
	}
	return b.String()
}

// Validation is what checking the configuration found: whether it
// loads, and Wazuh's error numbers when it doesn't. Wazuh's text is not
// kept (the reason is in the manager's log), nor a node's name.
type Validation struct {
	OK    bool  `json:"ok"`
	Codes []int `json:"codes"`
}

// Reload is what reloading analysisd said: the warnings of the rules it
// loaded.
type Reload struct {
	Warnings []Warning `json:"warnings"`
}

// LogtestEvent is one event for logtest: the line, Wazuh's log format
// (json, syslog), the location it is said to come from, and the session.
type LogtestEvent struct {
	Token    string
	Event    string
	Format   string
	Location string
}

// LogtestResult is what logtest made of an event. Rule is nil when no
// rule matched; Errors is true when the session could not load the rules
// (Warnings then holds the numbers Wazuh gave).
type LogtestResult struct {
	Token    string
	Warnings []Warning
	Errors   bool
	Rule     *LogtestRule
	Decoder  string
}

// LogtestRule is the rule logtest matched.
type LogtestRule struct {
	ID        int      `json:"id"`
	Level     int      `json:"level"`
	Groups    []string `json:"groups"`
	PCIDSS    []string `json:"pci_dss,omitempty"`
	GDPR      []string `json:"gdpr,omitempty"`
	HIPAA     []string `json:"hipaa,omitempty"`
	NIST80053 []string `json:"nist_800_53,omitempty"`
	TSC       []string `json:"tsc,omitempty"`
	MITRE     []string `json:"mitre,omitempty"`
}

// MaxEventBatch is the largest batch the event endpoint accepts.
const MaxEventBatch = 100

// EventReceipt is the answer for one submitted line. Accepted means
// analysisd took it. A refused line may be retried unless Final is set.
type EventReceipt struct {
	Accepted bool
	Final    bool
	Code     int
}

// Info is what the API says about the server. Names that aren't ones
// Wazuh allows are left out; Hidden says which.
type Info struct {
	Version  Version `json:"-"`
	Hostname string  `json:"hostname"`
	// CertSHA256 is the fingerprint of the API's certificate.
	CertSHA256 string   `json:"-"`
	Cluster    Cluster  `json:"cluster"`
	Hidden     []string `json:"-"`
}

// Cluster is whether Wazuh runs as a cluster, and its name and the
// answering node when it does.
type Cluster struct {
	Known   bool   `json:"-"`
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Name    string `json:"name"`
	Node    string `json:"node"`
}

// Grants is what Wazuh says an API user may do: per action, the
// resources and whether each is allowed. In the white mode (Wazuh's
// default) what is not allowed is denied; in the black mode what is not
// denied is allowed.
type Grants struct {
	Black   bool
	Actions map[string]map[string]string
}

// Check reports whether the grants hold the permission: the action
// allowed on that resource or on every resource, and denied nowhere. A
// deny on a narrower resource (one agent, one group) means the action
// works only in part; those resources come back in denied.
func (g Grants) Check(p Permission) (ok bool, denied []string) {
	rules := g.Actions[p.Action]
	for res, effect := range rules {
		if effect == "deny" {
			denied = append(denied, res)
		}
	}
	sort.Strings(denied)
	// The resource itself, every resource of its kind, every resource
	effect := rules[p.Resource]
	if effect == "" {
		if i := strings.LastIndexByte(p.Resource, ':'); i > 0 {
			effect = rules[p.Resource[:i]+":*"]
		}
	}
	// Every agent includes the agents of one group
	if effect == "" && strings.HasPrefix(p.Resource, "agent:group:") {
		effect = rules["agent:id:*"]
	}
	if effect == "" {
		effect = rules["*:*:*"]
	}
	switch effect {
	case "allow":
		ok = true
	case "deny":
		ok = false
	default:
		ok = g.Black
	}
	return ok && len(denied) == 0, denied
}

// Wider names the resources broader than p's own on which the grants
// allow p's action: "rule:file:*" for a permission on one rule file. A
// role made before NeoDesk narrowed it shows here.
func (g Grants) Wider(p Permission) []string {
	i := strings.LastIndexByte(p.Resource, ':')
	if i < 0 || strings.HasSuffix(p.Resource, ":*") {
		return nil
	}
	var out []string
	wider := []string{p.Resource[:i] + ":*", "*:*:*"}
	if strings.HasPrefix(p.Resource, "agent:group:") {
		wider = append(wider, "agent:id:*")
	}
	for _, res := range wider {
		if g.Actions[p.Action][res] == "allow" {
			out = append(out, res)
		}
	}
	return out
}

// AgentQuery is which agents a page holds.
type AgentQuery struct {
	Offset, Limit int
	// Status keeps the agents in these states: active, pending,
	// never_connected, disconnected.
	Status []string
	// Group keeps the agents of one Wazuh group; "" all.
	Group string
	// IDs keeps these agents only, Name the agent of this name.
	IDs  []string
	Name string
}

// ErrAgentNotActive is the answer to a request only a connected agent
// can answer.
var ErrAgentNotActive = errors.New("wazuh: the agent is not connected")

// MaxAgentPage is the largest page of agents Wazuh answers.
const MaxAgentPage = 500

// Agent is a Wazuh agent.
type Agent struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	IP            string   `json:"ip"`
	RegisterIP    string   `json:"register_ip"`
	Status        string   `json:"status"`
	Version       string   `json:"version"`
	LastKeepAlive string   `json:"last_keepalive"`
	DateAdd       string   `json:"date_add"`
	OS            AgentOS  `json:"os"`
	Groups        []string `json:"groups"`
	Node          string   `json:"node"`
	GroupConfig   string   `json:"group_config_status"`
}

// AgentOS is an agent's operating system.
type AgentOS struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
}

// AgentPage is a page of agents, how many there are, and what Wazuh could
// not read when it answered only part.
type AgentPage struct {
	Agents  []Agent   `json:"agents"`
	Total   int       `json:"total"`
	Failed  []Failure `json:"failed"`
	Partial bool      `json:"partial"`
}

// Failure is what Wazuh could not do for some items of a request it did
// in part or not at all: its error number, NeoDesk's own sentence for
// it, and the items.
type Failure struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	IDs     []string `json:"ids"`
}

// IndexerHealth is the indexer cluster's health.
type IndexerHealth struct {
	Cluster string `json:"cluster"`
	// Status is green, yellow or red; "" when the indexer said something
	// else.
	Status string `json:"status"`
	Nodes  int    `json:"nodes"`
}

// IndexAccess is what reading an index pattern showed.
type IndexAccess struct {
	Readable bool `json:"readable"`
	// Indices is false while no index matches the pattern yet.
	Indices   bool  `json:"indices"`
	Documents int64 `json:"documents"`
	// Incomplete is true when the search timed out or shards failed.
	Incomplete bool `json:"incomplete"`
}

// AdminLogin is the Wazuh admin login a setup or a teardown uses once.
// Either half may be empty: that side is then left alone.
type AdminLogin struct {
	APIUser         string `json:"api_user"`
	APIPassword     string `json:"api_password"`
	IndexerUser     string `json:"indexer_user"`
	IndexerPassword string `json:"indexer_password"`
}

// Empty reports whether the login names no side: no user and no
// password on either.
func (a AdminLogin) Empty() bool {
	return a.APIUser == "" && a.APIPassword == "" && a.IndexerUser == "" && a.IndexerPassword == ""
}

// Half names the field of a side given in part (a user without its
// password or a password without its user), "" when every side is whole
// or empty.
func (a AdminLogin) Half() string {
	switch {
	case a.APIUser != "" && a.APIPassword == "":
		return "api_password"
	case a.APIUser == "" && a.APIPassword != "":
		return "api_user"
	case a.IndexerUser != "" && a.IndexerPassword == "":
		return "indexer_password"
	case a.IndexerUser == "" && a.IndexerPassword != "":
		return "indexer_user"
	}
	return ""
}

// SetupPlan is what a setup makes: the names of the connection's own
// objects, the passwords of its users, and what an earlier setup of the
// connection recorded.
type SetupPlan struct {
	Version Version
	// Suffix names the connection's objects: neodesk-<suffix>.
	Suffix string
	// Group narrows the role to one agent group (RoleGroup).
	Group           string
	APIPassword     string
	IndexerPassword string
	Owned           Owned
}

// Owned are the objects a setup made in Wazuh for one connection, by
// name and, on the API, by Wazuh's id. A later setup repairs exactly
// these; an object of one of their names that is not recorded here
// belongs to someone else.
type Owned struct {
	API     *OwnedAPI     `json:"api,omitempty"`
	Indexer *OwnedIndexer `json:"indexer,omitempty"`
}

// OwnedAPI are the connection's objects on Wazuh's API.
type OwnedAPI struct {
	Policies []OwnedObject `json:"policies,omitempty"`
	Role     *OwnedObject  `json:"role,omitempty"`
	User     *OwnedObject  `json:"user,omitempty"`
}

// OwnedIndexer are the connection's objects on the indexer, all named
// alike; the role mapping is the role's. The indexer gives them no ids:
// NeoDesk treats the objects of its random name as its own.
type OwnedIndexer struct {
	Role    *OwnedObject `json:"role,omitempty"`
	Mapping *OwnedObject `json:"mapping,omitempty"`
	User    *OwnedObject `json:"user,omitempty"`
}

// OwnedObject is one object in Wazuh: its name and, on the API, Wazuh's
// id. Pending marks an object the setup was about to make when it last
// saved: a later setup adopts an object of that name.
type OwnedObject struct {
	Name    string `json:"name"`
	ID      int    `json:"id,omitempty"`
	Pending bool   `json:"pending,omitempty"`
}

// IsEmpty reports whether nothing is recorded.
func (o Owned) IsEmpty() bool {
	return o.APIEmpty() && o.IndexerEmpty()
}

// APIEmpty reports whether nothing is recorded on the API.
func (o Owned) APIEmpty() bool {
	return o.API == nil || (len(o.API.Policies) == 0 && o.API.Role == nil && o.API.User == nil)
}

// IndexerEmpty reports whether nothing is recorded on the indexer.
func (o Owned) IndexerEmpty() bool {
	return o.Indexer == nil || (o.Indexer.Role == nil && o.Indexer.Mapping == nil && o.Indexer.User == nil)
}

// Names lists the objects, "api policy neodesk-…" and the like, for
// answers and audit entries.
func (o Owned) Names() []string {
	out := []string{}
	if a := o.API; a != nil {
		for _, p := range a.Policies {
			out = append(out, "api policy "+p.Name)
		}
		if a.Role != nil {
			out = append(out, "api role "+a.Role.Name)
		}
		if a.User != nil {
			out = append(out, "api user "+a.User.Name)
		}
	}
	if i := o.Indexer; i != nil {
		if i.Role != nil {
			out = append(out, "indexer role "+i.Role.Name)
		}
		if i.Mapping != nil {
			out = append(out, "indexer role mapping "+i.Mapping.Name)
		}
		if i.User != nil {
			out = append(out, "indexer user "+i.User.Name)
		}
	}
	return out
}

// Recorder takes what a setup is about to do and what it did: the
// objects it owns now (an object about to be made is recorded as
// pending first), and a user whose password is about to change (Pending)
// or changed. It is called before and after every change in Wazuh; an
// error stops the setup before the change, or right after it.
type Recorder func(owned Owned, user *SetupUser) error

// SetupUser is a user whose password the setup is about to set
// (Pending) or that Wazuh took.
type SetupUser struct {
	Target  string
	Name    string
	Pending bool
}

// SetupStep is one thing the setup did, or failed to do.
type SetupStep struct {
	Target string `json:"target"`
	// What names the object: "policy neodesk-1a2b3c4d-agents".
	What string `json:"what"`
	// Done is created, updated, linked, unlinked, kept, removed, found
	// or gone; "" when it failed.
	Done  string `json:"done"`
	Error string `json:"error,omitempty"`
}

// AlertPos is a place in the alerts, in the order the alert poller reads
// them: the alert's time, the manager that raised it and its id there.
// Wazuh's alert id is unique on one manager only, so the three together
// name an alert.
type AlertPos struct {
	TimeMS  int64  `json:"time_ms"`
	Manager string `json:"manager"`
	ID      string `json:"id"`
}

// Less orders positions as the poller reads alerts.
func (p AlertPos) Less(q AlertPos) bool {
	if p.TimeMS != q.TimeMS {
		return p.TimeMS < q.TimeMS
	}
	if p.Manager != q.Manager {
		return p.Manager < q.Manager
	}
	return p.ID < q.ID
}

// AlertQuery is one page of alerts the poller asks for.
type AlertQuery struct {
	// After is the position the page starts after; nil starts at From.
	After *AlertPos
	// From and To bound the alerts' time.
	From, To time.Time
	MinLevel int
	// Cluster or else Manager names whose alerts the page reads: several
	// managers can write into one indexer, each with its own agent ids
	// and alert ids (W73). One of them is always set.
	Cluster, Manager string
	// Size is how many alerts the page holds at most; the client cuts a
	// longer answer to it.
	Size int
	// Shape is how much of each alert is read: AlertFull, AlertLight
	// (no data and no description) or AlertKeyOnly (the position only),
	// for alerts too large to read whole.
	Shape AlertShape
}

// AlertShape is how much of each alert a page reads.
type AlertShape int

// The shapes of a page.
const (
	AlertFull AlertShape = iota
	AlertLight
	AlertKeyOnly
)

// AlertPage is a page of alerts. A page shorter than the size asked for
// is the end for now.
type AlertPage struct {
	Alerts []AlertDoc
}

// AlertDoc is an alert as the indexer holds it, each member as the raw
// JSON it was, nil when missing: the poller checks every type and length
// before it keeps anything (alerts_clean.go). Pos is the alert's place
// in the order, read from the indexer's sort values, which the client
// checked.
// EventHit is what a search for NeoDesk's events found: whether there is
// one, and the agent and location of the alert, which say how the
// event reached the manager.
type EventHit struct {
	Found    bool
	AgentID  string
	Location string
}

type AlertDoc struct {
	Pos AlertPos
	// BadSort is a hit whose sort values aren't a time, a manager and an
	// id NeoDesk can follow: it has no position and nothing else.
	BadSort bool
	// Index and DocID are where the indexer keeps the alert, for the link
	// into the dashboard.
	Index, DocID string
	Time         json.RawMessage
	AgentID      json.RawMessage
	AgentName    json.RawMessage
	Level        json.RawMessage
	RuleID       json.RawMessage
	Description  json.RawMessage
	Groups       json.RawMessage
	MITRE        json.RawMessage
	Data         json.RawMessage
	// Integration and Instance are data.integration and the NeoDesk
	// installation that sent the event, for the loop guard; Origin is
	// data.neodesk.event.origin, device for a line of a device's own
	// audit file.
	Integration json.RawMessage
	Instance    json.RawMessage
	Origin      json.RawMessage
	// Location is where the manager read the event: a file, the API or a
	// syslog sender
	Location json.RawMessage
}

// Registration is an agent NeoDesk registered for a device, with the key
// of its client.keys line: 64 hex digits. The key is a secret: it goes
// into the sealed enrolment row and the sealed heartbeat answer only,
// never into an error, a log line, an answer or an audit entry.
type Registration struct {
	ID   string
	Name string
	Key  string
	// RegisteredMS is Wazuh's registration time, read back after the
	// registration
	RegisteredMS int64
}

// ErrAgentNameTaken is a registration under a name Wazuh has already.
var ErrAgentNameTaken = errors.New("wazuh: an agent of that name exists")

// NameTakenError is ErrAgentNameTaken with the name.
type NameTakenError struct{ Name string }

func (e *NameTakenError) Error() string { return "wazuh: an agent named " + e.Name + " exists" }

func (e *NameTakenError) Is(target error) bool { return target == ErrAgentNameTaken }

// MaxUpgradeBatch is how many agents one upgrade request names.
const MaxUpgradeBatch = 100

// UpgradeTask is Wazuh's answer to an upgrade for one agent: the task it
// made, or Refused with Wazuh's error number when it made none.
type UpgradeTask struct {
	AgentID string
	TaskID  int64
	Refused int
}

// The states of an upgrade task, as NeoDesk names them.
const (
	UpgradeQueued   = "queued"
	UpgradeRunning  = "running"
	UpgradeUpdated  = "updated"
	UpgradeFailed   = "failed"
	UpgradeTimedOut = "timeout"
	// UpgradeUnknown: the agent can't report the result (Wazuh's legacy
	// upgrade); the next sync's version tells
	UpgradeUnknown = "unknown"
)

// UpgradeResult is an agent's last upgrade task.
type UpgradeResult struct {
	AgentID string
	TaskID  int64
	// State is one of the Upgrade* states
	State string
	// Missing: Wazuh has no task for the agent (Wazuh's error number)
	Missing int
}
