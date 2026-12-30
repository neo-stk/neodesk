package wazuh

// The Client for Wazuh 4.x: the only file that names a 4.x endpoint,
// index, error number or version rule. Checked against Wazuh 4.10.5 and
// 4.14.11 (the API's spec.yaml and real servers in CI).

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// v4Min is the oldest Wazuh NeoDesk supports: from 4.8 on the
// vulnerabilities are in the indexer, and every 4.x before it is out of
// Wazuh's support.
var v4Min = V(4, 8, 0)

// v4Tested is the oldest version CI tests NeoDesk with
// (.github/test-wazuh/versions.txt) and the content pack's minimum. 4.8
// and 4.9 still work; the test warns that they are untested.
var v4Tested = V(4, 10, 0)

// v4Capabilities are the 4.x features that not every 4.x has.
var v4Capabilities = []struct {
	id, name string
	since    Version
	reason   string
}{
	{"events_api", "Sending events through the API", V(4, 6, 0),
		"Wazuh takes events through its API from version 4.6 on."},
	{"vulnerabilities", "Vulnerabilities", V(4, 8, 0),
		"Wazuh keeps vulnerabilities in the indexer from version 4.8 on."},
	{"active_response", "Wazuh's active response", V(4, 0, 0), ""},
	{"sca", "Configuration checks (SCA)", V(4, 0, 0), ""},
	{"content", "Rules, decoders and lists from NeoDesk", V(4, 0, 0), ""},
	{"hot_reload", "Reloading rules without a restart", V(4, 13, 0),
		"Wazuh before 4.13 loads new rules only when the manager restarts."},
	{"inventory", "Inventory from the indexer", V(4, 13, 0),
		"Wazuh keeps the inventory in the indexer from version 4.13 on."},
	{"inventory_extended", "Users, services and browser extensions in the inventory", V(4, 14, 0),
		"Wazuh collects users, services and browser extensions from version 4.14 on."},
}

// v4CapabilityEnds are the capabilities a later version removed: from
// that version on they are unavailable, with the reason.
var v4CapabilityEnds = map[string]struct {
	before Version
	reason string
}{
	"active_response": {V(5, 0, 0), "Wazuh 5 removed the API of its active response."},
}

// restartNote is said next to the restart actions: they are broader than
// what NeoDesk does with them.
const restartNote = "Only from Wazuh 4.13, where reloading analysisd needs it: Wazuh has no narrower action. NeoDesk never restarts a manager."

// v4Permissions is the API role of NeoDesk's user on Wazuh 4.x: every
// action the parts of NeoDesk's Wazuh support call, on the resource
// Wazuh checks it against (the x-rbac-actions of the API's spec.yaml).
// Actions on agents and groups are on every resource of their kind: the
// agents NeoDesk manages are not known in advance, and Wazuh's resources
// take a name or "*", no prefix. Reading and deleting content files is
// narrowed to the content pack's own file names; uploading (rules:update
// and the like) can't be narrowed in Wazuh, and lets a user create a file
// of any name but not replace one, which needs the delete action on that
// file. Lists are the admin's: NeoDesk creates one only where none
// exists, so the role reads them and never deletes one. The inventory comes from the indexer, so syscollector:read is not
// here.
func v4Permissions(v Version) []Permission {
	return buildV4Permissions(rolePackFiles(), v.AtLeast(v4ReloadSince))
}

// rolePackFiles are the pack's files the role names: the shipped pack's,
// read once, unless a test hook gave others.
var (
	shippedFilesOnce sync.Once
	shippedFiles     map[FileKind][]string
	rolePackHook     func() map[FileKind][]string
)

func rolePackFiles() map[FileKind][]string {
	if rolePackHook != nil {
		return rolePackHook()
	}
	shippedFilesOnce.Do(func() { shippedFiles = packFileNames() })
	return shippedFiles
}

// buildV4Permissions is the role for the pack's files; reload adds
// manager:restart, which only Wazuh 4.13 and later need (for the reload).
func buildV4Permissions(files map[FileKind][]string, reload bool) []Permission {
	out := []Permission{
		{Action: "agent:read", Resource: "agent:id:*", Purpose: "List the agents and link them to devices"},
		{Action: "agent:create", Resource: "*:*:*", Purpose: "Register the agents NeoDesk installs"},
		{Action: "agent:delete", Resource: "agent:id:*", Purpose: "Remove the agent of a device NeoDesk uninstalls it from"},
		{Action: "agent:modify_group", Resource: "agent:id:*", Purpose: "Put agents into the group of their organization"},
		{Action: "agent:upgrade", Resource: "agent:id:*", Purpose: "Upgrade agents and read the results"},
		{Action: "group:read", Resource: "group:id:*", Purpose: "Read the agent groups"},
		{Action: "group:create", Resource: "*:*:*", Purpose: "Create the group of an organization"},
		{Action: "group:modify_assignments", Resource: "group:id:*", Purpose: "Put agents into the group of their organization"},
		{Action: "active-response:command", Resource: "agent:id:*", Purpose: "Run Wazuh's active response from NeoDesk"},
		{Action: "sca:read", Resource: "agent:id:*", Purpose: "Read an agent's configuration checks"},
	}
	// Reading rules is on every rule file: the check of an install reads
	// the parents of a site's rule that answers instead of the pack's,
	// to see that it hangs on the pack's rule
	out = append(out, Permission{Action: "rules:read", Resource: "rule:file:*", Purpose: "Read the installed content pack's rules and the parents of a site's rules that hang on them"})
	for _, f := range files[FileRules] {
		out = append(out,
			Permission{Action: "rules:delete", Resource: "rule:file:" + f, Purpose: "Replace, restore and remove the content pack's rules"})
	}
	out = append(out, Permission{Action: "rules:update", Resource: "*:*:*", Purpose: "Upload the content pack's rules"})
	for _, f := range files[FileDecoders] {
		out = append(out,
			Permission{Action: "decoders:read", Resource: "decoder:file:" + f, Purpose: "Read the installed content pack's decoder"},
			Permission{Action: "decoders:delete", Resource: "decoder:file:" + f, Purpose: "Replace, restore and remove the content pack's decoder"})
	}
	out = append(out, Permission{Action: "decoders:update", Resource: "*:*:*", Purpose: "Upload the content pack's decoder"})
	for _, f := range files[FileLists] {
		out = append(out,
			Permission{Action: "lists:read", Resource: "list:file:" + f, Purpose: "Read the content pack's lists"})
	}
	out = append(out,
		Permission{Action: "lists:update", Resource: "*:*:*", Purpose: "Create the content pack's lists where the manager has none"},
		Permission{Action: "logtest:run", Resource: "*:*:*", Purpose: "Check the content pack with Wazuh's logtest"},
		Permission{Action: "event:ingest", Resource: "*:*:*", Purpose: "Send events through the API"},
		Permission{Action: "manager:read", Resource: "*:*:*", Purpose: "Validate the configuration and read the manager's version"},
	)
	if reload {
		out = append(out, Permission{Action: "manager:restart", Resource: "*:*:*", Purpose: "Reload the rules (Wazuh 4.13 and later). NeoDesk never restarts a manager.", Note: restartNote})
	}
	return append(out,
		Permission{Action: "cluster:status", Resource: "*:*:*", Purpose: "See whether Wazuh runs as a cluster"},
		Permission{Action: "cluster:read", Resource: "node:id:*", Purpose: "Read the cluster's name"},
	)
}

// packFileNames are the content pack's files that Wazuh keeps, by kind,
// from the pack this server ships. The pack's names don't depend on its
// base.
func packFileNames() map[FileKind][]string {
	out := map[FileKind][]string{}
	p, err := pack.Generate(pack.Options{})
	if err != nil {
		// A server whose pack doesn't build still names the two files
		out[FileRules], out[FileDecoders] = []string{pack.RulesFile}, []string{pack.DecodersFile}
		return out
	}
	for _, f := range p.Files {
		if k, ok := fileKindOfDir(f.Dir); ok {
			out[k] = append(out[k], f.Name)
		}
	}
	return out
}

// fileKindOfDir is the kind of content file Wazuh 4.x reads from a folder
// of its install, as the pack's files name it.
func fileKindOfDir(dir string) (FileKind, bool) {
	switch dir {
	case "etc/rules":
		return FileRules, true
	case "etc/decoders":
		return FileDecoders, true
	case "etc/lists":
		return FileLists, true
	}
	return "", false
}

// v4PolicyKeys name the policies of the role, one per kind of resource:
// the setup calls them neodesk-<suffix>-<key>.
var v4PolicyKeys = map[string]string{
	"agent:id":     "agents",
	"agent:group":  "agents",
	"group:id":     "groups",
	"rule:file":    "rules",
	"decoder:file": "decoders",
	"list:file":    "lists",
	"node:id":      "cluster",
	"*:*":          "server",
}

// v4WideResources are the resources of the role from before NeoDesk
// narrowed its file permissions: a role that still allows its actions
// there lets NeoDesk read and delete every file of that kind.
var v4WideResources = []string{"rule:file:*", "decoder:file:*", "list:file:*"}

// v4IndexPatterns are what NeoDesk's indexer user reads.
var v4IndexPatterns = []IndexPattern{
	{Pattern: "wazuh-alerts-*", Purpose: "Alerts", Probe: "wazuh-alerts-4.x-neodesk-access-check", since: V(4, 0, 0)},
	{Pattern: "wazuh-states-vulnerabilities-*", Purpose: "Vulnerabilities", Probe: "wazuh-states-vulnerabilities-neodesk-access-check", since: V(4, 8, 0)},
	{Pattern: "wazuh-states-inventory-*", Purpose: "Inventory", Probe: "wazuh-states-inventory-neodesk-access-check", since: V(4, 13, 0)},
}

// What Wazuh allows as names, for the values NeoDesk shows: anything
// else is left out, with a note that a value was not shown.
var (
	hostName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	wazuhName    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	resourceName = regexp.MustCompile(`^(\*|[a-z_-]{1,32}):(\*|[a-z_-]{1,32}):[A-Za-z0-9_.%*-]{1,128}$`)
	itemID       = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// HiddenResource stands for a resource whose name isn't one Wazuh allows.
const HiddenResource = "(a resource whose name is not shown)"

// v4SetupNotes say what the setup does, for the roles route and the docs.
var v4SetupNotes = []string{
	"The setup names every object neodesk-<suffix>, with a random suffix of 16 hex digits of the connection's own.",
	"On the API it owns an object by its name and Wazuh's id. The indexer gives its objects no ids: there NeoDesk treats the role, the user and the role mapping of its random name as its own, and repairs or removes them.",
	"A repeated setup takes policies off its own role and roles off its own user that it didn't put there.",
	"Each policy also lists a resource of the connection's name (agent:id:neodesk-<suffix> and the like): it grants nothing more, and keeps the policies of two connections to one Wazuh apart, because Wazuh refuses two policies with the same body.",
	"An object of its names that the connection didn't make stops the setup before any change; a first setup then picks another suffix.",
}

// v4IndexerCluster are the cluster permissions of the indexer role:
// reading with the multi-request APIs, and the health the test reads.
var v4IndexerCluster = []string{"cluster_composite_ops_ro", "cluster:monitor/health"}

// ObjectName is what the setup calls the objects of a connection whose
// suffix is suffix: the role and users, and with a key, a policy.
func ObjectName(suffix, key string) string {
	if key == "" {
		return "neodesk-" + suffix
	}
	return "neodesk-" + suffix + "-" + key
}

// V4Roles is what NeoDesk's users need on Wazuh 4.x, for the docs and the
// roles route. The names are the setup's pattern; people who make the
// users by hand may call them anything.
func V4Roles() Roles { return v4Roles("<suffix>", v4ReloadSince) }

// v4Roles is the role for a manager of version v (manager:restart only
// from 4.13; an unknown version doesn't get it).
func v4Roles(suffix string, v Version) Roles { return v4RolesFor(suffix, v, "") }

// v4RolesFor is v4Roles narrowed to one agent group: an organization's
// connection acts on the agents of its group only (RoleGroup). Wazuh
// takes agent:group:<name> for every action on agents, and the group's
// own id for the actions on groups. Registering an agent and making a
// group can't be narrowed in Wazuh.
func v4RolesFor(suffix string, v Version, group string) Roles {
	perms := narrowPermissions(v4Permissions(v), group)
	role := APIRole{Name: ObjectName(suffix, ""), Permissions: perms}
	// One policy per kind of resource, in the order the kinds first
	// appear, with every action and resource of that kind
	// A policy holds every action on every resource it lists, so actions
	// on every file of a kind (reading rules) get a policy apart from
	// those on the pack's own files
	at := map[string]int{}
	for _, p := range perms {
		kind := p.Resource[:strings.LastIndexByte(p.Resource, ':')]
		key := v4PolicyKeys[kind]
		if strings.HasSuffix(kind, ":file") && strings.HasSuffix(p.Resource, ":*") {
			key += "-all"
		}
		i, ok := at[key]
		if !ok {
			i = len(role.Policies)
			at[key] = i
			role.Policies = append(role.Policies, Policy{Name: ObjectName(suffix, key)})
		}
		pol := &role.Policies[i]
		if !containsString(pol.Actions, p.Action) {
			pol.Actions = append(pol.Actions, p.Action)
		}
		if !containsString(pol.Resources, p.Resource) {
			pol.Resources = append(pol.Resources, p.Resource)
		}
	}
	// Wazuh refuses a second policy whose body equals one it has, so each
	// policy also names its connection: a resource of the connection's
	// name, which grants nothing more
	for i := range role.Policies {
		pol := &role.Policies[i]
		kind := pol.Resources[0][:strings.LastIndexByte(pol.Resources[0], ':')]
		pol.Resources = append(pol.Resources, kind+":"+ObjectName(suffix, ""))
	}
	idx := IndexerRole{Name: ObjectName(suffix, ""), Cluster: append([]string(nil), v4IndexerCluster...), Actions: []string{"read"}}
	for _, p := range v4IndexPatterns {
		p.Since = p.since.String()
		idx.Indices = append(idx.Indices, p)
	}
	return Roles{API: role, Indexer: idx, Notes: v4SetupNotes}
}

type v4 struct {
	api     *endpoint
	indexer *endpoint
	creds   credentials
	tokens  *tokenCache
	// admin marks a client that signs in with an admin login: a 401 ends
	// its work instead of signing in again with the admin's password
	admin bool
	// node, when set, is the cluster node whose configuration, validation
	// and analysisd the client reads (v4_cluster.go)
	node string
}

// credentials are the users a client signs in with. rev changes with
// every change of a password (the sealed values differ), so a token is
// never used for credentials other than its own.
type credentials struct {
	apiUser, apiPassword         string
	indexerUser, indexerPassword string
	rev                          string
}

// credentialRev is a short digest of the sealed passwords.
func credentialRev(sealed ...string) string {
	h := sha256.New()
	for _, s := range sealed {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// tokenCache keeps API tokens by endpoint, user and credential revision.
// One sign-in per key runs at a time; the others wait for its token.
type tokenCache struct {
	mu      sync.Mutex
	entries map[string]*tokenEntry
	now     func() time.Time
}

type tokenEntry struct {
	// lock is held while a token is read or a sign-in runs: a channel, so
	// a waiter gives up at its own deadline
	lock    chan struct{}
	token   string
	expires time.Time
}

func (e *tokenEntry) acquire(ctx context.Context) error {
	select {
	case e.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *tokenEntry) release() { <-e.lock }

func newTokenCache(now func() time.Time) *tokenCache {
	return &tokenCache{entries: map[string]*tokenEntry{}, now: now}
}

func (t *tokenCache) entry(key string) *tokenEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[key]
	if e == nil {
		e = &tokenEntry{lock: make(chan struct{}, 1)}
		t.entries[key] = e
	}
	return e
}

// dropToken forgets a token Wazuh refused, and only that one: a newer
// token another request signed in for stays.
func (t *tokenCache) dropToken(key, token string) {
	e := t.entry(key)
	e.lock <- struct{}{}
	defer e.release()
	if e.token == token {
		e.token = ""
	}
}

func (c *v4) Supported(v Version) string {
	switch {
	case v.Major != v4Min.Major:
		return fmt.Sprintf("Wazuh %s is not supported yet: NeoDesk works with Wazuh %d.x from %s on.", v, v4Min.Major, v4Min)
	case !v.AtLeast(v4Min):
		return fmt.Sprintf("Wazuh %s is too old: NeoDesk works with Wazuh %s and later.", v, v4Min)
	}
	return ""
}

func (c *v4) Untested(v Version) string {
	if v.AtLeast(v4Tested) {
		return ""
	}
	return fmt.Sprintf("Wazuh %s is older than the oldest version NeoDesk is tested with (%d.%d): it should work, but nothing proves it.",
		v, v4Tested.Major, v4Tested.Minor)
}

func (c *v4) Capabilities(v Version) []Capability {
	out := make([]Capability, 0, len(v4Capabilities))
	for _, k := range v4Capabilities {
		cp := Capability{ID: k.id, Name: k.name, Since: k.since.String(), Available: v.AtLeast(k.since)}
		if !cp.Available {
			cp.Reason = k.reason
		} else if end, ok := v4CapabilityEnds[k.id]; ok && v.AtLeast(end.before) {
			cp.Available, cp.Reason = false, end.reason
		}
		out = append(out, cp)
	}
	return out
}

func (c *v4) Roles(v Version, group string) Roles { return v4RolesFor("<suffix>", v, group) }

// narrowPermissions narrows the actions on every agent and every group to
// one group; group "" leaves them as they are. A one-group role can't
// change the manager for the others on it: it has no rule, decoder or
// list actions, no logtest, no restart, no event ingest (W94) and no
// reading of the manager or the cluster's nodes (W98). The
// content pack and the API event mode on such a manager are a server
// administrator's.
func narrowPermissions(perms []Permission, group string) []Permission {
	if group == "" {
		return perms
	}
	out := make([]Permission, 0, len(perms))
	for _, p := range perms {
		if managesManager(p.Action) {
			continue
		}
		switch p.Resource {
		case "agent:id:*":
			p.Resource = "agent:group:" + group
		case "group:id:*":
			p.Resource = "group:id:" + group
		}
		// What Wazuh can't narrow is said next to it
		switch p.Action {
		case "agent:create":
			p.Note = createAgentNote
		case "group:create":
			p.Note = createGroupNote
		}
		out = append(out, p)
	}
	// An agent NeoDesk registers is in no group until its first
	// connection, then in Wazuh's default group: moving it into the
	// organization's group needs the action on the default group's agents,
	// and taking it out of default the default group's assignments (W104;
	// the agents sync does both then, group_wait.go)
	return append(out, Permission{Action: "agent:modify_group", Resource: "agent:group:default",
		Purpose: "Put an agent NeoDesk registered into the organization's group once it has connected and sits in the default group",
		Note:    defaultGroupNote},
		Permission{Action: "group:modify_assignments", Resource: "group:id:default",
			Purpose: "Take that agent out of the default group, so it is in the organization's group only"})
}

// defaultGroupNote is said next to the one-group role's action on the
// default group: what it allows on a Wazuh several organizations share.
const defaultGroupNote = "On a Wazuh several organizations share, this lets the role move any agent that is still in the default group into its organization's group, and with group:modify_assignments on group:id:default take it out of the default group. A new agent is in no group until its first connection, then in the default group until NeoDesk's next sync puts it into the organization's group and takes it out of the default group. NeoDesk moves only an agent it registered for a device and checks that it is that agent before it takes it out of the default group. The setup makes this login for NeoDesk alone and shows it to nobody: a provider who hands such a login to an organization lets it take any agent still in the default group, and take a provider's agent that is in the default group and another group out of the default group."

// createAgentNote and createGroupNote are said next to the two actions of
// the one-group role that Wazuh can't narrow to a group.
const (
	createAgentNote = "Wazuh can't narrow this to a group. On a Wazuh several organizations share, the role can register agents; they start in the default group, which a connection of the server or of a whole manager reads. NeoDesk registers an agent only when it installs one on a device."
	createGroupNote = "Wazuh can't narrow this to a group. On a Wazuh several organizations share, the role can make any group, also one named for another organization before that organization's connection makes it. NeoDesk makes no group but its organization's."
)

// managesManager reports whether an action changes the manager for every
// connection on it.
func managesManager(action string) bool {
	for _, prefix := range []string{"rules:", "decoders:", "lists:", "logtest:"} {
		if strings.HasPrefix(action, prefix) {
			return true
		}
	}
	// Nor does it read the manager itself: its logs and configuration
	// name every organization's agents (W98). Without cluster:read the
	// connection shows no cluster or node name; the version comes from the
	// API's root, which needs no permission
	return action == "manager:restart" || action == "event:ingest" || action == "manager:read" || action == "cluster:read"
}

func (c *v4) PatternAvailable(p IndexPattern, v Version) (bool, string) {
	if v.IsZero() || v.AtLeast(p.since) {
		return true, ""
	}
	return false, fmt.Sprintf("Wazuh has %s from version %d.%d on.", strings.ToLower(p.Purpose), p.since.Major, p.since.Minor)
}

// ---- errors in NeoDesk's own words

// v4Codes are Wazuh 4.x error numbers and what NeoDesk says for them.
// Wazuh's own text is never shown: it can quote what it was sent.
var v4Codes = map[int]string{
	1701: "The agent does not exist.",
	1703: "This can't be done for the manager (agent 000).",
	1707: "The agent is not connected.",
	1740: "The agent is not connected.",
	1710: "The group does not exist.",
	1017: "Wazuh is still starting: some of its services are not ready yet.",
	3013: "Wazuh runs no cluster.",
	3020: "The nodes of the Wazuh cluster didn't answer each other in time.",
	3021: "Wazuh didn't finish the request within its own time limit. It is busy, has just started, or waits for an agent that doesn't answer.",
	4000: "Permission denied.",
	4002: "The role does not exist.",
	4005: "The name exists already.",
	4006: "Wazuh refused the policy.",
	4007: "The policy does not exist.",
	4009: "The name or the policy exists already.",
	4010: "The policy is not linked to the role.",
	4011: "The policy is linked to the role already.",
	4013: "The name exists already.",
	4016: "The role is not linked to the user.",
	4017: "The role is linked to the user already.",
	4019: "Wazuh does not know the resource.",
	5000: "Wazuh could not create the user.",
	5001: "The user does not exist.",
	5004: "Wazuh could not change or remove the user.",
	5007: "Wazuh refused the password as not safe enough.",
	5009: "Wazuh refused the password as not safe enough.",
	5011: "An administrator user can only be changed by itself.",
	6000: "Too many failed sign-ins from NeoDesk's address: Wazuh blocks it for a while.",
	6001: "Wazuh's limit of requests a minute was reached.",
	6005: "Wazuh's limit of events a minute was reached.",
}

// statusText is what NeoDesk says for an HTTP status without a known
// Wazuh error number.
func statusText(target string, status int) string {
	who := "Wazuh"
	if target == TargetIndexer {
		who = "The indexer"
	}
	switch {
	case status == http.StatusUnauthorized:
		return "Wrong user or password, or the sign-in has ended."
	case status == http.StatusForbidden:
		return "Permission denied."
	case status == http.StatusNotFound:
		return "Not found."
	case status == http.StatusRequestEntityTooLarge:
		return "The request is too large."
	case status == http.StatusTooManyRequests:
		return who + "'s limit of requests was reached."
	case status >= 500 && status != http.StatusInternalServerError:
		return who + " is not available."
	case status == http.StatusInternalServerError:
		return who + " failed with an internal error."
	}
	return who + " refused the request."
}

func codeText(target string, code, status int) string {
	if s, ok := v4Codes[code]; ok {
		return s
	}
	return statusText(target, status)
}

// envelope is every answer of Wazuh's API.
type envelope struct {
	Data  json.RawMessage `json:"data"`
	Error int             `json:"error"`
}

// itemsData is the data of an answer about many items.
type itemsData struct {
	Affected    json.RawMessage `json:"affected_items"`
	Total       int             `json:"total_affected_items"`
	TotalFailed int             `json:"total_failed_items"`
	Failed      []struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
		ID []any `json:"id"`
	} `json:"failed_items"`
}

func (d *itemsData) failures() []Failure {
	out := make([]Failure, 0, len(d.Failed))
	for _, f := range d.Failed {
		ids := make([]string, 0, len(f.ID))
		for _, id := range f.ID {
			if s := fmt.Sprint(id); itemID.MatchString(s) {
				ids = append(ids, s)
			}
		}
		out = append(out, Failure{Code: f.Error.Code, Message: codeText(TargetAPI, f.Error.Code, http.StatusOK), IDs: ids})
	}
	return out
}

func apiError(status int, body []byte) *RequestError {
	code := codeOf(body)
	kind := KindFailed
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		kind = KindDenied
	case v4PassingCodes[code]:
		kind = KindUnreachable
	}
	return &RequestError{Target: TargetAPI, Kind: kind, Status: status, Code: code, Message: codeText(TargetAPI, code, status)}
}

// v4PassingCodes are the errors of a Wazuh that didn't get to a request or
// to its end, so the same one can work a moment later: 1017 is a manager
// that still starts, 3020 a cluster whose nodes didn't answer each other,
// and 3021 a request Wazuh gave up (timedOut). They don't say whether a
// write was done.
var v4PassingCodes = map[int]bool{1017: true, 3020: true, 3021: true}

// passing reports whether err is one of v4PassingCodes.
func passing(err error) bool {
	var re *RequestError
	return errors.As(err, &re) && re.Target == TargetAPI && v4PassingCodes[re.Code]
}

// onceKey marks a read that is not sent again after a passing error.
type onceKey struct{}

// timedOut reports whether a request to Wazuh's API wasn't done in time:
// Wazuh gave it up after its own 10 seconds (3021), or gave no answer at all
// within NeoDesk's.
//
// Wazuh's API runs ordinary requests in one worker process, one at a time.
// The request goes on there after the answer, and until it is done every
// other one ends in the same way: when it waits for an agent that doesn't
// answer, for a minute. The first request after a start is slow as well,
// because the worker process starts with it, on each node of a cluster.
func timedOut(err error) bool {
	var re *RequestError
	return errors.As(err, &re) && re.Target == TargetAPI && (re.Code == 3021 || re.Status == 0 && re.Message == noAnswer)
}

func basic(user, password string) func(*http.Request) {
	return func(r *http.Request) { r.SetBasicAuth(user, password) }
}

func bearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

// ---- the API

func (c *v4) tokenKey() string {
	return c.api.base.String() + "\x00" + c.creds.apiUser + "\x00" + c.creds.rev
}

// tokenExpiry reads the exp claim of Wazuh's JWT, without checking it:
// only to know when to sign in again. 15 minutes when there is none.
func tokenExpiry(token string, now time.Time) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) == 3 {
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			var claims struct {
				Exp int64 `json:"exp"`
			}
			if json.Unmarshal(raw, &claims) == nil && claims.Exp > 0 {
				return time.Unix(claims.Exp, 0)
			}
		}
	}
	return now.Add(15 * time.Minute)
}

func (c *v4) Login(ctx context.Context) error {
	_, err := c.token(ctx)
	return err
}

// token is the cached token, or a new one. A token is used until 30
// seconds before it ends. One sign-in per key runs at a time.
func (c *v4) token(ctx context.Context) (string, error) {
	e := c.tokens.entry(c.tokenKey())
	if err := e.acquire(ctx); err != nil {
		return "", &RequestError{Target: TargetAPI, Kind: KindUnreachable, Message: "gave up waiting for another sign-in"}
	}
	defer e.release()
	if e.token != "" && c.tokens.now().Before(e.expires) {
		return e.token, nil
	}
	if c.creds.apiUser == "" || c.creds.apiPassword == "" {
		return "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the connection has no API user and password"}
	}
	res, err := c.api.send(ctx, http.MethodPost, "/security/user/authenticate", nil, nil, basic(c.creds.apiUser, c.creds.apiPassword))
	if err != nil {
		return "", err
	}
	if res.Status != http.StatusOK {
		c.api.count(resultOf(res.Status))
		return "", apiError(res.Status, res.Body)
	}
	var env envelope
	var data struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(res.Body, &env) != nil || json.Unmarshal(env.Data, &data) != nil || data.Token == "" {
		c.api.count(ResultFailed)
		return "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: res.Status, Message: "the sign-in answer holds no token"}
	}
	c.api.count(ResultOK)
	e.token = data.Token
	e.expires = tokenExpiry(data.Token, c.tokens.now()).Add(-30 * time.Second)
	return data.Token, nil
}

func resultOf(status int) string {
	switch {
	case status >= 200 && status < 300:
		return ResultOK
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ResultDenied
	}
	return ResultFailed
}

// rawCall sends one API request with the token and answers a 2xx answer
// as it is (a file, the manager's answer to a raw read). Another status is
// an error, counted.
func (c *v4) rawCall(ctx context.Context, method, path string, q url.Values, body any) (*answer, error) {
	res, err := c.sendAPI(ctx, method, path, q, body, nil)
	if err != nil {
		return nil, err
	}
	if res.Status < 200 || res.Status >= 300 {
		c.api.count(resultOf(res.Status))
		return nil, apiError(res.Status, res.Body)
	}
	return res, nil
}

// call sends one API request with the token. A 401 (a token Wazuh ended
// early, or revoked after a change of the user's roles) signs in again
// once, unless the client works with an admin login. Wazuh's "error" 1
// (nothing done) is an error; "error" 2 (part done) is a KindPartial
// error unless partialOK, when the caller reads the failed items itself.
func (c *v4) call(ctx context.Context, method, path string, q url.Values, body any, partialOK bool) (*envelope, error) {
	res, err := c.sendAPI(ctx, method, path, q, body, nil)
	if err != nil {
		return nil, err
	}
	if res.Status < 200 || res.Status >= 300 {
		c.api.count(resultOf(res.Status))
		return nil, apiError(res.Status, res.Body)
	}
	var env envelope
	if err := json.Unmarshal(res.Body, &env); err != nil {
		c.api.count(ResultFailed)
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: res.Status, Message: "the answer is not JSON"}
	}
	if env.Error == 0 {
		c.api.count(ResultOK)
		return &env, nil
	}
	var d itemsData
	_ = json.Unmarshal(env.Data, &d)
	failed := d.failures()
	code := 0
	if len(failed) > 0 {
		code = failed[0].Code
	}
	if env.Error == 2 {
		c.api.count(ResultPartial)
		if partialOK {
			return &env, nil
		}
		return &env, &RequestError{Target: TargetAPI, Kind: KindPartial, Status: res.Status, Code: code, Failed: failed,
			Message: fmt.Sprintf("Wazuh did only part of it: %d of %d failed (%s)", d.TotalFailed, d.Total+d.TotalFailed, codeText(TargetAPI, code, res.Status))}
	}
	c.api.count(ResultFailed)
	return &env, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: res.Status, Code: code, Failed: failed,
		Message: codeText(TargetAPI, code, res.Status)}
}

// sendAPI renews a stale token once, and sends a read once more after a
// passing error (v4PassingCodes). A write is never repeated here, and an
// admin's reads aren't either: the setup starts over as a whole
// (Service.SetUp). It charges the event budget at each actual attempt when
// the caller provides a reservation function.
func (c *v4) sendAPI(ctx context.Context, method, path string, q url.Values, body any, reserve func(context.Context) error) (*answer, error) {
	again := method == http.MethodGet && !c.admin && ctx.Value(onceKey{}) == nil
	for attempt := 0; ; attempt++ {
		token, err := c.token(ctx)
		if err != nil {
			return nil, err
		}
		res, err := c.api.sendBefore(ctx, method, path, q, body, bearer(token), reserve)
		if err != nil {
			return nil, err
		}
		if again && res.Status >= http.StatusInternalServerError && v4PassingCodes[codeOf(res.Body)] {
			again = false
			attempt--
			c.api.count(ResultFailed)
			continue
		}
		if res.Status != http.StatusUnauthorized || attempt > 0 || c.admin {
			return res, nil
		}
		c.api.count(ResultDenied)
		c.tokens.dropToken(c.tokenKey(), token)
	}
}

func eventAPIReason(raw string) string {
	v, ok := ParseVersion(raw)
	if !ok {
		return "NeoDesk could not determine the Wazuh version."
	}
	return (&v4{}).Supported(v)
}

// IngestEvents matches Wazuh's echoed lines against exactly the request
// sent. Neither the echoed lines nor Wazuh's error text leave this method.
func (c *v4) IngestEvents(ctx context.Context, lines []string, reserve func(context.Context) error) ([]EventReceipt, error) {
	if len(lines) == 0 || len(lines) > MaxEventBatch {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "send between 1 and 100 lines"}
	}
	body := struct {
		Events []string `json:"events"`
	}{lines}
	res, err := c.sendAPI(ctx, http.MethodPost, "/events", nil, body, reserve)
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusOK {
		c.api.count(resultOf(res.Status))
		return nil, apiError(res.Status, res.Body)
	}
	invalid := func() ([]EventReceipt, error) {
		c.api.count(ResultFailed)
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: res.Status, Message: "the answer does not account for the submitted lines"}
	}
	var env struct {
		Error *int `json:"error"`
		Data  struct {
			Affected []string `json:"affected_items"`
			Failed   []struct {
				ID    []string `json:"id"`
				Error struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"failed_items"`
			TotalAffected int `json:"total_affected_items"`
			TotalFailed   int `json:"total_failed_items"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &env) != nil || env.Error == nil || *env.Error < 0 || *env.Error > 2 {
		return invalid()
	}
	d := env.Data
	if len(d.Affected) != d.TotalAffected || d.TotalAffected+d.TotalFailed != len(lines) {
		return invalid()
	}
	positions := make(map[string]int, len(lines))
	for i, line := range lines {
		if _, duplicate := positions[line]; duplicate {
			return invalid()
		}
		positions[line] = i
	}
	receipts := make([]EventReceipt, len(lines))
	match := func(line string, receipt EventReceipt) bool {
		i, ok := positions[line]
		if ok {
			receipts[i] = receipt
			delete(positions, line)
		}
		return ok
	}
	for _, line := range d.Affected {
		if !match(line, EventReceipt{Accepted: true}) {
			return invalid()
		}
	}
	for _, failed := range d.Failed {
		code := failed.Error.Code
		for _, line := range failed.ID {
			// 1012 means analysisd can't fit this line. Socket errors and
			// unexpected error codes can clear when the receiver recovers.
			if !match(line, EventReceipt{Final: code == 1012, Code: code}) {
				return invalid()
			}
		}
	}
	if len(positions) != 0 {
		return invalid()
	}
	switch {
	case d.TotalFailed == 0:
		c.api.count(ResultOK)
	case d.TotalAffected == 0:
		c.api.count(ResultFailed)
	default:
		c.api.count(ResultPartial)
	}
	return receipts, nil
}

func (c *v4) apiVersion(ctx context.Context) (Version, string, error) {
	env, err := c.call(ctx, http.MethodGet, "/", nil, nil, false)
	if err != nil {
		return Version{}, "", err
	}
	var root struct {
		APIVersion string `json:"api_version"`
		Hostname   string `json:"hostname"`
	}
	if err := json.Unmarshal(env.Data, &root); err != nil {
		return Version{}, "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the answer names no version"}
	}
	v, ok := ParseVersion(root.APIVersion)
	if !ok {
		return Version{}, "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the version in the answer can't be read"}
	}
	return v, root.Hostname, nil
}

func (c *v4) Info(ctx context.Context) (Info, error) {
	v, host, err := c.apiVersion(ctx)
	if err != nil {
		return Info{}, err
	}
	return c.infoAfterRoot(ctx, v, host)
}

// rootInfo is what the API's root says: the version, and the host name
// when it is one Wazuh allows.
func rootInfo(v Version, host string) Info {
	info := Info{Version: v}
	if hostName.MatchString(host) {
		info.Hostname = host
	} else if host != "" {
		info.Hidden = append(info.Hidden, "hostname")
	}
	return info
}

// infoAfterRoot is Info once the API's root answered version v and the
// host name host: the cluster comes on top.
func (c *v4) infoAfterRoot(ctx context.Context, v Version, host string) (Info, error) {
	info := rootInfo(v, host)
	info.CertSHA256 = c.api.certFingerprint()
	// The cluster: without cluster:status it stays unknown, which the
	// permission stage of the test names
	if env, err := c.call(ctx, http.MethodGet, "/cluster/status", nil, nil, false); err == nil {
		var st struct {
			Enabled string `json:"enabled"`
			Running string `json:"running"`
		}
		if json.Unmarshal(env.Data, &st) == nil && (st.Enabled == "yes" || st.Enabled == "no") &&
			(st.Running == "yes" || st.Running == "no") {
			info.Cluster.Known = true
			info.Cluster.Enabled, info.Cluster.Running = st.Enabled == "yes", st.Running == "yes"
		}
	} else if !Denied(err) {
		return info, err
	}
	if info.Cluster.Running {
		if env, err := c.call(ctx, http.MethodGet, "/cluster/local/info", nil, nil, false); err == nil {
			var d itemsData
			var nodes []struct {
				Node    string `json:"node"`
				Cluster string `json:"cluster"`
			}
			if json.Unmarshal(env.Data, &d) == nil && json.Unmarshal(d.Affected, &nodes) == nil && len(nodes) > 0 {
				if wazuhName.MatchString(nodes[0].Cluster) {
					info.Cluster.Name = nodes[0].Cluster
				} else {
					info.Hidden = append(info.Hidden, "cluster name")
				}
				if wazuhName.MatchString(nodes[0].Node) {
					info.Cluster.Node = nodes[0].Node
				} else {
					info.Hidden = append(info.Hidden, "node name")
				}
			}
		} else if !Denied(err) {
			return info, err
		}
	}
	return info, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (c *v4) OwnPermissions(ctx context.Context) (Grants, error) {
	g := Grants{Actions: map[string]map[string]string{}}
	env, err := c.call(ctx, http.MethodGet, "/security/users/me/policies", nil, nil, false)
	if err != nil {
		return g, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &raw); err != nil {
		return g, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the permissions can't be read"}
	}
	for action, v := range raw {
		if action == "rbac_mode" {
			var mode string
			_ = json.Unmarshal(v, &mode)
			g.Black = mode == "black"
			continue
		}
		var rules map[string]string
		if json.Unmarshal(v, &rules) == nil {
			// A resource that isn't one of Wazuh's names counts, but its
			// text is not shown
			clean := make(map[string]string, len(rules))
			for res, effect := range rules {
				if !resourceName.MatchString(res) {
					res = HiddenResource
				}
				if effect == "deny" || clean[res] == "" {
					clean[res] = effect
				}
			}
			g.Actions[action] = clean
		}
	}
	return g, nil
}

// agentFields are what NeoDesk reads of an agent.
const agentFields = "id,name,ip,registerIP,status,version,lastKeepAlive,dateAdd,os.name,os.platform,os.version,os.arch,group,node_name,group_config_status"

func (c *v4) Agents(ctx context.Context, q AgentQuery) (*AgentPage, error) {
	limit := q.Limit
	if limit <= 0 || limit > MaxAgentPage {
		limit = MaxAgentPage
	}
	params := url.Values{}
	params.Set("offset", strconv.Itoa(max(q.Offset, 0)))
	params.Set("limit", strconv.Itoa(limit))
	params.Set("select", agentFields)
	params.Set("sort", "+id")
	if len(q.Status) > 0 {
		params.Set("status", strings.Join(q.Status, ","))
	}
	if q.Group != "" {
		if !wazuhName.MatchString(q.Group) {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the group name is not one Wazuh allows"}
		}
		params.Set("group", q.Group)
	}
	if len(q.IDs) > 0 {
		for _, id := range q.IDs {
			if !agentIDPattern.MatchString(id) {
				return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one Wazuh gives"}
			}
		}
		params.Set("agents_list", strings.Join(q.IDs, ","))
	}
	if q.Name != "" {
		if !agentNamePattern.MatchString(q.Name) {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent name is not one Wazuh allows"}
		}
		params.Set("name", q.Name)
	}
	env, err := c.call(ctx, http.MethodGet, "/agents", params, nil, true)
	if err != nil {
		return nil, err
	}
	var d itemsData
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the agents can't be read"}
	}
	var items []struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		IP            string `json:"ip"`
		RegisterIP    string `json:"registerIP"`
		Status        string `json:"status"`
		Version       string `json:"version"`
		LastKeepAlive string `json:"lastKeepAlive"`
		DateAdd       string `json:"dateAdd"`
		OS            struct {
			Name     string `json:"name"`
			Platform string `json:"platform"`
			Version  string `json:"version"`
			Arch     string `json:"arch"`
		} `json:"os"`
		Group             []string `json:"group"`
		NodeName          string   `json:"node_name"`
		GroupConfigStatus string   `json:"group_config_status"`
	}
	if len(d.Affected) > 0 {
		if err := json.Unmarshal(d.Affected, &items); err != nil {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the agents can't be read"}
		}
	}
	// A page holds at most what was asked for: more is refused, not kept
	if len(items) > limit {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the page holds more agents than asked for"}
	}
	page := &AgentPage{Agents: make([]Agent, 0, len(items)), Total: d.Total, Failed: d.failures(), Partial: env.Error == 2}
	for _, it := range items {
		page.Agents = append(page.Agents, Agent{
			ID: it.ID, Name: it.Name, IP: it.IP, RegisterIP: it.RegisterIP, Status: it.Status, Version: it.Version,
			LastKeepAlive: it.LastKeepAlive, DateAdd: it.DateAdd,
			OS:     AgentOS{Name: it.OS.Name, Platform: it.OS.Platform, Version: it.OS.Version, Arch: it.OS.Arch},
			Groups: append([]string{}, it.Group...), Node: it.NodeName, GroupConfig: it.GroupConfigStatus,
		})
	}
	return page, nil
}

// v4ManagerAgent is the manager's own agent: every 4.x manager has it,
// so a list of the agents without it is not complete (a role narrowed to
// some agents answers 200 with fewer items, not 403).
const v4ManagerAgent = "000"

func (c *v4) ManagerAgent() string { return v4ManagerAgent }

// AgentLabels reads GET /agents/{id}/config/agent/labels: the labels of
// the agent's running configuration, asked of the agent itself. Wazuh
// answers 1740 for an agent that is not active, 1117 for one it still
// calls active but can't reach (a computer switched off a moment ago) and
// 1703 for the manager.
// Nothing else in the API names an agent's labels, and an agent that hangs
// keeps Wazuh's whole API waiting for a minute (timedOut), so this is asked
// once only.
// Labels in the alerts index lag one keepalive behind a change, and
// GET /agents doesn't carry them (checked on 4.14.11).
func (c *v4) AgentLabels(ctx context.Context, id string) (map[string]string, error) {
	if !agentIDPattern.MatchString(id) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one Wazuh gives"}
	}
	path := "/agents/" + id + "/config/agent/labels"
	env, err := c.call(context.WithValue(ctx, onceKey{}, true), http.MethodGet, path, nil, nil, false)
	if err != nil {
		var re *RequestError
		if errors.As(err, &re) && (re.Code == 1740 || re.Code == 1707 || re.Code == 1117 || re.Code == 1703) {
			return nil, ErrAgentNotActive
		}
		return nil, err
	}
	var d struct {
		Labels []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the labels can't be read"}
	}
	out := make(map[string]string, len(d.Labels))
	for _, l := range d.Labels {
		out[l.Key] = l.Value
	}
	return out, nil
}

// RegisterAgent is POST /agents/insert {name, ip, key}: Wazuh picks the id
// and answers it with the base64 of the client.keys line "<id> <name> any
// <key>". It needs the same agent:create as POST /agents, and Wazuh's log
// shows the key as ****. A name in use answers 400 with error 1705, but only
// with force off: without it Wazuh replaces an agent of the name that has
// been disconnected for an hour. Checked on 4.10.5 and 4.14.11.
func (c *v4) RegisterAgent(ctx context.Context, name, key string) (*Registration, error) {
	if !agentNamePattern.MatchString(name) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent name is not one Wazuh allows"}
	}
	if !agentKeyPattern.MatchString(key) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent's key is not one Wazuh allows"}
	}
	path := "/agents/insert"
	env, err := c.call(ctx, http.MethodPost, path, nil, map[string]any{"name": name, "ip": "any", "key": key,
		"force": map[string]bool{"enabled": false}}, false)
	if err != nil {
		var re *RequestError
		if errors.As(err, &re) && re.Code == 1705 {
			return nil, ErrAgentNameTaken
		}
		return nil, err
	}
	var d struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the registration can't be read"}
	}
	reg, err := registrationOf(d.ID, name, d.Key)
	if err != nil {
		return nil, err
	}
	if reg.Key != key {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "Wazuh registered the agent with another key"}
	}
	return reg, nil
}

// AgentKey is GET /agents/{id}/key.
func (c *v4) AgentKey(ctx context.Context, id, name string) (*Registration, error) {
	if !agentIDPattern.MatchString(id) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one Wazuh gives"}
	}
	path := "/agents/" + id + "/key"
	env, err := c.call(ctx, http.MethodGet, path, nil, nil, false)
	if err != nil {
		return nil, err
	}
	var d itemsData
	var items []struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if json.Unmarshal(env.Data, &d) != nil || json.Unmarshal(d.Affected, &items) != nil || len(items) != 1 {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the agent's key can't be read"}
	}
	return registrationOf(items[0].ID, name, items[0].Key)
}

// registrationOf checks Wazuh's encoded client.keys line: the id and name
// it names must be the ones asked for and the key 64 hex digits. Nothing
// of the line reaches an error.
func registrationOf(id, name, encoded string) (*Registration, error) {
	bad := &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the agent's key is not one NeoDesk can use"}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, bad
	}
	defer clear(raw)
	fields := strings.Fields(string(raw))
	if len(fields) != 4 || fields[0] != id || fields[1] != name || !agentIDPattern.MatchString(id) || !agentKeyPattern.MatchString(fields[3]) {
		return nil, bad
	}
	return &Registration{ID: id, Name: name, Key: fields[3]}, nil
}

// agentKeyPattern is the key of a client.keys line.
var agentKeyPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// AssignAgentGroup is PUT /agents/{id}/group/{group}.
func (c *v4) AssignAgentGroup(ctx context.Context, id, group string) error {
	if !agentIDPattern.MatchString(id) || !wazuhName.MatchString(group) {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent or group is not one Wazuh allows"}
	}
	path := "/agents/" + id + "/group/" + group
	_, err := c.call(ctx, http.MethodPut, path, nil, nil, false)
	return err
}

// RemoveAgentGroup is DELETE /agents/{id}/group/{group}: the one-group
// role may do it for its own group and for default (agent:modify_group and
// group:modify_assignments on it).
func (c *v4) RemoveAgentGroup(ctx context.Context, id, group string) error {
	if !agentIDPattern.MatchString(id) || !wazuhName.MatchString(group) {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent or group is not one Wazuh allows"}
	}
	path := "/agents/" + id + "/group/" + group
	_, err := c.call(ctx, http.MethodDelete, path, nil, nil, false)
	return err
}

// AgentGroupExists is GET /groups?groups_list=<group>: Wazuh lists the
// group, or fails it with 1710 when it doesn't have it.
func (c *v4) AgentGroupExists(ctx context.Context, group string) (bool, error) {
	if !wazuhName.MatchString(group) {
		return false, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the group name is not one Wazuh allows"}
	}
	q := url.Values{}
	q.Set("groups_list", group)
	q.Set("select", "name")
	env, err := c.call(ctx, http.MethodGet, "/groups", q, nil, true)
	var re *RequestError
	if errors.As(err, &re) && re.Code == v4GroupMissing {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var d itemsData
	var items []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(env.Data, &d) != nil || (len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil) {
		return false, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the groups can't be read"}
	}
	for _, it := range items {
		if it.Name == group {
			return true, nil
		}
	}
	for _, f := range d.failures() {
		if f.Code == v4GroupMissing {
			return false, nil
		}
	}
	return false, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the groups can't be read"}
}

// CreateAgentGroup is POST /groups {group_id}; Wazuh answers 1711 for a
// group it has already.
func (c *v4) CreateAgentGroup(ctx context.Context, group string) error {
	if !wazuhName.MatchString(group) {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the group name is not one Wazuh allows"}
	}
	_, err := c.call(ctx, http.MethodPost, "/groups", nil, map[string]string{"group_id": group}, false)
	var re *RequestError
	if errors.As(err, &re) && re.Code == v4GroupExists {
		return nil
	}
	return err
}

// UpgradeAgents is PUT /agents/upgrade with the agents and
// upgrade_version: Wazuh's upgrade module sends each agent the WPK
// package of that version from Wazuh's repository and answers a task per
// agent it took. It never upgrades an agent above its manager.
func (c *v4) UpgradeAgents(ctx context.Context, ids []string, version Version) ([]UpgradeTask, error) {
	if len(ids) == 0 || len(ids) > MaxUpgradeBatch || version.IsZero() {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "name 1 to 100 agents and a version"}
	}
	for _, id := range ids {
		if !agentIDPattern.MatchString(id) || id == v4ManagerAgent {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one NeoDesk upgrades"}
		}
	}
	q := url.Values{}
	q.Set("agents_list", strings.Join(ids, ","))
	q.Set("upgrade_version", version.String())
	path := "/agents/upgrade"
	env, err := c.call(ctx, http.MethodPut, path, q, nil, true)
	var re *RequestError
	if err != nil && !(errors.As(err, &re) && re.Kind == KindFailed && len(re.Failed) > 0) {
		return nil, err
	}
	var d itemsData
	if json.Unmarshal(env.Data, &d) != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the upgrade tasks can't be read"}
	}
	var items []struct {
		Agent  string `json:"agent"`
		TaskID int64  `json:"task_id"`
	}
	if len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the upgrade tasks can't be read"}
	}
	asked := map[string]bool{}
	for _, id := range ids {
		asked[id] = true
	}
	out := []UpgradeTask{}
	for _, it := range items {
		if asked[it.Agent] {
			out = append(out, UpgradeTask{AgentID: it.Agent, TaskID: it.TaskID})
			delete(asked, it.Agent)
		}
	}
	for _, f := range d.failures() {
		for _, id := range f.IDs {
			if asked[id] {
				out = append(out, UpgradeTask{AgentID: id, Refused: max(f.Code, 1)})
				delete(asked, id)
			}
		}
	}
	return out, nil
}

// UpgradeResults is GET /agents/upgrade_result with the agents: the last
// upgrade task of each, its status mapped to NeoDesk's states.
func (c *v4) UpgradeResults(ctx context.Context, ids []string) ([]UpgradeResult, error) {
	if len(ids) == 0 || len(ids) > MaxUpgradeBatch {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "name 1 to 100 agents"}
	}
	for _, id := range ids {
		if !agentIDPattern.MatchString(id) {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one Wazuh gives"}
		}
	}
	q := url.Values{}
	q.Set("agents_list", strings.Join(ids, ","))
	path := "/agents/upgrade_result"
	env, err := c.call(ctx, http.MethodGet, path, q, nil, true)
	var re *RequestError
	if err != nil && !(errors.As(err, &re) && re.Kind == KindFailed && len(re.Failed) > 0) {
		return nil, err
	}
	var d itemsData
	if json.Unmarshal(env.Data, &d) != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the upgrade results can't be read"}
	}
	var items []struct {
		Agent  string `json:"agent"`
		TaskID int64  `json:"task_id"`
		Status string `json:"status"`
	}
	if len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the upgrade results can't be read"}
	}
	out := []UpgradeResult{}
	for _, it := range items {
		out = append(out, UpgradeResult{AgentID: it.Agent, TaskID: it.TaskID, State: v4UpgradeState(it.Status)})
	}
	for _, f := range d.failures() {
		for _, id := range f.IDs {
			out = append(out, UpgradeResult{AgentID: id, State: UpgradeFailed, Missing: max(f.Code, 1)})
		}
	}
	return out, nil
}

// v4UpgradeState maps the status of Wazuh's upgrade task.
func v4UpgradeState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "in queue", "pending":
		return UpgradeQueued
	case "updating", "in progress":
		return UpgradeRunning
	case "updated", "done":
		return UpgradeUpdated
	case "timeout":
		return UpgradeTimedOut
	case "legacy":
		return UpgradeUnknown
	}
	if strings.HasPrefix(strings.ToLower(status), "legacy") {
		return UpgradeUnknown
	}
	return UpgradeFailed
}

// Wazuh's error numbers for a group it doesn't have and one it has.
const (
	v4GroupMissing = 1710
	v4GroupExists  = 1711
)

// RemoveAgent is DELETE /agents with the agent, every status and
// older_than=0s: without it Wazuh keeps agents younger than seven days.
func (c *v4) RemoveAgent(ctx context.Context, id string) error {
	if !agentIDPattern.MatchString(id) || id == v4ManagerAgent {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "the agent id is not one NeoDesk removes"}
	}
	q := url.Values{}
	q.Set("agents_list", id)
	q.Set("status", "all")
	q.Set("older_than", "0s")
	env, err := c.call(ctx, http.MethodDelete, "/agents", q, nil, false)
	if err != nil {
		return err
	}
	var d itemsData
	if json.Unmarshal(env.Data, &d) != nil || len(d.Failed) > 0 {
		return &RequestError{Target: TargetAPI, Kind: KindFailed, Status: http.StatusOK, Message: "Wazuh did not remove the agent"}
	}
	return nil
}

// agentIDPattern is an agent id as Wazuh 4.x gives them: three digits or
// more.
var agentIDPattern = regexp.MustCompile(`^[0-9]{3,9}$`)

// ---- the indexer

func indexerError(status int) *RequestError {
	kind := KindFailed
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		kind = KindDenied
	}
	return &RequestError{Target: TargetIndexer, Kind: kind, Status: status, Message: statusText(TargetIndexer, status)}
}

func (c *v4) indexerCall(ctx context.Context, method, path string, q url.Values, body any, auth func(*http.Request), out any) (int, error) {
	if c.indexer == nil {
		return 0, &RequestError{Target: TargetIndexer, Kind: KindInvalid, Message: "the connection has no indexer address"}
	}
	res, err := c.indexer.send(ctx, method, path, q, body, auth)
	if err != nil {
		return 0, err
	}
	c.indexer.count(resultOf(res.Status))
	if res.Status < 200 || res.Status >= 300 {
		return res.Status, indexerError(res.Status)
	}
	if out != nil {
		if err := json.Unmarshal(res.Body, out); err != nil {
			return res.Status, &RequestError{Target: TargetIndexer, Kind: KindInvalid, Status: res.Status, Message: "the answer is not JSON"}
		}
	}
	return res.Status, nil
}

func (c *v4) indexerAuth() func(*http.Request) {
	return basic(c.creds.indexerUser, c.creds.indexerPassword)
}

func (c *v4) IndexerLogin(ctx context.Context) (string, error) {
	if c.creds.indexerUser == "" || c.creds.indexerPassword == "" {
		return "", &RequestError{Target: TargetIndexer, Kind: KindInvalid, Message: "the connection has no indexer user and password"}
	}
	var info struct {
		UserName string `json:"user_name"`
	}
	if _, err := c.indexerCall(ctx, http.MethodGet, "/_plugins/_security/authinfo", nil, nil, c.indexerAuth(), &info); err != nil {
		return "", err
	}
	return info.UserName, nil
}

func (c *v4) IndexerHealth(ctx context.Context) (IndexerHealth, error) {
	var h struct {
		ClusterName string `json:"cluster_name"`
		Status      string `json:"status"`
		Nodes       int    `json:"number_of_nodes"`
	}
	if _, err := c.indexerCall(ctx, http.MethodGet, "/_cluster/health", nil, nil, c.indexerAuth(), &h); err != nil {
		return IndexerHealth{}, err
	}
	out := IndexerHealth{Nodes: h.Nodes}
	if wazuhName.MatchString(h.ClusterName) {
		out.Cluster = h.ClusterName
	}
	switch h.Status {
	case "green", "yellow", "red":
		out.Status = h.Status
	}
	return out, nil
}

func (c *v4) FindEvent(ctx context.Context, nonce string, from, to time.Time) (EventHit, error) {
	terms := map[string]string{"data.integration": "neodesk"}
	if nonce != "" {
		terms = map[string]string{"data.neodesk.event.nonce": nonce}
	}
	body := map[string]any{
		"size": 1, "_source": []string{"agent.id", "location"}, "track_total_hits": false,
		"query": map[string]any{"bool": map[string]any{"filter": []any{
			map[string]any{"term": terms},
			map[string]any{"range": map[string]any{"timestamp": map[string]string{
				"gte": from.UTC().Format(time.RFC3339Nano), "lte": to.UTC().Format(time.RFC3339Nano),
			}}},
		}}},
	}
	var res struct {
		TimedOut *bool `json:"timed_out"`
		Shards   *struct {
			Failed int `json:"failed"`
		} `json:"_shards"`
		Hits *struct {
			Items []json.RawMessage `json:"hits"`
		} `json:"hits"`
	}
	q := url.Values{"ignore_unavailable": {"true"}}
	_, err := c.indexerCall(ctx, http.MethodPost, "/wazuh-alerts-*/_search", q, body, c.indexerAuth(), &res)
	if err != nil {
		var req *RequestError
		if ctx.Err() != nil && errors.As(err, &req) && req.Kind == KindUnreachable {
			return EventHit{}, ctx.Err()
		}
		return EventHit{}, err
	}
	if res.TimedOut == nil || *res.TimedOut || res.Shards == nil || res.Shards.Failed != 0 || res.Hits == nil || res.Hits.Items == nil {
		return EventHit{}, &RequestError{Target: TargetIndexer, Kind: KindPartial, Message: "the alert search did not complete on every shard"}
	}
	if len(res.Hits.Items) == 0 {
		return EventHit{}, nil
	}
	hit := EventHit{Found: true}
	var h struct {
		Source struct {
			Agent struct {
				ID json.RawMessage `json:"id"`
			} `json:"agent"`
			Location json.RawMessage `json:"location"`
		} `json:"_source"`
	}
	if json.Unmarshal(res.Hits.Items[0], &h) == nil {
		if id, ok := jsonText(h.Source.Agent.ID); ok && agentIDPattern.MatchString(id) {
			hit.AgentID = id
		}
		if loc, ok := jsonText(h.Source.Location); ok && len(loc) <= maxLocation {
			hit.Location = loc
		}
	}
	return hit, nil
}

// maxLocation bounds a location NeoDesk keeps: a path, "API" or an
// address.
const maxLocation = 512

// ReadIndex searches the pattern and its probe, a name of the pattern no
// index has. A plain indexer user can't read its own index permissions
// (OpenSearch shows it only its role names), so this is the proof there
// is: the indexer refuses the search with 403 unless the user may read
// every index that exists and that name too, which a grant of only some
// of today's indices doesn't cover.
func (c *v4) ReadIndex(ctx context.Context, p IndexPattern) (IndexAccess, error) {
	q := url.Values{}
	q.Set("size", "0")
	q.Set("ignore_unavailable", "true")
	q.Set("track_total_hits", "true")
	var res struct {
		TimedOut bool `json:"timed_out"`
		Shards   struct {
			Total  int `json:"total"`
			Failed int `json:"failed"`
		} `json:"_shards"`
		Hits struct {
			Total struct {
				Value int64 `json:"value"`
			} `json:"total"`
		} `json:"hits"`
	}
	// The patterns are this file's own: letters, dashes, dots and the star
	path := "/" + p.Pattern + "," + p.Probe + "/_search"
	status, err := c.indexerCall(ctx, http.MethodGet, path, q, nil, c.indexerAuth(), &res)
	if err != nil {
		if status == http.StatusForbidden {
			return IndexAccess{}, nil
		}
		return IndexAccess{}, err
	}
	return IndexAccess{Readable: true, Indices: res.Shards.Total > 0, Documents: res.Hits.Total.Value,
		Incomplete: res.TimedOut || res.Shards.Failed > 0}, nil
}

// ---- the setup

// adminSignIn is the step in which the setup signs in with the admin login.
const adminSignIn = "admin sign-in"

// ErrCollision is a setup that found an object of one of the
// connection's names that the connection did not make.
var ErrCollision = errors.New("an object of the connection's names exists in Wazuh and was not made by this connection")

// adminAPI is a client of the same API for an admin login, with a token
// of its own that nothing keeps.
func (c *v4) adminAPI(admin AdminLogin) *v4 {
	return &v4{api: c.api, creds: credentials{apiUser: admin.APIUser, apiPassword: admin.APIPassword, rev: "admin"},
		tokens: newTokenCache(c.tokens.now), admin: true}
}

func (c *v4) adminIndexer(admin AdminLogin) *v4 {
	return &v4{indexer: c.indexer, creds: credentials{indexerUser: admin.IndexerUser, indexerPassword: admin.IndexerPassword}, admin: true}
}

// named is an item of the security lists: policies, roles, users.
type named struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Policies []int  `json:"policies"`
	Roles    []int  `json:"roles"`
}

func (n named) label() string {
	if n.Username != "" {
		return n.Username
	}
	return n.Name
}

// listAll reads a whole security list, page by page.
func (c *v4) listAll(ctx context.Context, path string) (map[string]named, error) {
	out := map[string]named{}
	for offset := 0; ; {
		q := url.Values{}
		q.Set("limit", "500")
		q.Set("offset", strconv.Itoa(offset))
		env, err := c.call(ctx, http.MethodGet, path, q, nil, false)
		if err != nil {
			return nil, err
		}
		var d itemsData
		var items []named
		if json.Unmarshal(env.Data, &d) != nil || (len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil) {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "a list of the security settings can't be read"}
		}
		for _, it := range items {
			out[it.label()] = it
		}
		offset += len(items)
		if len(items) == 0 || offset >= d.Total {
			return out, nil
		}
	}
}

// createdID is the id of the item an answer created.
func createdID(env *envelope) (int, error) {
	var d itemsData
	var items []named
	if json.Unmarshal(env.Data, &d) != nil || json.Unmarshal(d.Affected, &items) != nil || len(items) != 1 {
		return 0, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the answer names no new item"}
	}
	return items[0].ID, nil
}

func ids(n []int) string {
	s := make([]string, len(n))
	for i, v := range n {
		s[i] = strconv.Itoa(v)
	}
	return strings.Join(s, ",")
}

// indexerExists reports whether an object of the indexer's security API
// is there.
func (c *v4) indexerExists(ctx context.Context, kind, name string) (bool, error) {
	status, err := c.indexerCall(ctx, http.MethodGet, "/_plugins/_security/api/"+kind+"/"+url.PathEscape(name), nil, nil, c.indexerAuth(), nil)
	if status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

func (c *v4) SetUp(ctx context.Context, admin AdminLogin, plan SetupPlan, record Recorder) ([]SetupStep, error) {
	roles := v4RolesFor(plan.Suffix, plan.Version, plan.Group)
	owned := plan.Owned
	var steps []SetupStep
	add := func(target, what, done string, err error) {
		st := SetupStep{Target: target, What: what, Done: done}
		if err != nil {
			st.Done, st.Error = "", err.Error()
		}
		steps = append(steps, st)
	}
	fail := func(target, what string, err error) ([]SetupStep, error) {
		add(target, what, "", err)
		return steps, err
	}
	save := func(user *SetupUser) error {
		if err := record(owned, user); err != nil {
			return fmt.Errorf("NeoDesk could not save what the setup did: %w", err)
		}
		return nil
	}

	// First every lookup, on both sides: nothing is written while an
	// object of our names belongs to someone else
	var api *v4
	var policies, roleList, users map[string]named
	if admin.APIUser != "" {
		api = c.adminAPI(admin)
		if err := api.Login(ctx); err != nil {
			return fail(TargetAPI, adminSignIn, err)
		}
		// The role depends on the version (manager:restart only from
		// 4.13): a setup before any test takes the one it reads. Nothing
		// is made on a version NeoDesk doesn't support (Wazuh 5)
		v, _, verr := api.apiVersion(ctx)
		if verr != nil {
			return fail(TargetAPI, "version", verr)
		}
		if why := chooseClient(v, c).Supported(v); why != "" {
			return fail(TargetAPI, "version", errors.New(why))
		}
		if plan.Version.IsZero() {
			plan.Version = v
			roles = v4RolesFor(plan.Suffix, v, plan.Group)
		}
		if err := api.knowsRole(ctx, roles.API); err != nil {
			return fail(TargetAPI, "role "+roles.API.Name, err)
		}
		var err error
		if policies, err = api.listAll(ctx, "/security/policies"); err != nil {
			return fail(TargetAPI, "policies", err)
		}
		if roleList, err = api.listAll(ctx, "/security/roles"); err != nil {
			return fail(TargetAPI, "roles", err)
		}
		if users, err = api.listAll(ctx, "/security/users"); err != nil {
			return fail(TargetAPI, "users", err)
		}
	}
	var idx *v4
	idxExists := map[string]bool{}
	if admin.IndexerUser != "" {
		idx = c.adminIndexer(admin)
		for _, kind := range []string{"roles", "internalusers", "rolesmapping"} {
			ok, err := idx.indexerExists(ctx, kind, roles.Indexer.Name)
			if err != nil {
				return fail(TargetIndexer, adminSignIn, err)
			}
			idxExists[kind] = ok
		}
	}
	collisions := false
	collide := func(target, what string) {
		collisions = true
		steps = append(steps, SetupStep{Target: target, What: what, Error: "exists in Wazuh and was not made by this connection"})
	}
	// mine says whether an object found in Wazuh is the connection's own:
	// recorded with the same id, or recorded as about to be made (a setup
	// that stopped before it could save the id), which is adopted
	mine := func(rec *OwnedObject, found named) bool {
		return rec != nil && rec.Name == found.label() && (rec.Pending || rec.ID == found.ID)
	}
	if api != nil {
		if owned.API == nil {
			owned.API = &OwnedAPI{}
		}
		for _, p := range roles.API.Policies {
			if found, ok := policies[p.Name]; ok {
				var rec *OwnedObject
				for i := range owned.API.Policies {
					if owned.API.Policies[i].Name == p.Name {
						rec = &owned.API.Policies[i]
					}
				}
				if !mine(rec, found) {
					collide(TargetAPI, "policy "+p.Name)
				}
			}
		}
		if found, ok := roleList[roles.API.Name]; ok && !mine(owned.API.Role, found) {
			collide(TargetAPI, "role "+roles.API.Name)
		}
		if found, ok := users[ObjectName(plan.Suffix, "")]; ok && !mine(owned.API.User, found) {
			collide(TargetAPI, "user "+ObjectName(plan.Suffix, ""))
		}
	}
	if idx != nil {
		if owned.Indexer == nil {
			owned.Indexer = &OwnedIndexer{}
		}
		name := roles.Indexer.Name
		ours := func(rec *OwnedObject) bool { return rec != nil && rec.Name == name }
		if idxExists["roles"] && !ours(owned.Indexer.Role) {
			collide(TargetIndexer, "role "+name)
		}
		if idxExists["rolesmapping"] && !ours(owned.Indexer.Mapping) {
			collide(TargetIndexer, "role mapping "+name)
		}
		if idxExists["internalusers"] && !ours(owned.Indexer.User) {
			collide(TargetIndexer, "user "+name)
		}
	}
	if collisions {
		return steps, ErrCollision
	}

	if api != nil {
		var policyIDs []int
		for _, p := range roles.API.Policies {
			what := "policy " + p.Name
			body := map[string]any{"actions": p.Actions, "resources": p.Resources, "effect": "allow"}
			if found, ok := policies[p.Name]; ok {
				if _, err := api.call(ctx, http.MethodPut, "/security/policies/"+strconv.Itoa(found.ID), nil, map[string]any{"policy": body}, false); err != nil {
					return fail(TargetAPI, what, err)
				}
				owned.API.Policies = append(dropObject(owned.API.Policies, p.Name), OwnedObject{Name: p.Name, ID: found.ID})
				add(TargetAPI, what, "updated", nil)
				if err := save(nil); err != nil {
					return fail(TargetAPI, what, err)
				}
				policyIDs = append(policyIDs, found.ID)
				continue
			}
			owned.API.Policies = append(dropObject(owned.API.Policies, p.Name), OwnedObject{Name: p.Name, Pending: true})
			if err := save(nil); err != nil {
				return fail(TargetAPI, what, err)
			}
			env, err := api.call(ctx, http.MethodPost, "/security/policies", nil, map[string]any{"name": p.Name, "policy": body}, false)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			id, err := createdID(env)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			owned.API.Policies = append(dropObject(owned.API.Policies, p.Name), OwnedObject{Name: p.Name, ID: id})
			add(TargetAPI, what, "created", nil)
			if err := save(nil); err != nil {
				return fail(TargetAPI, what, err)
			}
			policyIDs = append(policyIDs, id)
		}

		what := "role " + roles.API.Name
		role, ok := roleList[roles.API.Name]
		if ok {
			owned.API.Role = &OwnedObject{Name: role.Name, ID: role.ID}
			add(TargetAPI, what, "kept", nil)
			if err := save(nil); err != nil {
				return fail(TargetAPI, what, err)
			}
		} else {
			owned.API.Role = &OwnedObject{Name: roles.API.Name, Pending: true}
			if err := save(nil); err != nil {
				return fail(TargetAPI, what, err)
			}
			env, err := api.call(ctx, http.MethodPost, "/security/roles", nil, map[string]any{"name": roles.API.Name}, false)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			id, err := createdID(env)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			role = named{ID: id, Name: roles.API.Name}
			owned.API.Role = &OwnedObject{Name: role.Name, ID: id}
			add(TargetAPI, what, "created", nil)
			if err := save(nil); err != nil {
				return fail(TargetAPI, what, err)
			}
		}
		// The role holds exactly the connection's policies
		if link, unlink := diffIDs(role.Policies, policyIDs); len(link)+len(unlink) > 0 {
			rp := "/security/roles/" + strconv.Itoa(role.ID) + "/policies"
			if len(link) > 0 {
				if _, err := api.call(ctx, http.MethodPost, rp, url.Values{"policy_ids": {ids(link)}}, nil, false); err != nil {
					return fail(TargetAPI, "policies of "+what, err)
				}
				add(TargetAPI, "policies of "+what, "linked", nil)
			}
			if len(unlink) > 0 {
				if _, err := api.call(ctx, http.MethodDelete, rp, url.Values{"policy_ids": {ids(unlink)}}, nil, false); err != nil {
					return fail(TargetAPI, "other policies of "+what, err)
				}
				add(TargetAPI, "other policies of "+what, "unlinked", nil)
			}
		}

		userName := ObjectName(plan.Suffix, "")
		what = "user " + userName
		user, ok := users[userName]
		// The new password is saved as pending before Wazuh gets it, and
		// the user recorded as about to be made: a setup that stops right
		// after Wazuh's answer loses neither
		if !ok {
			owned.API.User = &OwnedObject{Name: userName, Pending: true}
		} else {
			owned.API.User = &OwnedObject{Name: userName, ID: user.ID}
		}
		if err := save(&SetupUser{Target: TargetAPI, Name: userName, Pending: true}); err != nil {
			return fail(TargetAPI, what, err)
		}
		if ok {
			if _, err := api.call(ctx, http.MethodPut, "/security/users/"+strconv.Itoa(user.ID), nil, map[string]any{"password": plan.APIPassword}, false); err != nil {
				return fail(TargetAPI, what, err)
			}
			add(TargetAPI, what, "updated", nil)
		} else {
			env, err := api.call(ctx, http.MethodPost, "/security/users", nil, map[string]any{"username": userName, "password": plan.APIPassword}, false)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			id, err := createdID(env)
			if err != nil {
				return fail(TargetAPI, what, err)
			}
			user = named{ID: id, Username: userName}
			owned.API.User = &OwnedObject{Name: userName, ID: id}
			add(TargetAPI, what, "created", nil)
		}
		if err := save(&SetupUser{Target: TargetAPI, Name: userName}); err != nil {
			return fail(TargetAPI, what, err)
		}
		// The user holds exactly the connection's role
		if link, unlink := diffIDs(user.Roles, []int{role.ID}); len(link)+len(unlink) > 0 {
			ur := "/security/users/" + strconv.Itoa(user.ID) + "/roles"
			if len(link) > 0 {
				if _, err := api.call(ctx, http.MethodPost, ur, url.Values{"role_ids": {ids(link)}}, nil, false); err != nil {
					return fail(TargetAPI, "role of "+what, err)
				}
				add(TargetAPI, "role of "+what, "linked", nil)
			}
			if len(unlink) > 0 {
				if _, err := api.call(ctx, http.MethodDelete, ur, url.Values{"role_ids": {ids(unlink)}}, nil, false); err != nil {
					return fail(TargetAPI, "other roles of "+what, err)
				}
				add(TargetAPI, "other roles of "+what, "unlinked", nil)
			}
		}
	}

	if idx != nil {
		name := roles.Indexer.Name
		put := func(what, path string, body any, slot **OwnedObject, user *SetupUser) error {
			*slot = &OwnedObject{Name: name, Pending: true}
			if user != nil {
				user.Pending = true
			}
			if err := save(user); err != nil {
				add(TargetIndexer, what, "", err)
				return err
			}
			var res struct {
				Status string `json:"status"`
			}
			if _, err := idx.indexerCall(ctx, http.MethodPut, "/_plugins/_security/api/"+path, nil, body, idx.indexerAuth(), &res); err != nil {
				add(TargetIndexer, what, "", err)
				return err
			}
			done := "updated"
			if strings.EqualFold(res.Status, "CREATED") {
				done = "created"
			}
			*slot = &OwnedObject{Name: name}
			if user != nil {
				user.Pending = false
			}
			if err := save(user); err != nil {
				add(TargetIndexer, what, "", err)
				return err
			}
			add(TargetIndexer, what, done, nil)
			return nil
		}
		patterns := make([]string, 0, len(roles.Indexer.Indices))
		for _, p := range roles.Indexer.Indices {
			patterns = append(patterns, p.Pattern)
		}
		if err := put("role "+name, "roles/"+url.PathEscape(name), map[string]any{
			"description":         "NeoDesk reads alerts and states",
			"cluster_permissions": roles.Indexer.Cluster,
			"index_permissions":   []map[string]any{{"index_patterns": patterns, "allowed_actions": roles.Indexer.Actions}},
		}, &owned.Indexer.Role, nil); err != nil {
			return steps, err
		}
		if err := put("user "+name, "internalusers/"+url.PathEscape(name), map[string]any{
			"password":      plan.IndexerPassword,
			"backend_roles": []string{},
			"description":   "NeoDesk reads alerts and states",
		}, &owned.Indexer.User, &SetupUser{Target: TargetIndexer, Name: name}); err != nil {
			return steps, err
		}
		if err := put("role mapping "+name, "rolesmapping/"+url.PathEscape(name), map[string]any{"users": []string{name}},
			&owned.Indexer.Mapping, nil); err != nil {
			return steps, err
		}
	}
	return steps, nil
}

func dropObject(list []OwnedObject, name string) []OwnedObject {
	out := list[:0:0]
	for _, o := range list {
		if o.Name != name {
			out = append(out, o)
		}
	}
	return out
}

// diffIDs is what to link and what to unlink so have becomes want.
func diffIDs(have, want []int) (link, unlink []int) {
	h := map[int]bool{}
	for _, v := range have {
		h[v] = true
	}
	w := map[int]bool{}
	for _, v := range want {
		w[v] = true
		if !h[v] {
			link = append(link, v)
		}
	}
	for _, v := range have {
		if !w[v] {
			unlink = append(unlink, v)
		}
	}
	sort.Ints(link)
	sort.Ints(unlink)
	return link, unlink
}

// knowsRole checks every permission of the role against the actions the
// server knows and the kinds of resource each takes: Wazuh stores a
// policy with an action it does not know without a word.
func (c *v4) knowsRole(ctx context.Context, role APIRole) error {
	env, err := c.call(ctx, http.MethodGet, "/security/actions", nil, nil, false)
	if err != nil {
		return err
	}
	var actions map[string]struct {
		Resources []string `json:"resources"`
	}
	if err := json.Unmarshal(env.Data, &actions); err != nil || len(actions) == 0 {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the list of actions can't be read"}
	}
	var unknown []string
	for _, p := range role.Permissions {
		a, ok := actions[p.Action]
		kind := p.Resource[:strings.LastIndexByte(p.Resource, ':')]
		if !ok || !containsString(a.Resources, kind) {
			unknown = append(unknown, p.String())
		}
	}
	if len(unknown) > 0 {
		return &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "this Wazuh does not know " + strings.Join(unknown, ", ")}
	}
	return nil
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Teardown removes what Owned names. On the API it checks that each id
// still carries the recorded name (an object someone renamed or replaced
// is left alone and reported) and finds an object recorded as about to be
// made by its name. On the indexer, where objects have no id, it removes
// the objects of the recorded names.
func (c *v4) Teardown(ctx context.Context, admin AdminLogin, owned Owned, record Recorder) ([]SetupStep, error) {
	var steps []SetupStep
	add := func(target, what, done string, err error) {
		st := SetupStep{Target: target, What: what, Done: done}
		if err != nil {
			st.Done, st.Error = "", err.Error()
		}
		steps = append(steps, st)
	}
	save := func() error {
		if err := record(owned, nil); err != nil {
			return fmt.Errorf("NeoDesk could not save what the removal did: %w", err)
		}
		return nil
	}
	if !owned.APIEmpty() && admin.APIUser != "" {
		api := c.adminAPI(admin)
		if err := api.Login(ctx); err != nil {
			add(TargetAPI, adminSignIn, "", err)
			return steps, err
		}
		type item struct {
			kind, list, param string
			obj               OwnedObject
			drop              func()
		}
		var items []item
		if u := owned.API.User; u != nil {
			items = append(items, item{"user", "/security/users", "user_ids", *u, func() { owned.API.User = nil }})
		}
		if r := owned.API.Role; r != nil {
			items = append(items, item{"role", "/security/roles", "role_ids", *r, func() { owned.API.Role = nil }})
		}
		for _, p := range owned.API.Policies {
			name := p.Name
			items = append(items, item{"policy", "/security/policies", "policy_ids", p, func() { owned.API.Policies = dropObject(owned.API.Policies, name) }})
		}
		lists := map[string]map[string]named{}
		for _, it := range items {
			what := it.kind + " " + it.obj.Name
			id := it.obj.ID
			if it.obj.Pending {
				// Recorded as about to be made: Wazuh may or may not have it
				if lists[it.list] == nil {
					all, err := api.listAll(ctx, it.list)
					if err != nil {
						add(TargetAPI, what, "", err)
						return steps, err
					}
					lists[it.list] = all
				}
				found, ok := lists[it.list][it.obj.Name]
				if !ok {
					it.drop()
					add(TargetAPI, what, "gone", nil)
					if err := save(); err != nil {
						return steps, err
					}
					continue
				}
				id = found.ID
			}
			q := url.Values{it.param: {strconv.Itoa(id)}}
			env, err := api.call(ctx, http.MethodGet, it.list, q, nil, false)
			var re *RequestError
			if errors.As(err, &re) && re.Kind == KindFailed && (re.Code == 5001 || re.Code == 4002 || re.Code == 4007) {
				it.drop()
				add(TargetAPI, what, "gone", nil)
				if err := save(); err != nil {
					return steps, err
				}
				continue
			}
			if err != nil {
				add(TargetAPI, what, "", err)
				return steps, err
			}
			var d itemsData
			var found []named
			if json.Unmarshal(env.Data, &d) != nil || json.Unmarshal(d.Affected, &found) != nil || len(found) != 1 || found[0].label() != it.obj.Name {
				add(TargetAPI, what, "", errors.New("the id now carries another name; left alone"))
				continue
			}
			if _, err := api.call(ctx, http.MethodDelete, it.list, q, nil, false); err != nil {
				add(TargetAPI, what, "", err)
				return steps, err
			}
			it.drop()
			add(TargetAPI, what, "removed", nil)
			if err := save(); err != nil {
				return steps, err
			}
		}
	}
	if !owned.IndexerEmpty() && admin.IndexerUser != "" {
		idx := c.adminIndexer(admin)
		for _, it := range []struct {
			kind, what string
			slot       **OwnedObject
		}{
			{"internalusers", "user", &owned.Indexer.User},
			{"rolesmapping", "role mapping", &owned.Indexer.Mapping},
			{"roles", "role", &owned.Indexer.Role},
		} {
			if *it.slot == nil {
				continue
			}
			name := (*it.slot).Name
			what := it.what + " " + name
			status, err := idx.indexerCall(ctx, http.MethodDelete, "/_plugins/_security/api/"+it.kind+"/"+url.PathEscape(name), nil, nil, idx.indexerAuth(), nil)
			switch {
			case status == http.StatusNotFound:
				add(TargetIndexer, what, "gone", nil)
			case err != nil:
				add(TargetIndexer, what, "", err)
				return steps, err
			default:
				add(TargetIndexer, what, "removed", nil)
			}
			*it.slot = nil
			if err := save(); err != nil {
				return steps, err
			}
		}
	}
	return steps, nil
}

// ---- content files, validation, reload, restart, logtest

// v4Files is where Wazuh 4.x keeps each kind of content file: the API's
// path and the manager's own folder for it (a file of the same name in
// ruleset/ is Wazuh's and never touched), and the error numbers that mean
// "no such file".
var v4Files = map[FileKind]struct {
	path, dir string
	missing   int
}{
	FileRules:    {"/rules/files/", "etc/rules", 1415},
	FileDecoders: {"/decoders/files/", "etc/decoders", 1503},
	FileLists:    {"/lists/files/", "", 1802},
}

// v4FileGone is the error number of a delete of a file that isn't there,
// v4FileExists of an upload without overwrite to a name that has a file.
const (
	v4FileGone   = 1906
	v4FileExists = 1905
)

// v4ReloadSince is the first version whose analysisd reloads its rules
// without a restart.
var v4ReloadSince = V(4, 13, 0)

func init() {
	for code, text := range map[int]string{
		1113: "Wazuh refused the file: it doesn't load.",
		1415: "The rule file does not exist.",
		1503: "The decoder file does not exist.",
		1802: "The list file does not exist.",
		1905: "The file exists already.",
		1906: "The file does not exist.",
		1908: "The configuration or the ruleset doesn't load.",
		1912: "The file is empty.",
		1914: "analysisd could not reload the ruleset.",
		1103: "A declared file can't be opened.",
		1112: "The list is empty.",
		1800: "The list is not in the format Wazuh reads (key:value lines, no comments).",
	} {
		v4Codes[code] = text
	}
}

// filePath is the API path of a content file. The names are the pack's
// own: letters, digits, dots, dashes and underscores.
func filePath(kind FileKind, name string) (string, url.Values, error) {
	f, ok := v4Files[kind]
	if !ok || !itemID.MatchString(name) {
		return "", nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Message: "NeoDesk can't name that file"}
	}
	q := url.Values{}
	if f.dir != "" {
		q.Set("relative_dirname", f.dir)
	}
	return f.path + url.PathEscape(name), q, nil
}

// failedWith reports whether err is Wazuh's error number code.
func failedWith(err error, code int) bool {
	var re *RequestError
	return errors.As(err, &re) && re.Kind == KindFailed && re.Code == code
}

func (c *v4) ReadFile(ctx context.Context, kind FileKind, name string) ([]byte, bool, error) {
	path, q, err := filePath(kind, name)
	if err != nil {
		return nil, false, err
	}
	q.Set("raw", "true")
	res, err := c.rawCall(ctx, http.MethodGet, path, q, nil)
	if err != nil {
		return nil, false, err
	}
	// The file comes as XML or text; an error comes as Wazuh's envelope
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		var env envelope
		var d itemsData
		if json.Unmarshal(res.Body, &env) != nil || json.Unmarshal(env.Data, &d) != nil {
			c.api.count(ResultFailed)
			return nil, false, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: res.Status, Message: "the answer is not the file"}
		}
		code := 0
		if f := d.failures(); len(f) > 0 {
			code = f[0].Code
		}
		if env.Error != 0 && code == v4Files[kind].missing {
			c.api.count(ResultOK)
			return nil, false, nil
		}
		c.api.count(ResultFailed)
		return nil, false, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: res.Status, Code: code, Message: codeText(TargetAPI, code, res.Status)}
	}
	c.api.count(ResultOK)
	return res.Body, true, nil
}

func (c *v4) PutFile(ctx context.Context, kind FileKind, name string, data []byte, overwrite bool) error {
	path, _, err := filePath(kind, name)
	if err != nil {
		return err
	}
	q := url.Values{}
	if overwrite {
		q.Set("overwrite", "true")
	}
	_, err = c.call(ctx, http.MethodPut, path, q, rawBody{contentType: "application/octet-stream", data: data}, false)
	return err
}

func (c *v4) DeleteFile(ctx context.Context, kind FileKind, name string) (bool, error) {
	path, _, err := filePath(kind, name)
	if err != nil {
		return false, err
	}
	_, err = c.call(ctx, http.MethodDelete, path, nil, nil, false)
	if failedWith(err, v4FileGone) {
		return false, nil
	}
	return err == nil, err
}

// validationItems reads the answers of validation and reload: the items that
// answered (their status and message) and the error numbers of those
// that failed. Names of nodes are not read.
func validationItems(env *envelope) (ok []struct{ Status, Msg string }, failed []int, err error) {
	var d itemsData
	if json.Unmarshal(env.Data, &d) != nil {
		return nil, nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the answer can't be read"}
	}
	var items []struct {
		Status string `json:"status"`
		Msg    string `json:"msg"`
	}
	if len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil {
		return nil, nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the answer can't be read"}
	}
	for _, it := range items {
		ok = append(ok, struct{ Status, Msg string }{it.Status, it.Msg})
	}
	for _, f := range d.Failed {
		failed = append(failed, f.Error.Code)
	}
	return ok, failed, nil
}

// Validate checks the manager's configuration. Only an answer that names
// the manager as OK and nothing failed is a pass.
func (c *v4) Validate(ctx context.Context) (*Validation, error) {
	path, q := "/manager/configuration/validation", url.Values(nil)
	if c.node != "" {
		path, q = "/cluster/configuration/validation", url.Values{"nodes_list": {c.node}}
	}
	// A failed validation comes as a failed item with "error" 1: an answer
	env, err := c.call(ctx, http.MethodGet, path, q, nil, true)
	var re *RequestError
	if err != nil && (env == nil || !errors.As(err, &re) || re.Kind != KindFailed) {
		return nil, err
	}
	ok, failed, perr := validationItems(env)
	if perr != nil {
		return nil, perr
	}
	v := &Validation{OK: len(failed) == 0 && len(ok) > 0, Codes: failed}
	if v.Codes == nil {
		v.Codes = []int{}
	}
	for _, it := range ok {
		v.OK = v.OK && strings.EqualFold(it.Status, "OK")
	}
	return v, nil
}

func (c *v4) CanReload(v Version) bool { return v.AtLeast(v4ReloadSince) }

// Reload has analysisd load the rules on disk. On a single manager the
// API waits for analysisd's answer and reports a failure as error 1914;
// an answer without the manager's item is no proof and counts as a
// failure.
func (c *v4) Reload(ctx context.Context) (*Reload, error) {
	env, err := c.call(ctx, http.MethodPut, "/manager/analysisd/reload", nil, nil, false)
	if err != nil {
		return nil, err
	}
	ok, failed, err := validationItems(env)
	if err != nil {
		return nil, err
	}
	if len(ok) != 1 || len(failed) > 0 {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the reload's answer doesn't confirm it"}
	}
	r := &Reload{Warnings: []Warning{}}
	for _, it := range ok {
		r.Warnings = append(r.Warnings, parseWarnings(it.Msg)...)
	}
	return r, nil
}

func (c *v4) Logtest(ctx context.Context, ev LogtestEvent) (*LogtestResult, error) {
	body := map[string]string{"event": ev.Event, "log_format": ev.Format, "location": ev.Location}
	if ev.Token != "" {
		body["token"] = ev.Token
	}
	env, err := c.call(ctx, http.MethodPut, "/logtest", nil, body, false)
	if err != nil {
		return nil, err
	}
	var d struct {
		Messages []string `json:"messages"`
		Token    string   `json:"token"`
		CodeMsg  int      `json:"codemsg"`
		Output   struct {
			Rule *struct {
				ID        json.RawMessage `json:"id"`
				Level     int             `json:"level"`
				Groups    []string        `json:"groups"`
				PCIDSS    []string        `json:"pci_dss"`
				GDPR      []string        `json:"gdpr"`
				HIPAA     []string        `json:"hipaa"`
				NIST80053 []string        `json:"nist_800_53"`
				TSC       []string        `json:"tsc"`
				MITRE     struct {
					ID []string `json:"id"`
				} `json:"mitre"`
			} `json:"rule"`
			Decoder struct {
				Name string `json:"name"`
			} `json:"decoder"`
		} `json:"output"`
	}
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the logtest answer can't be read"}
	}
	res := &LogtestResult{Errors: d.CodeMsg < 0, Warnings: []Warning{}}
	if itemID.MatchString(d.Token) {
		res.Token = d.Token
	}
	for _, m := range d.Messages {
		res.Warnings = append(res.Warnings, parseWarnings(m)...)
	}
	if wazuhName.MatchString(d.Output.Decoder.Name) {
		res.Decoder = d.Output.Decoder.Name
	}
	if r := d.Output.Rule; r != nil {
		// Wazuh writes the id as a string
		var raw string
		if json.Unmarshal(r.ID, &raw) != nil {
			raw = string(r.ID)
		}
		id, err := strconv.Atoi(raw)
		if err != nil {
			return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the logtest answer names no rule id"}
		}
		res.Rule = &LogtestRule{ID: id, Level: r.Level, Groups: names(r.Groups), PCIDSS: names(r.PCIDSS), GDPR: names(r.GDPR),
			HIPAA: names(r.HIPAA), NIST80053: names(r.NIST80053), TSC: names(r.TSC), MITRE: names(r.MITRE.ID)}
	}
	return res, nil
}

// names keeps the values that are names Wazuh allows, as an empty list
// rather than nil.
func names(in []string) []string {
	out := []string{}
	for _, s := range in {
		if wazuhName.MatchString(s) {
			out = append(out, s)
		} else {
			out = append(out, HiddenResource)
		}
	}
	return out
}

func (c *v4) CloseLogtest(ctx context.Context, token string) error {
	if !itemID.MatchString(token) {
		return nil
	}
	_, err := c.call(ctx, http.MethodDelete, "/logtest/sessions/"+url.PathEscape(token), nil, nil, false)
	return err
}

// DeclaredLists reads which CDB lists the <ruleset> section of the
// manager's ossec.conf declares. Only paths under etc/lists are kept,
// without the folder, by ListName.
func (c *v4) DeclaredLists(ctx context.Context) ([]string, error) {
	q := url.Values{"section": {"ruleset"}, "field": {"list"}}
	env, err := c.call(ctx, http.MethodGet, c.managerPath("configuration"), q, nil, false)
	if err != nil {
		return nil, err
	}
	var d itemsData
	var items []struct {
		Ruleset struct {
			List []string `json:"list"`
		} `json:"ruleset"`
	}
	if json.Unmarshal(env.Data, &d) != nil || (len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the ruleset section can't be read"}
	}
	out := []string{}
	for _, it := range items {
		for _, l := range it.Ruleset.List {
			if name, ok := strings.CutPrefix(l, "etc/lists/"); ok && itemID.MatchString(name) {
				out = append(out, ListName(name))
			}
		}
	}
	return out, nil
}

// AnalysisdStarted reads when analysisd started, as Wazuh writes it: a
// restart shows as a new value.
func (c *v4) AnalysisdStarted(ctx context.Context) (string, error) {
	env, err := c.call(ctx, http.MethodGet, c.managerPath("daemons/stats"), url.Values{"daemons_list": {"wazuh-analysisd"}}, nil, false)
	if err != nil {
		return "", err
	}
	var d itemsData
	var items []struct {
		Uptime string `json:"uptime"`
	}
	if json.Unmarshal(env.Data, &d) != nil || json.Unmarshal(d.Affected, &items) != nil || len(items) != 1 {
		return "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "analysisd's start can't be read"}
	}
	if _, err := time.Parse(time.RFC3339, items[0].Uptime); err != nil {
		return "", &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "analysisd's start can't be read"}
	}
	return items[0].Uptime, nil
}

// RuleParents reads the if_sid parents of rules, by rule id. A rule the
// user may not read, or that is not there, is left out.
func (c *v4) RuleParents(ctx context.Context, ruleIDs []int) (map[int][]int, error) {
	out := map[int][]int{}
	if len(ruleIDs) == 0 {
		return out, nil
	}
	env, err := c.call(ctx, http.MethodGet, "/rules", url.Values{"rule_ids": {ids(ruleIDs)}, "select": {"id,details"}, "limit": {"500"}}, nil, true)
	if err != nil {
		return nil, err
	}
	var d itemsData
	var items []struct {
		ID      int `json:"id"`
		Details struct {
			IfSid json.RawMessage `json:"if_sid"`
		} `json:"details"`
	}
	if json.Unmarshal(env.Data, &d) != nil || (len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the rules can't be read"}
	}
	for _, it := range items {
		var text string
		if json.Unmarshal(it.Details.IfSid, &text) != nil {
			text = string(it.Details.IfSid)
		}
		parents := []int{}
		for _, f := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '"' || r == '[' || r == ']' }) {
			if n, err := strconv.Atoi(f); err == nil {
				parents = append(parents, n)
			}
		}
		out[it.ID] = parents
	}
	return out, nil
}

// Wazuh's messages while it loads rules: "WARNING: (7617): Signature ID
// '117575' was not found and will be ignored in the 'if_sid' option of
// rule '100100'." Only the number in brackets and the numbers in quotes
// are read; the words are Wazuh's and stay out.
var (
	warningCode = regexp.MustCompile(`\((\d{4})\):`)
	quotedID    = regexp.MustCompile(`'(\d{1,9})'`)
)

// v4WarningText is NeoDesk's sentence for a warning, filled with its ids.
var v4WarningText = map[int]func(ids []int) string{
	7612: func(ids []int) string {
		if len(ids) < 1 {
			return ""
		}
		return fmt.Sprintf("Rule id %d is there twice: Wazuh keeps the first one.", ids[0])
	},
	7617: func(ids []int) string {
		if len(ids) < 2 {
			return ""
		}
		return fmt.Sprintf("Rule %d hangs on rule %d, which is not there: Wazuh drops it.", ids[1], ids[0])
	},
	1103: func([]int) string { return "A file the configuration declares, such as a list, is missing." },
	7616: func(ids []int) string {
		if len(ids) < 1 {
			return "A rule uses a list that is not loaded: Wazuh drops it."
		}
		return fmt.Sprintf("Rule %d uses a list that is not loaded: Wazuh drops it.", ids[0])
	},
	7619: func(ids []int) string {
		if len(ids) < 1 {
			return ""
		}
		return fmt.Sprintf("Rule %d has no parent rule left: Wazuh drops it.", ids[0])
	},
}

// parseWarnings reads the numbered warnings and errors of one message;
// "(7202)" and the other notes of a session that went well are left out.
func parseWarnings(msg string) []Warning {
	var out []Warning
	at := warningCode.FindAllStringSubmatchIndex(msg, -1)
	for i, m := range at {
		code, _ := strconv.Atoi(msg[m[2]:m[3]])
		end := len(msg)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		if code == 7202 || code == 7206 || code == 7003 {
			continue
		}
		w := Warning{Code: code, IDs: []int{}}
		for _, q := range quotedID.FindAllStringSubmatch(msg[m[1]:end], -1) {
			n, _ := strconv.Atoi(q[1])
			w.IDs = append(w.IDs, n)
		}
		if f := v4WarningText[code]; f != nil {
			w.Message = f(w.IDs)
		}
		if w.Message == "" {
			w.Message = fmt.Sprintf("Wazuh warning %d.", code)
		}
		out = append(out, w)
	}
	return out
}

// ---- alerts

// v4AlertIndex is where Wazuh 4.x keeps its alerts, one index a day.
const v4AlertIndex = "wazuh-alerts-*"

// v4AlertFields are the members of an alert the poller reads, by shape.
var v4AlertFields = map[AlertShape][]string{
	AlertFull: {"timestamp", "id", "manager.name", "agent.id", "agent.name", "rule.level", "rule.id", "rule.description",
		"rule.groups", "rule.mitre.id", "data", "location"},
	AlertLight: {"timestamp", "id", "manager.name", "agent.id", "agent.name", "rule.level", "rule.id", "rule.groups",
		"rule.mitre.id", "data.integration", "data.neodesk.server.instance"},
}

// maxSortText bounds the manager name and the alert id the poller keeps
// as its position: a longer one is no Wazuh name and stops the page.
const maxSortText = 256

// Alerts searches wazuh-alerts-* in the order timestamp, manager.name,
// id with search_after. The search counts no total, so a page costs the
// same with millions of alerts; an answer that timed out or missed a
// shard is an error, because what it left out would never be read.
func (c *v4) Alerts(ctx context.Context, q AlertQuery) (*AlertPage, error) {
	size := q.Size
	if size < 1 {
		size = 1
	}
	// The connection's own manager: a cluster's alerts carry cluster.name,
	// a single manager's manager.name (W73)
	own := map[string]any{"term": map[string]any{"manager.name": q.Manager}}
	switch {
	case q.Cluster != "":
		own = map[string]any{"term": map[string]any{"cluster.name": q.Cluster}}
	case q.Manager == "":
		return nil, &RequestError{Target: TargetIndexer, Kind: KindInvalid, Message: "the alerts of no manager were asked for"}
	}
	body := map[string]any{
		"size": size, "track_total_hits": false, "timeout": "20s",
		"sort": []any{
			map[string]any{"timestamp": map[string]any{"order": "asc"}},
			map[string]any{"manager.name": map[string]any{"order": "asc"}},
			map[string]any{"id": map[string]any{"order": "asc"}},
		},
		"query": map[string]any{"bool": map[string]any{"filter": []any{
			map[string]any{"range": map[string]any{"timestamp": map[string]any{
				"gte": q.From.UTC().Format("2006-01-02T15:04:05.000Z"), "lte": q.To.UTC().Format("2006-01-02T15:04:05.000Z"),
				"format": "strict_date_optional_time"}}},
			map[string]any{"range": map[string]any{"rule.level": map[string]any{"gte": q.MinLevel}}},
			map[string]any{"exists": map[string]any{"field": "manager.name"}},
			map[string]any{"exists": map[string]any{"field": "id"}},
			own,
		}}},
	}
	if fields, ok := v4AlertFields[q.Shape]; ok {
		body["_source"] = map[string]any{"includes": fields}
	} else {
		body["_source"] = false
	}
	if q.After != nil {
		body["search_after"] = []any{q.After.TimeMS, q.After.Manager, q.After.ID}
	}
	var res struct {
		TimedOut *bool `json:"timed_out"`
		Shards   *struct {
			Failed int `json:"failed"`
		} `json:"_shards"`
		Hits *struct {
			Items []struct {
				Index  string            `json:"_index"`
				ID     string            `json:"_id"`
				Sort   []json.RawMessage `json:"sort"`
				Source json.RawMessage   `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	query := url.Values{"ignore_unavailable": {"true"}, "allow_no_indices": {"true"}}
	if _, err := c.indexerCall(ctx, http.MethodPost, "/"+v4AlertIndex+"/_search", query, body, c.indexerAuth(), &res); err != nil {
		var req *RequestError
		if ctx.Err() != nil && errors.As(err, &req) && req.Kind == KindUnreachable {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if res.TimedOut == nil || *res.TimedOut || res.Shards == nil || res.Shards.Failed != 0 || res.Hits == nil || res.Hits.Items == nil {
		return nil, &RequestError{Target: TargetIndexer, Kind: KindPartial, Message: "the alert search did not complete on every shard"}
	}
	// More hits than asked for: the rest is the next page's
	items := res.Hits.Items
	if len(items) > size {
		items = items[:size]
	}
	page := &AlertPage{Alerts: make([]AlertDoc, 0, len(items))}
	for _, h := range items {
		pos, ok := v4SortPos(h.Sort)
		if !ok {
			// A hit whose place in the order can't be read: the reader
			// skips it and counts it
			page.Alerts = append(page.Alerts, AlertDoc{BadSort: true})
			continue
		}
		doc := AlertDoc{Pos: pos}
		if len(h.Index) <= 255 && v4IndexName.MatchString(h.Index) {
			doc.Index = h.Index
		}
		if len(h.ID) <= 128 && v4DocID.MatchString(h.ID) {
			doc.DocID = h.ID
		}
		if len(h.Source) > 0 && q.Shape != AlertKeyOnly {
			var src struct {
				Timestamp json.RawMessage `json:"timestamp"`
				Agent     struct {
					ID   json.RawMessage `json:"id"`
					Name json.RawMessage `json:"name"`
				} `json:"agent"`
				Rule struct {
					Level       json.RawMessage `json:"level"`
					ID          json.RawMessage `json:"id"`
					Description json.RawMessage `json:"description"`
					Groups      json.RawMessage `json:"groups"`
					MITRE       struct {
						ID json.RawMessage `json:"id"`
					} `json:"mitre"`
				} `json:"rule"`
				Data     json.RawMessage `json:"data"`
				Location json.RawMessage `json:"location"`
			}
			// A member of another type than the shapes above (an agent
			// that is a text, say) leaves the alert as unread as the rest
			// of its members: the poller counts it and keeps the place
			if err := json.Unmarshal(h.Source, &src); err == nil {
				doc.Time, doc.AgentID, doc.AgentName = src.Timestamp, src.Agent.ID, src.Agent.Name
				doc.Level, doc.RuleID, doc.Description = src.Rule.Level, src.Rule.ID, src.Rule.Description
				doc.Groups, doc.MITRE, doc.Data = src.Rule.Groups, src.Rule.MITRE.ID, src.Data
				doc.Integration, doc.Instance, doc.Origin = v4LoopMarks(src.Data)
				doc.Location = src.Location
				if q.Shape == AlertLight {
					doc.Data = nil
				}
			}
		}
		page.Alerts = append(page.Alerts, doc)
	}
	return page, nil
}

var (
	v4IndexName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	v4DocID     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// v4SortPos reads the sort values of a hit: a whole number of
// milliseconds, then two texts without control bytes.
func v4SortPos(sort []json.RawMessage) (AlertPos, bool) {
	if len(sort) != 3 {
		return AlertPos{}, false
	}
	// A number, not a text that reads as one
	if len(sort[0]) == 0 || (sort[0][0] < '0' || sort[0][0] > '9') {
		return AlertPos{}, false
	}
	var ms json.Number
	dec := json.NewDecoder(strings.NewReader(string(sort[0])))
	dec.UseNumber()
	if err := dec.Decode(&ms); err != nil {
		return AlertPos{}, false
	}
	n, err := ms.Int64()
	if err != nil || n < 0 || n > 1<<53 {
		return AlertPos{}, false
	}
	var manager, id string
	if json.Unmarshal(sort[1], &manager) != nil || json.Unmarshal(sort[2], &id) != nil {
		return AlertPos{}, false
	}
	for _, s := range []string{manager, id} {
		if s == "" || len(s) > maxSortText || strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == utf8.RuneError }) >= 0 {
			return AlertPos{}, false
		}
	}
	return AlertPos{TimeMS: n, Manager: manager, ID: id}, true
}

// v4LoopMarks reads data.integration, data.neodesk.server.instance and
// data.neodesk.event.origin of an alert: what NeoDesk's own events carry.
func v4LoopMarks(data json.RawMessage) (integration, instance, origin json.RawMessage) {
	var d struct {
		Integration json.RawMessage `json:"integration"`
		NeoDesk     struct {
			Server struct {
				Instance json.RawMessage `json:"instance"`
			} `json:"server"`
			Event struct {
				Origin json.RawMessage `json:"origin"`
			} `json:"event"`
		} `json:"neodesk"`
	}
	if len(data) == 0 || json.Unmarshal(data, &d) != nil {
		return nil, nil, nil
	}
	return d.Integration, d.NeoDesk.Server.Instance, d.NeoDesk.Event.Origin
}
