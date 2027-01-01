package wazuh

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// Options configure a Service.
type Options struct {
	DB *store.DB
	// Box seals the passwords; nil: none can be stored.
	Box *integrations.Box
	// Guard is the integrations' address guard, read at every use (tests
	// replace it); nil is integrations.DefaultGuard.
	Guard func() *integrations.Guard
	// Audit writes an entry the server makes on its own (a connection
	// deleted with its organization); nil writes none.
	Audit func(ctx context.Context, action, details string)
	// AuditAs writes the entry of a content pack run as the person who
	// started it; nil writes none and the run says so.
	AuditAs func(ctx context.Context, who RunActor, action, details string) error
	// AuditHas reports whether the audit log has an entry whose details
	// hold mark: a content pack run's entry is written once per run id.
	AuditHas func(ctx context.Context, mark string) (bool, error)
	// Lease reports whether this instance runs the organization job; nil
	// always does.
	Lease   func() bool
	Now     func() time.Time
	DataDir string
	// FileGroup is the numeric Unix group of the Wazuh agent, as set
	// by WAZUH_FILE_GID. Empty uses the process's group.
	FileGroup string
	FileLease func() bool
	// SyncLease reports whether this instance runs the syncs (lease
	// wazuh-sync); nil always does.
	SyncLease func() bool
	// RolloutLease reports whether this instance runs the rollouts (lease
	// wazuh-rollout); nil always does.
	RolloutLease func() bool
	// Fields keeps the device fields a connection keeps (fields.go); nil:
	// connections keep none.
	Fields *devicefields.Service
	// ClientServers are this installation's servers as clients get them,
	// for the NeoDesk client's policy (sca_policy.go); nil: none known.
	ClientServers func(ctx context.Context) ClientServers
}

// Service keeps the connections and makes their clients.
type Service struct {
	// server acts on correlation alerts about this installation (SetServerResponder)
	server  serverHook
	o       Options
	metrics *metrics
	tokens  *tokenCache

	mu      sync.Mutex
	buckets map[string]*bucket
	// levels are the dashboard's recent counts by level (AlertLevels)
	levels    levelsCache
	coverages coverageCache
	file      eventFile
	// The content pack by base, and how it is built (SetPackSource)
	packs      map[int]*pack.Pack
	packSource func(base int) (*pack.Pack, error)
	// runs are the installer's runs in work, for tests and a clean stop
	runs sync.WaitGroup
	// timing are the installer's clocks (packTiming)
	timing packTiming
	// syncWait is how long a pack run waits for a cluster's workers to have
	// the files; tests lower it
	syncWait time.Duration
	// liveRead is how long the live pack status waits for each file
	liveRead time.Duration
	// In tests: crashAt stops a run at that point as NeoDesk's end would
	// (nothing more written, the lease left to run out); failTerminal
	// fails that many terminal writes; loseTerminalAnswer makes that many
	// go through and report an error; beforeMutation runs before each
	// change of the manager; renewFails makes renewals of the lease fail
	// while it answers true; pausedFor is how much longer ago than the
	// clock says a run's lease was confirmed, as after a pause.
	crashAt            string
	failTerminal       int
	loseTerminalAnswer int
	beforeMutation     func()
	renewFails         func() bool
	pausedFor          func() time.Duration
	// labelWaits are the agents that didn't answer for their labels, by
	// connection and agent
	labelWaits map[string]labelWait
	// unanswered are the fingerprints of the keys NeoDesk asked Wazuh to
	// register an agent with, without an answer that it did or didn't, by
	// connection and agent name (late_registration.go)
	unanswered map[string][]string
	// setupPause is how long a setup waits before it starts over; tests
	// shorten it
	setupPause time.Duration
	// beforeSettingsWrite runs in Update between reading the row and
	// writing it (tests)
	beforeSettingsWrite func()
	// clientFor makes a connection's client for the syncs; tests replace
	// it.
	clientFor func(c *Connection) (Client, error)
	// beforeRelinkWrite, when set, runs after the relink read the agents and
	// before it writes: tests make a person act there.
	beforeRelinkWrite func()
	// afterAgentList, when set, runs after a sync read the agent list and
	// before it writes anything: tests change the connection there.
	afterAgentList func()
	// beforeFieldsWrite, when set, runs before the kept fields are written:
	// tests switch the sync off or release the fields there.
	beforeFieldsWrite func()
	stateCache        stateListCache
	// arProtected names the API server's protected addresses of a device
	// (SetARProtected)
	arProtected atomic.Pointer[func(deviceID string) map[string]string]
	// raiser decides on imported alerts (SetAlertRaiser)
	raiser AlertRaiser
	// readBackWait replaces the wait between reads of a new registration
	// (tests)
	readBackWait func(time.Duration)
	// beforeAgentInsert runs in storeAgentRow just before its insert:
	// tests store the row there as a sync would
	beforeAgentInsert func(ctx context.Context, q store.Querier, a *AgentRow)
	// servers are this installation's servers as last read (sca_policy.go)
	servers serversCache
	// packages are the agent packages read of each version
	// (agent_packages.go); fetchPackageFile replaces the download of
	// Wazuh's files in tests, packageSize the read of a package's size.
	packages         packageCache
	fetchPackageFile func(ctx context.Context, url string, max int64) ([]byte, error)
	packageSize      func(ctx context.Context, url string) (int64, error)
	// fleet queues the wazuh_agent tasks (SetAgentFleet); nil: none
	fleet AgentFleet
	// syncAfterAnswer replaces the sync a device's answer starts, and
	// removeAfterEnd the removals an ended job starts (tests)
	syncAfterAnswer func(connID string)
	removeAfterEnd  func(connID string)
	// public is the console's address (SetPublicURL), rolloutNotice
	// raises the alert of a stopped rollout (SetRolloutNotice), and
	// beforeRolloutRun runs once a run holds its rollout (tests)
	public           func() string
	rolloutNotice    func(ctx context.Context, n RolloutNotice) error
	beforeRolloutRun func()
}

// New makes the service. Call Ensure on the database first.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Guard == nil {
		o.Guard = func() *integrations.Guard { return integrations.DefaultGuard }
	}
	s := &Service{o: o, metrics: newMetrics(), buckets: map[string]*bucket{}, packs: map[int]*pack.Pack{}, timing: defaultPackTiming, syncWait: syncWait, liveRead: liveRead}
	s.file.group, s.file.groupErr = parseFileGroup(o.FileGroup)
	s.tokens = newTokenCache(o.Now)
	s.metrics.waiting = s.waiting
	s.metrics.installed = s.installedPacks
	s.metrics.shipped = func() int {
		if p, err := s.packOf(pack.DefaultBase); err == nil {
			return p.Version
		}
		return 0
	}
	s.clientFor = s.Client
	s.metrics.gauges = s.agentGauges
	return s
}

// Collector is the service's metrics.
func (s *Service) Collector() *Collector { return &Collector{m: s.metrics, service: s} }

// installedPacks reads the installed packs for the metrics; nothing when
// the connections can't be read.
func (s *Service) installedPacks() []installedPack {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	all, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil
	}
	var out []installedPack
	for _, c := range all {
		if in := c.Pack.Installed; in != nil {
			out = append(out, installedPack{connection: c.ID, version: in.Version, base: in.Base})
		}
	}
	return out
}

func (s *Service) waiting() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.buckets))
	for id, b := range s.buckets {
		out[id] = b.Waiting()
	}
	return out
}

// bucketOf is the connection's bucket, at its budget.
func (s *Service) bucketOf(c *Connection) *bucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.buckets[c.ID]
	if b == nil {
		b = newBucket(c.Budget, s.o.Now)
		s.buckets[c.ID] = b
	} else {
		b.setRate(c.Budget)
	}
	return b
}

func (s *Service) forget(id string) {
	s.stateCache.invalidate(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.buckets, id)
	maps.DeleteFunc(s.labelWaits, func(key string, _ labelWait) bool { return strings.HasPrefix(key, id+"/") })
	maps.DeleteFunc(s.unanswered, func(key string, _ []string) bool { return strings.HasPrefix(key, id+"/") })
}

const sealKind = "wazuh"

func (s *Service) open(c *Connection, field, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if s.o.Box == nil {
		return "", integrations.ErrNoKey
	}
	return s.o.Box.Open(sealKind, c.ID, field, sealed)
}

func (s *Service) seal(c *Connection, field, value string) (string, error) {
	if s.o.Box == nil {
		return "", integrations.ErrNoKey
	}
	return s.o.Box.Seal(sealKind, c.ID, field, value)
}

// Client is the connection's client, signed in with its users. Its API
// token is kept between calls, by address, user and password. The version
// the last test found picks it (choose.go).
func (s *Service) Client(c *Connection) (Client, error) {
	base, err := s.client(c, s.tokens)
	if err != nil {
		return nil, err
	}
	return chooseClient(storedVersion(c), base), nil
}

// Roles is what NeoDesk's users need on Wazuh, from the client of the
// newest version NeoDesk knows: the setup makes it, the test checks it.
func (s *Service) Roles() Roles { return newestClient().Roles(v4ReloadSince, "") }

// RolesFor is the role a connection's users need: an organization's
// connection's narrowed to its agent group, unless it reads a whole
// manager of its own.
func (s *Service) RolesFor(c *Connection) Roles {
	v, ok := ParseVersion(c.Version)
	if !ok {
		v = v4ReloadSince
	}
	return newestClient().Roles(v, RoleGroup(c))
}

// OneGroup reports whether a connection reads one agent group of a
// manager others may share: an organization's connection that doesn't
// read a whole manager of its own.
func OneGroup(c *Connection) bool {
	return c.Scope == ScopeOrganization && !c.WholeManager
}

// groupMissing reports whether a one-group connection names no group. It
// may read nothing then: a list without a group is every organization's.
func groupMissing(c *Connection) bool { return OneGroup(c) && c.AgentGroup == "" }

// groupRefusal asks for the group of a connection that names none
// (groupMissing).
func groupRefusal(c *Connection) error {
	group := OrgGroupName(c.OrgID)
	return invalidKey("agent_group", "wazuh_agent_group_required", fmt.Sprintf(refusalNoGroup, group), group)
}

// showsNothing reports whether nothing stored of a connection's agents may
// be shown or read again: its organization is gone, or it names no group,
// so its agents may be any organization's. They stay stored until the
// group is named (forgetAgents).
func (s *Service) showsNothing(ctx context.Context, c *Connection) bool {
	return groupMissing(c) || s.orgMissing(ctx, c)
}

// RoleGroup is the agent group a connection's role is narrowed to: an
// organization's connection's group, "" for a connection of the server.
func RoleGroup(c *Connection) string {
	if c.Scope == ScopeOrganization && !c.WholeManager {
		return c.AgentGroup
	}
	return ""
}

// privateClient signs in afresh and keeps its token to itself: the test
// sees the role as it is now, and the setup's admin login is never mixed
// with the connection's.
func (s *Service) privateClient(c *Connection) (*v4, error) {
	return s.client(c, newTokenCache(s.o.Now))
}

// storedClient is the client of a connection as it is stored, also when
// its organization is gone: the recovery job puts back the files a run of
// the content pack left, whatever happened to the organization.
func (s *Service) storedClient(c *Connection) (*v4, error) {
	return s.clientOf(c, newTokenCache(s.o.Now))
}

func (s *Service) client(c *Connection, tokens *tokenCache) (*v4, error) {
	if err := orgGone(context.Background(), s.o.DB, c); err != nil {
		return nil, err
	}
	return s.clientOf(c, tokens)
}

func (s *Service) clientOf(c *Connection, tokens *tokenCache) (*v4, error) {
	apiPassword, err := s.open(c, "api_password", c.APIPasswordSealed)
	if err != nil {
		return nil, err
	}
	indexerPassword, err := s.open(c, "indexer_password", c.IndexerPasswordSealed)
	if err != nil {
		return nil, err
	}
	roots, err := CertPool(c.CACerts)
	if err != nil {
		return nil, invalid("ca_certs", "The CA certificates are not valid: "+err.Error()+".")
	}
	guard := s.o.Guard()
	b := s.bucketOf(c)
	api, err := newEndpoint(TargetAPI, c.ID, c.APIURL, guard, roots, b, s.metrics)
	if err != nil {
		return nil, invalid("api_url", err.Error())
	}
	cl := newV4(api, tokens, credentials{
		apiUser: c.APIUser, apiPassword: apiPassword, indexerUser: c.IndexerUser, indexerPassword: indexerPassword,
		rev: credentialRev(c.APIPasswordSealed, c.IndexerPasswordSealed),
	})
	if c.IndexerURL != "" {
		if cl.indexer, err = newEndpoint(TargetIndexer, c.ID, c.IndexerURL, guard, roots, b, s.metrics); err != nil {
			return nil, invalid("indexer_url", err.Error())
		}
	}
	return cl, nil
}

// InvalidError is a refused setting of a connection.
type InvalidError struct {
	Field   string
	Message string
	// Key, when set, is the api_errors string the routes answer instead of
	// Message, in the request's language, with Group as its {group}
	Key, Group string
}

func (e *InvalidError) Error() string { return e.Message }

func invalid(field, msg string) error { return &InvalidError{Field: field, Message: msg} }

// invalidKey is invalid with the api_errors string the routes answer.
func invalidKey(field, key, msg, group string) error {
	return &InvalidError{Field: field, Message: msg, Key: key, Group: group}
}

// IsInvalid reports whether err is a refused setting.
func IsInvalid(err error) (*InvalidError, bool) {
	var e *InvalidError
	ok := errors.As(err, &e)
	return e, ok
}

// ErrPackInWork is a deletion or a change of the address refused while a
// run of the content pack works on the connection, or one that stopped
// half way has not put the files of before back yet.
var ErrPackInWork = errors.New("wazuh: a run of the content pack works on this connection or waits to put files back")

// ErrBusy is a change refused because a setup or a removal is working on
// the connection.
var ErrBusy = errors.New("wazuh: a setup is working on the connection")

// Input is what a connection is made or changed from; a nil member stays
// as it is (on create: its default).
type Input struct {
	// Scope and OrgID are set when the connection is made; a change
	// later is refused.
	Scope   *string `json:"scope"`
	OrgID   *string `json:"org_id"`
	Name    *string `json:"name"`
	Enabled *bool   `json:"enabled"`

	APIURL  *string `json:"api_url"`
	APIUser *string `json:"api_user"`
	// APIPassword: the mask (integrations.Mask) keeps the stored one.
	APIPassword *string `json:"api_password"`

	IndexerURL      *string `json:"indexer_url"`
	IndexerUser     *string `json:"indexer_user"`
	IndexerPassword *string `json:"indexer_password"`

	CACerts      *string `json:"ca_certs"`
	DashboardURL *string `json:"dashboard_url"`
	MinLevel     *int    `json:"min_level"`
	Budget       *int    `json:"request_budget_count"`
	// PackBase is the rule id the content pack starts at on this Wazuh.
	PackBase *int `json:"pack_base_rule_id"`
	// AgentGroup is the Wazuh group whose agents the sync reads; "" all.
	AgentGroup *string `json:"agent_group"`
	// AuditFile has the devices whose agent NeoDesk registered through the
	// connection write the device audit file.
	AuditFile *bool `json:"audit_file"`
	// SCAPolicy has the agent job place NeoDesk's configuration-check
	// policy for the NeoDesk client; ClientMinVersion is the version its
	// check asks for (X.Y.Z, "" for none).
	SCAPolicy        *bool   `json:"sca_policy"`
	ClientMinVersion *string `json:"client_min_version"`
	// WholeManager: this Wazuh serves only the connection's organization
	// (Connection.WholeManager).
	WholeManager *bool `json:"whole_manager"`
	Sync         *struct {
		Agents          *bool `json:"agents"`
		Alerts          *bool `json:"alerts"`
		Vulnerabilities *bool `json:"vulnerabilities"`
		SCA             *bool `json:"sca"`
		Inventory       *bool `json:"inventory"`
	} `json:"sync"`
}

// View is a connection as the routes answer it: the passwords masked.
type View struct {
	ID              string `json:"id"`
	Scope           string `json:"scope"`
	OrgID           string `json:"org_id"`
	Name            string `json:"name"`
	Enabled         bool   `json:"enabled"`
	APIURL          string `json:"api_url"`
	APIUser         string `json:"api_user"`
	APIPassword     string `json:"api_password"`
	IndexerURL      string `json:"indexer_url"`
	IndexerUser     string `json:"indexer_user"`
	IndexerPassword string `json:"indexer_password"`
	CACerts         string `json:"ca_certs"`
	DashboardURL    string `json:"dashboard_url"`
	MinLevel        int    `json:"min_level"`
	AgentGroup      string `json:"agent_group"`
	AuditFile       bool   `json:"audit_file"`
	WholeManager    bool   `json:"whole_manager"`
	SCAPolicy       bool   `json:"sca_policy"`
	// ClientMinVersion is the client version the policy asks for, "" none;
	// SCAPolicyWarnings name the policy's checks left out because a value
	// of this installation doesn't fit their pattern
	ClientMinVersion  string       `json:"client_min_version"`
	SCAPolicyWarnings []string     `json:"sca_policy_warnings"`
	Sync              SyncSwitches `json:"sync"`
	Budget            int          `json:"request_budget_count"`
	PackBase          int          `json:"pack_base_rule_id"`
	// Version and ClusterName are what the last test found; "" before.
	Version     string `json:"version"`
	ClusterName string `json:"cluster_name"`
	// DetectedAt and LastTestAt are null before the first test.
	DetectedAt httpx.MilliTime `json:"detected_at"`
	LastTestAt httpx.MilliTime `json:"last_test_at"`
	// LastTestOK is true when no stage of the last test failed.
	LastTestOK bool `json:"last_test_ok"`
	// SetupObjects are the objects the setup made in Wazuh.
	SetupObjects Owned `json:"setup_objects"`
	// SetupRunning is true while a setup or a removal works on it.
	SetupRunning bool `json:"setup_running"`
	// Orphaned is true when the connection's organization no longer
	// exists: the connection refuses every use.
	Orphaned  bool            `json:"orphaned"`
	CreatedBy string          `json:"created_by"`
	CreatedAt httpx.MilliTime `json:"created_at"`
	UpdatedAt httpx.MilliTime `json:"updated_at"`
}

// ViewOf is the connection as it is answered.
func (s *Service) ViewOf(ctx context.Context, c *Connection) View {
	return View{
		ID: c.ID, Scope: c.Scope, OrgID: c.OrgID, Name: c.Name, Enabled: c.Enabled, APIURL: c.APIURL, APIUser: c.APIUser,
		APIPassword: integrations.Masked(c.APIPasswordSealed), IndexerURL: c.IndexerURL, IndexerUser: c.IndexerUser,
		IndexerPassword: integrations.Masked(c.IndexerPasswordSealed), CACerts: c.CACerts, DashboardURL: c.DashboardURL,
		MinLevel: c.MinLevel, AgentGroup: c.AgentGroup, AuditFile: c.AuditFile, WholeManager: c.WholeManager, SCAPolicy: c.SCAPolicy, ClientMinVersion: c.ClientMinVersion,
		SCAPolicyWarnings: s.policyWarnings(ctx, c), Sync: c.Sync, Budget: c.Budget, PackBase: c.PackBase, Version: c.Version, ClusterName: c.ClusterName,
		DetectedAt: httpx.MilliTime(c.DetectedMS), LastTestAt: httpx.MilliTime(c.LastTestMS), LastTestOK: c.LastTestOK,
		SetupObjects: c.Owned, SetupRunning: c.ClaimToken != "" && c.ClaimUntilMS > s.o.Now().UnixMilli(),
		Orphaned:  s.orgMissing(ctx, c),
		CreatedBy: c.CreatedBy, CreatedAt: httpx.MilliTime(c.CreatedMS), UpdatedAt: httpx.MilliTime(c.UpdatedMS),
	}
}

// userName is what Wazuh's API and indexer take as a user name.
var userName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// apply puts the input on the connection and checks the result. It
// reports the changed fields by name, a password as its field's name,
// never its value. creating is false for a change: scope and
// organization are then refused.
func (s *Service) apply(ctx context.Context, c *Connection, in Input, creating bool) ([]string, error) {
	var changed []string
	oldAPIURL, oldIndexerURL := c.APIURL, c.IndexerURL
	text := func(field string, dst *string, src *string, max int) error {
		if src == nil {
			return nil
		}
		v := strings.TrimSpace(*src)
		if strings.ContainsAny(v, "\r\n\x00") || len([]rune(v)) > max {
			return invalid(field, "The "+field+" is not valid.")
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
	address := func(field string, dst *string, src *string, required bool) error {
		if err := text(field, dst, src, 500); err != nil {
			return err
		}
		if *dst == "" {
			if required {
				return invalid(field, "The "+field+" is required.")
			}
			return nil
		}
		u, err := s.o.Guard().CheckURL(*dst)
		if err != nil {
			return invalid(field, err.Error())
		}
		if field != "dashboard_url" && u.Scheme != "https" {
			return invalid(field, "Wazuh's API and indexer are reached over https:// only: the passwords would go over the network in plain text.")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return invalid(field, "The address has no query and no fragment.")
		}
		*dst = strings.TrimSuffix(u.String(), "/")
		return nil
	}
	secret := func(field string, dst *string, src *string) error {
		if src == nil || integrations.Keep(*src) {
			return nil
		}
		if *src == "" {
			if *dst != "" {
				*dst = ""
				changed = append(changed, field)
			}
			return nil
		}
		if len(*src) > 1000 || strings.ContainsAny(*src, "\r\n\x00") {
			return invalid(field, "The "+field+" is not valid.")
		}
		sealed, err := s.seal(c, field, *src)
		if err != nil {
			return err
		}
		*dst = sealed
		changed = append(changed, field)
		return nil
	}

	if err := text("name", &c.Name, in.Name, 100); err != nil {
		return nil, err
	}
	if c.Name == "" {
		return nil, invalid("name", "The name is required.")
	}
	if !creating {
		if (in.Scope != nil && *in.Scope != c.Scope) || (in.OrgID != nil && strings.TrimSpace(*in.OrgID) != c.OrgID) {
			return nil, invalid("scope", "The scope and the organization of a connection can't change: make a new connection.")
		}
	} else {
		if in.Scope != nil {
			if *in.Scope != ScopeServer && *in.Scope != ScopeOrganization {
				return nil, invalid("scope", "The scope is server or organization.")
			}
			c.Scope = *in.Scope
		}
		if err := text("org_id", &c.OrgID, in.OrgID, 100); err != nil {
			return nil, err
		}
		switch c.Scope {
		case ScopeServer:
			if c.OrgID != "" {
				return nil, invalid("org_id", "A connection of the server has no organization.")
			}
		case ScopeOrganization:
			var one int
			if c.OrgID == "" || s.o.DB.QueryRow(ctx, `SELECT 1 FROM organizations WHERE id = ?`, c.OrgID).Scan(&one) != nil {
				return nil, invalid("org_id", "Pick an organization that exists.")
			}
		}
	}
	flag("enabled", &c.Enabled, in.Enabled)
	if err := address("api_url", &c.APIURL, in.APIURL, true); err != nil {
		return nil, err
	}
	if err := address("indexer_url", &c.IndexerURL, in.IndexerURL, false); err != nil {
		return nil, err
	}
	if err := address("dashboard_url", &c.DashboardURL, in.DashboardURL, false); err != nil {
		return nil, err
	}
	for _, u := range []struct {
		field string
		dst   *string
		src   *string
	}{{"api_user", &c.APIUser, in.APIUser}, {"indexer_user", &c.IndexerUser, in.IndexerUser}} {
		if err := text(u.field, u.dst, u.src, 64); err != nil {
			return nil, err
		}
		if *u.dst != "" && !userName.MatchString(*u.dst) {
			return nil, invalid(u.field, "A user name has letters, digits, dots, dashes and underscores, at most 64.")
		}
	}
	if err := secret("api_password", &c.APIPasswordSealed, in.APIPassword); err != nil {
		return nil, err
	}
	if err := secret("indexer_password", &c.IndexerPasswordSealed, in.IndexerPassword); err != nil {
		return nil, err
	}
	// Another address is another server: its user and password come with
	// it, so the old server's are never sent there, and the objects a
	// setup made on the old one are removed first
	if !creating {
		given := func(user, pw *string) bool {
			return user != nil && strings.TrimSpace(*user) != "" && pw != nil && *pw != "" && !integrations.Keep(*pw)
		}
		if c.APIURL != oldAPIURL {
			if c.Pack.Installed != nil || c.Pack.Restart != nil {
				return nil, invalid("api_url", "NeoDesk installed the content pack on this Wazuh manager: remove the pack first, or make a new connection.")
			}
			if packInWork(c) {
				return nil, ErrPackInWork
			}
			if !c.Owned.APIEmpty() {
				return nil, invalid("api_url", "The setup made objects on this Wazuh API: remove them first (delete the connection with an admin login), or make a new connection.")
			}
			if !given(in.APIUser, in.APIPassword) {
				return nil, invalid("api_password", "A new API address needs its user and password in the same change.")
			}
		}
		if c.IndexerURL != oldIndexerURL {
			if !c.Owned.IndexerEmpty() {
				return nil, invalid("indexer_url", "The setup made objects on this indexer: remove them first (delete the connection with an admin login), or make a new connection.")
			}
			if c.IndexerURL == "" {
				c.IndexerUser, c.IndexerPasswordSealed = "", ""
			} else if !given(in.IndexerUser, in.IndexerPassword) {
				return nil, invalid("indexer_password", "A new indexer address needs its user and password in the same change.")
			}
		}
	}
	if in.CACerts != nil {
		v := strings.TrimSpace(*in.CACerts)
		if len(v) > 64<<10 {
			return nil, invalid("ca_certs", "The CA certificates are longer than 64 KB.")
		}
		if _, err := CertPool(v); err != nil {
			return nil, invalid("ca_certs", "The CA certificates are not valid: "+err.Error()+".")
		}
		if v != c.CACerts {
			c.CACerts = v
			changed = append(changed, "ca_certs")
		}
	}
	if in.MinLevel != nil && *in.MinLevel != c.MinLevel {
		if *in.MinLevel < 0 || *in.MinLevel > 16 {
			return nil, invalid("min_level", "The minimum level is a number from 0 to 16.")
		}
		c.MinLevel = *in.MinLevel
		changed = append(changed, "min_level")
	}
	if in.Budget != nil && *in.Budget != c.Budget {
		if *in.Budget < 1 || *in.Budget > MaxBudget {
			return nil, invalid("request_budget_count", "The request budget is a number of requests a minute from 1 to 300.")
		}
		c.Budget = *in.Budget
		changed = append(changed, "request_budget_count")
	}
	if in.PackBase != nil && *in.PackBase != c.PackBase {
		if err := pack.CheckBase(*in.PackBase); err != nil {
			return nil, invalid("pack_base_rule_id", fmt.Sprintf("The rule id base is a number from %d to %d: the pack's %d rule ids must lie in Wazuh's range for custom rules, %d to %d.",
				pack.CustomFirst, pack.CustomLast-catalogue.Size+1, catalogue.Size, pack.CustomFirst, pack.CustomLast))
		}
		c.PackBase = *in.PackBase
		changed = append(changed, "pack_base_rule_id")
	}
	if in.AgentGroup != nil {
		g := strings.TrimSpace(*in.AgentGroup)
		if g != "" && !wazuhName.MatchString(g) {
			return nil, invalid("agent_group", "A Wazuh group name has letters, digits, dots, dashes and underscores, at most 128.")
		}
		if g != c.AgentGroup {
			c.AgentGroup = g
			changed = append(changed, "agent_group")
		}
	}
	flag("audit_file", &c.AuditFile, in.AuditFile)
	flag("sca_policy", &c.SCAPolicy, in.SCAPolicy)
	if in.ClientMinVersion != nil {
		v := strings.TrimSpace(*in.ClientMinVersion)
		if !ValidMinVersion(v) {
			return nil, invalid("client_min_version", "The minimum client version is three numbers, such as 1.6.0, or empty.")
		}
		if v != c.ClientMinVersion {
			c.ClientMinVersion = v
			changed = append(changed, "client_min_version")
		}
	}
	if in.WholeManager != nil && *in.WholeManager != c.WholeManager {
		if c.Scope != ScopeOrganization {
			return nil, invalidKey("whole_manager", "wazuh_whole_manager_org_only",
				"Only an organization's connection can read a Wazuh of its own; a connection of the server reads every agent anyway.", "")
		}
		c.WholeManager = *in.WholeManager
		changed = append(changed, "whole_manager")
	}
	switch {
	case c.WholeManager && c.AgentGroup != "":
		// A Wazuh of the organization's own: every agent is its
		if in.AgentGroup != nil && strings.TrimSpace(*in.AgentGroup) != "" {
			return nil, invalidKey("agent_group", "wazuh_whole_manager_no_group",
				"A connection to a Wazuh that serves only its organization reads every agent: it names no group.", "")
		}
		c.AgentGroup = ""
		changed = append(changed, "agent_group")
	case c.Scope == ScopeOrganization && !c.WholeManager && c.AgentGroup == "":
		// An organization's connection reads the agents of one group, so
		// that on a manager it shares it never lists another
		// organization's
		if !creating && !contains(changed, "whole_manager") {
			return nil, invalidKey("agent_group", "wazuh_agent_group_required",
				fmt.Sprintf(refusalNoGroup, OrgGroupName(c.OrgID)),
				OrgGroupName(c.OrgID))
		}
		c.AgentGroup = OrgGroupName(c.OrgID)
		if !creating && !contains(changed, "agent_group") {
			changed = append(changed, "agent_group")
		}
	}
	// Another address or login has proven nothing yet, and what the
	// manager said of itself goes with the proof (shared.go, W98)
	for _, f := range []string{"api_url", "api_user", "api_password"} {
		if contains(changed, f) {
			c.ProvenMS, c.ManagerHost, c.APICertSHA256 = 0, "", ""
		}
	}
	for _, f := range []string{"indexer_url", "indexer_user", "indexer_password"} {
		if contains(changed, f) {
			c.IndexerProvenMS = 0
		}
	}
	if in.Sync != nil {
		flag("sync.agents", &c.Sync.Agents, in.Sync.Agents)
		flag("sync.alerts", &c.Sync.Alerts, in.Sync.Alerts)
		if in.Sync.Alerts != nil && *in.Sync.Alerts && contains(changed, "sync.alerts") && switchOnRefusal(c) != "" {
			return nil, invalid("sync.alerts", switchOnRefusal(c))
		}
		flag("sync.vulnerabilities", &c.Sync.Vulnerabilities, in.Sync.Vulnerabilities)
		flag("sync.sca", &c.Sync.SCA, in.Sync.SCA)
		flag("sync.inventory", &c.Sync.Inventory, in.Sync.Inventory)
	}
	return changed, nil
}

// Connections lists the connections, oldest first.
func (s *Service) Connections(ctx context.Context) ([]*Connection, error) {
	return listConnections(ctx, s.o.DB)
}

// OrganizationScope is the name and ID needed to choose a connection's scope.
type OrganizationScope struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OrganizationScopes lists the eligible owners. The signal server owns the
// organizations table, so a standalone console may have only server scope.
func (s *Service) OrganizationScopes(ctx context.Context) ([]OrganizationScope, error) {
	db := s.o.DB
	var exists bool
	err := db.QueryRow(ctx, db.Pick(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'organizations')`,
		`SELECT to_regclass('organizations') IS NOT NULL`,
	)).Scan(&exists)
	scopes := []OrganizationScope{}
	if err != nil || !exists {
		return scopes, err
	}
	rows, err := db.Query(ctx, `SELECT id, name FROM organizations ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope OrganizationScope
		if err := rows.Scan(&scope.ID, &scope.Name); err != nil {
			return nil, err
		}
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

// Connection loads one; ErrNotFound when it is not there.
func (s *Service) Connection(ctx context.Context, id string) (*Connection, error) {
	return loadConnection(ctx, s.o.DB, id)
}

// Create makes a connection.
func (s *Service) Create(ctx context.Context, in Input, by string) (*Connection, error) {
	now := s.o.Now().UnixMilli()
	c := &Connection{
		ID: "wzc_" + uuid.NewString(), Scope: ScopeServer, Enabled: true, MinLevel: 7, Budget: DefaultBudget, PackBase: pack.DefaultBase,
		// The agents sync and the alert import start only when someone switches them on
		Sync:      SyncSwitches{Vulnerabilities: true, SCA: true, Inventory: true},
		Revision:  1,
		CreatedBy: by, CreatedMS: now, UpdatedMS: now,
	}
	if _, err := s.apply(ctx, c, in, true); err != nil {
		return nil, err
	}
	// Both or neither: a connection without its group would read every
	// organization's agents
	if err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := insertConnection(ctx, tx, c); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_connections SET agent_group = ?, audit_file = ?, sca_policy = ?, client_min_version = ?, whole_manager = ? WHERE id = ?`,
			c.AgentGroup, store.BoolInt(c.AuditFile), store.BoolInt(c.SCAPolicy), c.ClientMinVersion, store.BoolInt(c.WholeManager), c.ID)
		return err
	}); err != nil {
		return nil, err
	}
	return c, nil
}

// Update changes a connection and answers the changed fields' names. A
// setup that works on the connection is waited for a moment and then
// refuses it (saving).
func (s *Service) Update(ctx context.Context, id string, in Input) (c *Connection, changed []string, err error) {
	err = s.saving(ctx, id, func() error {
		c, changed, err = s.update(ctx, id, in)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return c, changed, nil
}

func (s *Service) update(ctx context.Context, id string, in Input) (*Connection, []string, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	now := s.o.Now().UnixMilli()
	if c.ClaimToken != "" && c.ClaimUntilMS > now {
		if packInWork(c) {
			return nil, nil, ErrPackInWork
		}
		return nil, nil, ErrBusy
	}
	oldAPIURL := c.APIURL
	changed, err := s.apply(ctx, c, in, false)
	if err != nil {
		return nil, nil, err
	}
	if len(changed) == 0 {
		return c, nil, nil
	}
	c.UpdatedMS = now
	if hook := s.beforeSettingsWrite; hook != nil {
		hook()
	}
	// Another manager or another group of its agents: in the transaction
	// that saves it, the inventory generation moves on and what was read
	// before goes with the sync's record and claim, so a sync still under
	// way for the old ones writes nothing (syncRun.guard). A run of the
	// content pack can leave files to put back after the row was read:
	// the write itself checks for that when the address changes
	agentsRepoint := contains(changed, "api_url") || contains(changed, "agent_group") || contains(changed, "whole_manager")
	repoint := agentsRepoint || contains(changed, "indexer_url")
	// Switching the connection or its agent sync off clears the values of
	// its kept fields in the same transaction: a sync that writes them
	// locks the same row (stillKeeper), so it can't write them back
	off := (contains(changed, "enabled") && !c.Enabled) || (contains(changed, "sync.agents") && !c.Sync.Agents)
	var repointEnded []*jobRow
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		var err error
		if err := updateSettingsIn(ctx, s.o.DB, tx, c, c.APIURL != oldAPIURL); err != nil {
			return err
		}
		// Another manager or group: the values read from the old one go
		// too; the next sync writes them from the new one
		if off || repoint {
			if err := s.clearFields(ctx, tx, c.ID); err != nil {
				return fmt.Errorf("wazuh: the kept device fields can't be cleared: %w", err)
			}
		}
		// The client policy switched on or off, or another minimum version:
		// every device may need a job, so a running rollout's stop judges
		// anew from now, like a change of its version (W86, W93)
		if contains(changed, "sca_policy") || contains(changed, "client_min_version") {
			if _, err := tx.Exec(ctx, `UPDATE wazuh_rollouts SET started_ms = ? WHERE connection_id = ? AND state = ?`, now, c.ID, RolloutRunning); err != nil {
				return err
			}
		}
		var reset []string
		for _, kind := range []string{SyncVulnerabilities, SyncSCA, SyncInventory} {
			if repoint || off || (contains(changed, "sync."+kind) && !stateEnabled(c, kind)) {
				reset = append(reset, kind)
			}
		}
		if len(reset) > 0 {
			if !off && !repoint {
				if err := s.clearStateFields(ctx, tx, c.ID, reset); err != nil {
					return err
				}
			}
			if err := clearDeviceState(ctx, tx, c.ID, reset...); err != nil {
				return err
			}
			if contains(reset, SyncInventory) {
				if _, err := tx.Exec(ctx, `UPDATE wazuh_agents SET inventory_attempt_ms = 0, inventory_macs = '[]' WHERE connection_id = ?`, c.ID); err != nil {
					return err
				}
			}
			for _, kind := range reset {
				if _, err := tx.Exec(ctx, `DELETE FROM wazuh_syncs WHERE connection_id = ? AND kind = ?`, c.ID, kind); err != nil {
					return err
				}
			}
		}
		// The alert import switched on: a new feed, from now or the
		// backfill. Another API address, indexer address or agent group:
		// a new feed from now, so nothing of the old one is mixed in
		switch {
		case contains(changed, "sync.alerts") && c.Sync.Alerts:
			st, _, err := s.alertSettings(ctx, tx, c.ID)
			if err != nil {
				return err
			}
			if err := newFeed(ctx, tx, c.ID, now-int64(st.BackfillHours)*time.Hour.Milliseconds(), now); err != nil {
				return err
			}
		case repoint || contains(changed, "indexer_url"):
			if err := newFeed(ctx, tx, c.ID, now, now); err != nil {
				return err
			}
		}
		if !repoint {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE wazuh_connections SET inventory_gen = inventory_gen + 1 WHERE id = ?`, c.ID); err != nil {
			return err
		}
		c.InventoryGen++
		if c.APIURL != oldAPIURL {
			if _, err := tx.Exec(ctx, `UPDATE wazuh_connections SET state_manager = '' WHERE id = ?`, c.ID); err != nil {
				return err
			}
			c.StateManager = ""
		}
		// The installs the connection had under way end here, with their
		// keys and waiting commands: they were bound to the generation
		// that moved on (W74)
		if repointEnded, err = endJobsIn(ctx, tx, c.ID, "connection_changed", now); err != nil {
			return err
		}
		if agentsRepoint {
			return forgetAgents(ctx, tx, c.ID)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	s.stateCache.invalidate(c.ID)
	s.afterJobsEnded(ctx, c.ID, repointEnded, "connection_changed")
	return c, changed, nil
}

// DeleteResult is what deleting a connection did.
type DeleteResult struct {
	// Deleted is the connection's id, "" when it is still there because
	// removing its objects from Wazuh failed.
	Deleted string      `json:"deleted"`
	Steps   []SetupStep `json:"steps"`
	// LeftInWazuh are the objects the setup made that stay in Wazuh.
	LeftInWazuh []string `json:"left_in_wazuh"`
	Error       string   `json:"error"`
}

// Delete removes a connection. It claims the connection first and then
// reads it, so no setup can change its record meanwhile. With an admin
// login it removes the objects its setup made from Wazuh; when that fails
// the connection stays with what is left recorded. Without one, those
// objects stay in Wazuh and the result names them. A login given in part
// is refused before anything happens.
func (s *Service) Delete(ctx context.Context, id string, admin AdminLogin) (*Connection, *DeleteResult, error) {
	if field := admin.Half(); field != "" {
		return nil, nil, invalid(field, "Give the admin's user and password together, or neither.")
	}
	if _, err := loadConnection(ctx, s.o.DB, id); err != nil {
		return nil, nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, nil, err
	}
	if err := claimClean(ctx, s.o.DB, id, token, setupClaim); err != nil {
		return nil, nil, err
	}
	// The remote cleanup and the local writes after it run on a context
	// of their own, with a deadline
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupDeadline)
	defer cancel()
	defer releaseSetup(work, s.o.DB, id, token)
	c, err := loadConnection(work, s.o.DB, id)
	if err != nil {
		return nil, nil, err
	}
	if packInWork(c) {
		return nil, nil, ErrPackInWork
	}
	res := &DeleteResult{Steps: []SetupStep{}, LeftInWazuh: []string{}}
	if !admin.Empty() && !c.Owned.IsEmpty() {
		cl, err := s.privateClient(c)
		if err != nil {
			return nil, nil, err
		}
		steps, terr := cl.Teardown(work, admin, c.Owned, func(owned Owned, _ *SetupUser) error {
			c.Owned = owned
			return saveSetup(work, s.o.DB, c, token, s.o.Now().UnixMilli())
		})
		res.Steps = append(res.Steps, steps...)
		if terr != nil {
			res.Error = terr.Error()
			res.LeftInWazuh = leftInWazuh(c)
			return c, res, nil
		}
	}
	res.LeftInWazuh = leftInWazuh(c)
	// The kept fields go back to people first; if that fails the
	// connection stays and the error is the answer
	if s.o.Fields != nil {
		if _, err := s.o.Fields.Release(work, keeperOf(id), lockConnection(id)); err != nil {
			return nil, nil, fmt.Errorf("wazuh: the kept device fields can't be released: %w", err)
		}
	}
	if err := deleteConnection(work, s.o.DB, id, `DELETE FROM wazuh_connections WHERE id = ? AND setup_claim_token = ?`, id, token); err != nil {
		return nil, nil, err
	}
	s.forget(id)
	res.Deleted = id
	return c, res, nil
}

// leftInWazuh names what stays in Wazuh when a connection goes: the
// setup's objects and the content pack's files, which a removal of the
// connection doesn't touch (uninstall the pack first to take them away).
func leftInWazuh(c *Connection) []string {
	out := c.Owned.Names()
	if in := c.Pack.Installed; in != nil {
		for _, f := range in.Files {
			out = append(out, strings.TrimSuffix(string(f.Kind), "s")+" file "+f.Name)
		}
	}
	return out
}

// OrgGraceDays is how long an organization must be missing, without a
// break, before its connections are deleted: a restore that fills the
// tables in stages must not cost anyone their connections.
const orgGrace = 24 * time.Hour

// errOrgGone is the refusal of every use of a connection whose
// organization is missing.
var errOrgGone = &InvalidError{Field: "org_id", Message: "The organization of this connection no longer exists."}

// orgMissing reports whether a connection belongs to an organization that
// is not there. An organizations table that can't be read counts as
// missing: the connection then isn't used for the moment. What changes or
// drops something asks orgGone, which tells the two apart.
func (s *Service) orgMissing(ctx context.Context, c *Connection) bool {
	return orgGone(ctx, s.o.DB, c) != nil
}

// orgGone is errOrgGone for a connection whose organization is not there,
// nil for one whose organization is, and the database's error when the
// organization can't be read. q is the database or a transaction.
func orgGone(ctx context.Context, q store.Querier, c *Connection) error {
	if c.Scope != ScopeOrganization {
		return nil
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM organizations WHERE id = ?`, c.OrgID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return errOrgGone
	}
	return err
}

// PruneOrganizations looks at the connections of organizations: one whose
// organization is back loses its mark, one whose organization is missing
// is marked with the time it was first seen missing, and one marked for
// a day without a break is deleted, unless a setup holds it, with an
// audit entry that names the objects left in Wazuh. Organizations are
// deleted by the signal server, outside the console, so this runs every
// minute (Run) under a lease.
func (s *Service) PruneOrganizations(ctx context.Context) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+connectionSelectColumns+` FROM wazuh_connections WHERE scope = ?`, ScopeOrganization)
	if err != nil {
		return
	}
	var conns []*Connection
	for rows.Next() {
		if c, err := scanConnection(rows); err == nil {
			conns = append(conns, c)
		}
	}
	rows.Close()
	now := s.o.Now().UnixMilli()
	for _, c := range conns {
		err := orgGone(ctx, s.o.DB, c)
		missing := errors.Is(err, errOrgGone)
		switch {
		case err != nil && !missing:
			// Unknown for now: the next minute looks again
		case !missing && c.OrgMissingSinceMS != 0:
			_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET org_missing_since_ms = 0 WHERE id = ?`, c.ID)
		case missing && c.OrgMissingSinceMS == 0:
			// The fields it kept go back to people at once, values cleared
			// before anyone may edit them; marked only once that worked, so
			// a failure is tried again a minute later
			if s.o.Fields != nil {
				if _, err := s.o.Fields.Release(ctx, keeperOf(c.ID), lockConnection(c.ID)); err != nil {
					continue
				}
			}
			_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET org_missing_since_ms = ? WHERE id = ? AND org_missing_since_ms = 0`, now, c.ID)
		case missing && now-c.OrgMissingSinceMS >= orgGrace.Milliseconds():
			// A connection whose content pack run left files to put back
			// stays until the recovery job put them back
			if packInWork(c) || auditOwed(c) {
				continue
			}
			// a failed delete keeps the connection with its rows, for the
			// next minute
			if deleteConnection(ctx, s.o.DB, c.ID, `DELETE FROM wazuh_connections WHERE id = ? AND org_missing_since_ms = ? AND pack_snapshot = '' AND `+unclaimed(s.o.DB),
				c.ID, c.OrgMissingSinceMS) != nil {
				continue
			}
			if s.o.Fields != nil {
				_, _ = s.o.Fields.Release(ctx, keeperOf(c.ID), nil)
			}
			s.forget(c.ID)
			if s.o.Audit != nil {
				details := Label(c) + ": deleted with its organization " + c.OrgID + ", missing for a day"
				if names := c.Owned.Names(); len(names) > 0 {
					details += "; left in Wazuh: " + strings.Join(names, ", ")
				}
				s.o.Audit(ConnectionRefs(ctx, c, ""), "wazuh_connection_deleted", details)
			}
		}
	}
}

// Run looks at the connections of organizations every minute, on the
// instance that holds the lease, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if s.o.Lease == nil || s.o.Lease() {
			s.PruneOrganizations(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// password makes a password Wazuh's API takes (8 to 64 characters with
// upper and lower case, a digit and a symbol): 32 random letters and
// digits, then one of each kind.
func password() (string, error) {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 32)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			return "", err
		}
		b[i] = letters[n.Int64()]
	}
	return string(b) + "Aa1.", nil
}

// newSuffix names a connection's objects in Wazuh: 16 random hex digits
// (64 bits), so two NeoDesk servers with a connection each to one Wazuh
// don't meet and nobody can guess or take the name beforehand: the
// indexer gives its objects no ids, so there the name is the ownership.
func newSuffix() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// newToken is a claim's token.
func newToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// hostOf names a connection's API host for the audit log.
func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// Label names a connection in the audit log: never a password.
func Label(c *Connection) string { return c.ID + " (" + c.Name + ", " + hostOf(c.APIURL) + ")" }

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
