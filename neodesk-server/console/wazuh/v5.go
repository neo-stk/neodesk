package wazuh

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// wazuh5 is the major version v5 is chosen for.
const wazuh5 = 5

// v5 is the client for Wazuh 5.x, which NeoDesk doesn't support yet. It
// signs in, reads the version and says what NeoDesk can't do there; every
// other call answers ErrNotInWazuh5 without sending anything. The two
// calls it makes go through base, the connection's 4.x client: the
// sign-in and the API's root answer as they did in 4.x (the weekly check
// in .github/workflows/wazuh-next.yml watches that). Nothing here names a
// 5.x endpoint, index or behaviour: that waits for the release.
type v5 struct {
	base *v4
}

// ErrNotInWazuh5 is the answer of the v5 client to every call NeoDesk
// doesn't make on Wazuh 5 yet. The error it comes in is a RequestError,
// so callers put it into words as any other refusal of Wazuh's.
var ErrNotInWazuh5 = errors.New("wazuh: NeoDesk doesn't work with Wazuh 5 yet")

// notInWazuh5Error is ErrNotInWazuh5 for one side of Wazuh.
type notInWazuh5Error struct{ *RequestError }

func (e notInWazuh5Error) Is(target error) bool { return target == ErrNotInWazuh5 }
func (e notInWazuh5Error) Unwrap() error        { return e.RequestError }

func notInWazuh5(target string) error {
	return notInWazuh5Error{&RequestError{Target: target, Kind: KindFailed,
		Message: fmt.Sprintf("NeoDesk doesn't work with Wazuh 5 yet, only with Wazuh %d.x from %s on", v4Min.Major, v4Min)}}
}

func (c *v5) Login(ctx context.Context) error { return c.base.Login(ctx) }

// Info reads the version and the host name from the API's root; whether
// Wazuh runs as a cluster stays unknown.
func (c *v5) Info(ctx context.Context) (Info, error) {
	v, host, err := c.base.apiVersion(ctx)
	if err != nil {
		return Info{}, err
	}
	return rootInfo(v, host), nil
}

func (c *v5) Supported(v Version) string {
	return fmt.Sprintf("Wazuh %s is not supported yet: NeoDesk works with Wazuh %d.x from %s on.", v, v4Min.Major, v4Min)
}

func (c *v5) Untested(Version) string { return "" }

// Capabilities are all unavailable, for the one reason: what Wazuh 5
// still offers of each is for the 5.x work to find out.
func (c *v5) Capabilities(v Version) []Capability {
	out := make([]Capability, 0, len(v4Capabilities))
	for _, k := range v4Capabilities {
		out = append(out, Capability{ID: k.id, Name: k.name, Since: k.since.String(), Reason: c.Supported(v)})
	}
	return out
}

// Roles is empty: NeoDesk's users on Wazuh 5 are not known yet.
func (c *v5) Roles(Version, string) Roles { return Roles{Notes: []string{}} }

func (c *v5) PatternAvailable(IndexPattern, Version) (bool, string) {
	return false, notInWazuh5(TargetIndexer).Error()
}

func (c *v5) OwnPermissions(context.Context) (Grants, error) {
	return Grants{}, notInWazuh5(TargetAPI)
}

func (c *v5) Agents(context.Context, AgentQuery) (*AgentPage, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) AgentLabels(context.Context, string) (map[string]string, error) {
	return nil, notInWazuh5(TargetAPI)
}

// ManagerAgent is the id of 4.x's manager agent: Wazuh 5 installs none
// with the manager, so this keeps only the row an earlier 4.x sync left
// from being suggested or linked to a device.
func (c *v5) ManagerAgent() string { return v4ManagerAgent }

func (c *v5) RegisterAgent(context.Context, string, string) (*Registration, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) AgentKey(context.Context, string, string) (*Registration, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) AssignAgentGroup(context.Context, string, string) error { return notInWazuh5(TargetAPI) }

func (c *v5) RemoveAgentGroup(context.Context, string, string) error { return notInWazuh5(TargetAPI) }

func (c *v5) AgentGroupExists(context.Context, string) (bool, error) {
	return false, notInWazuh5(TargetAPI)
}

func (c *v5) CreateAgentGroup(context.Context, string) error { return notInWazuh5(TargetAPI) }

func (c *v5) UpgradeAgents(context.Context, []string, Version) ([]UpgradeTask, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) UpgradeResults(context.Context, []string) ([]UpgradeResult, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) RemoveAgent(context.Context, string) error { return notInWazuh5(TargetAPI) }

func (c *v5) IngestEvents(context.Context, []string, func(context.Context) error) ([]EventReceipt, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) IndexerLogin(context.Context) (string, error) { return "", notInWazuh5(TargetIndexer) }

func (c *v5) IndexerHealth(context.Context) (IndexerHealth, error) {
	return IndexerHealth{}, notInWazuh5(TargetIndexer)
}

func (c *v5) FindEvent(context.Context, string, time.Time, time.Time) (EventHit, error) {
	return EventHit{}, notInWazuh5(TargetIndexer)
}

func (c *v5) ReadIndex(context.Context, IndexPattern) (IndexAccess, error) {
	return IndexAccess{}, notInWazuh5(TargetIndexer)
}

func (c *v5) Alerts(context.Context, AlertQuery) (*AlertPage, error) {
	return nil, notInWazuh5(TargetIndexer)
}

func (c *v5) DeviceStateAvailable(Version, string) bool { return false }

func (c *v5) VulnerabilitySummary(context.Context, string, []stateAgent) (map[string]VulnerabilityState, error) {
	return nil, notInWazuh5(TargetIndexer)
}

func (c *v5) SCASummary(context.Context, stateAgent) (SCAState, error) {
	return SCAState{}, notInWazuh5(TargetAPI)
}

func (c *v5) InventorySummary(context.Context, Version, string, []stateAgent) (map[string]InventoryState, error) {
	return nil, notInWazuh5(TargetIndexer)
}

func (c *v5) StateList(context.Context, Version, string, stateAgent, StateListQuery) (StateList, error) {
	return StateList{}, notInWazuh5(TargetIndexer)
}

func (c *v5) SetUp(context.Context, AdminLogin, SetupPlan, Recorder) ([]SetupStep, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) Teardown(context.Context, AdminLogin, Owned, Recorder) ([]SetupStep, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) ReadFile(context.Context, FileKind, string) ([]byte, bool, error) {
	return nil, false, notInWazuh5(TargetAPI)
}

func (c *v5) PutFile(context.Context, FileKind, string, []byte, bool) error {
	return notInWazuh5(TargetAPI)
}

func (c *v5) DeleteFile(context.Context, FileKind, string) (bool, error) {
	return false, notInWazuh5(TargetAPI)
}

func (c *v5) Validate(context.Context) (*Validation, error) { return nil, notInWazuh5(TargetAPI) }

func (c *v5) CanReload(Version) bool { return false }

func (c *v5) Reload(context.Context) (*Reload, error) { return nil, notInWazuh5(TargetAPI) }

func (c *v5) Logtest(context.Context, LogtestEvent) (*LogtestResult, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) CloseLogtest(context.Context, string) error { return notInWazuh5(TargetAPI) }

func (c *v5) DeclaredLists(context.Context) ([]string, error) { return nil, notInWazuh5(TargetAPI) }

func (c *v5) AnalysisdStarted(context.Context) (string, error) { return "", notInWazuh5(TargetAPI) }

func (c *v5) RuleParents(context.Context, []int) (map[int][]int, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) ActiveResponseCommands(context.Context) ([]ARManagerCommand, error) {
	return nil, notInWazuh5(TargetAPI)
}

func (c *v5) RunActiveResponse(context.Context, string, string, map[string]string) error {
	return notInWazuh5(TargetAPI)
}
