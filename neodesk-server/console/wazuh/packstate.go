package wazuh

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"time"
)

// The content pack installer keeps three things per connection, in
// columns of their own that no change of the connection's settings
// touches (and that don't move its revision):
//
//	pack_state     PackState: what the manager runs of the pack, written
//	               only by a run's terminal write
//	pack_run       PackRun: the run in work, or the last one; progress
//	               writes go here and nowhere else
//	pack_snapshot  the pack's files as they were before the run in work,
//	               sealed with the integrations' Box; dropped by the
//	               terminal write
//	pack_audit     the id of the last run whose audit entry is written
//
// One run at a time per NeoDesk installation holds the row of
// wazuh_pack_lease.

// PackState is what the connection's manager runs of the pack, as NeoDesk
// installed it.
type PackState struct {
	Installed *InstalledPack `json:"installed,omitempty"`
	// Restart is a change NeoDesk wrote that the manager loads only when
	// someone restarts it (Wazuh before 4.13), or that every node of a
	// cluster loads when someone reloads or restarts it. NeoDesk never
	// restarts a manager.
	Restart *PendingRestart `json:"restart,omitempty"`
}

// IsEmpty: nothing installed and nothing waits.
func (p PackState) IsEmpty() bool { return p.Installed == nil && p.Restart == nil }

// InstalledPack is the pack on the manager: its version and base, the
// files NeoDesk wrote by name, the files left out until their lists are
// declared, and when and by whom.
type InstalledPack struct {
	Version int        `json:"version"`
	SHA256  string     `json:"sha256"`
	Base    int        `json:"base"`
	Files   []PackFile `json:"files"`
	Partial []string   `json:"partial,omitempty"`
	Missing []string   `json:"missing_lists,omitempty"`
	// WorkersMissing are the lists workers of a cluster don't declare
	WorkersMissing []NodeLists `json:"workers_missing_lists,omitempty"`
	InstalledMS    int64       `json:"installed_ms"`
	InstalledBy    string      `json:"installed_by"`
}

// PackFile is one file of the pack on the manager. NeoDesk owns the rule
// and decoder files by their names (and the generator's header in them);
// a list it created stays the admin's.
type PackFile struct {
	Name string   `json:"name"`
	Kind FileKind `json:"kind"`
}

// PendingRestart is a change that waits for the admin to restart the
// manager, or to load it on every node of a cluster: which run wrote it
// and when its last write was. The status shows it loaded once analysisd
// started after that (changeLoaded).
type PendingRestart struct {
	Operation   string `json:"operation"`
	RunID       string `json:"run_id"`
	LastWriteMS int64  `json:"last_write_ms"`
	Command     string `json:"command"`
	// Nodes are the nodes of a cluster, the master first: each loads the
	// change when the admin reloads or restarts it. Synced: they all had
	// the files when the run ended. Started is when analysisd had started
	// on each node then, as Wazuh writes it. Logged is the time of the
	// newest line in each node's log then, by the log's own clock, and
	// Reloaded the nodes whose log says a reload since then worked: a busy
	// node's log answer soon no longer reaches back to it.
	Nodes    []ClusterNode        `json:"nodes,omitempty"`
	Synced   bool                 `json:"synced,omitempty"`
	Started  map[string]string    `json:"started,omitempty"`
	Logged   map[string]time.Time `json:"logged,omitempty"`
	Reloaded []string             `json:"reloaded,omitempty"`
}

// The operations of the installer.
const (
	OpInstall   = "install"
	OpUninstall = "uninstall"
)

// States of a run.
const (
	RunRunning = "running"
	RunDone    = "done"
)

// Results of a run.
const (
	// The pack is installed and analysisd reloaded it.
	PackInstalled = "installed"
	// The pack's rule files that use lists the manager doesn't declare
	// are not on the manager (or stay as they were); the rest is installed.
	// The next install after the lists are declared completes it.
	PackPartial = "partial"
	// The manager had the pack's files already; the check ran.
	PackUnchanged = "unchanged"
	// The files are on the manager and checked; the manager loads them
	// when the admin restarts it (Wazuh before 4.13), each node of a cluster
	// when the admin reloads or restarts it.
	PackRestartNeeded = "restart_needed"
	// The pack's rule and decoder files are gone and analysisd reloaded.
	PackRemoved = "removed"
	// Nothing was changed: a file under the pack's names without the
	// generator's header, a pack of another base, a Wazuh version the
	// pack isn't for, a configuration that doesn't load before the change,
	// a rule of the site that needs one of the pack's.
	PackRefused = "refused"
	// A step failed; Restored says whether the files of before are back.
	PackFailed = "failed"
)

// RunActor is who started a run: kept with the run so that its audit
// entry names them also when the run ends long after the request, or in
// the recovery job.
type RunActor struct {
	UserID  int64  `json:"user_id"`
	ActorID int64  `json:"actor_id"`
	IP      string `json:"ip"`
	Name    string `json:"name"`
}

// PackRun is one run of the installer: the run in work, or the last one.
type PackRun struct {
	ID        string `json:"id"`
	Operation string `json:"operation"`
	// State is running or done; Stage is the step a running run is at.
	State  string `json:"state"`
	Stage  string `json:"stage"`
	Result string `json:"result"`
	// Version and Base are the pack the run installs; 0 for a removal.
	Version   int             `json:"version"`
	Base      int             `json:"base_rule_id"`
	By        string          `json:"by"`
	StartedAt httpx.MilliTime `json:"started_at"`
	EndedAt   httpx.MilliTime `json:"ended_at"`
	Stages    []PackStage     `json:"stages"`
	// RestartNeeded: the change loads when the admin restarts the manager
	// with RestartCommand.
	RestartNeeded  bool   `json:"restart_needed"`
	RestartCommand string `json:"restart_command"`
	// Restored: the run failed after writing and the pack's files are back
	// as they were before it. Recovered: the recovery job ended the run
	// after it stopped half way. ToRestore names the files whose earlier
	// text NeoDesk still has to put back (it keeps them, and its job tries
	// every minute), with what to do by hand meanwhile.
	Restored  bool     `json:"restored"`
	Recovered bool     `json:"recovered"`
	ToRestore []string `json:"to_restore"`
	// NeedsSetup: the connection's Wazuh user lacks permissions on files
	// of this pack (a connection set up before the pack had them); its
	// setup, run again, adds them.
	NeedsSetup bool `json:"needs_setup"`
	// LeftOut are the pack's rules Wazuh dropped because a rule of its own
	// they hang on is missing on the manager (warning 7620): an endpoint
	// rule on a Wazuh version or ruleset without its stock parent.
	LeftOut []PackLeftOut `json:"left_out"`
	// ListWarnings are entries of the manager's neodesk-servers that can
	// never match a session's server (upper case, an IPv6 address not in
	// its short form). Nothing is refused for them.
	ListWarnings []PackListEntry `json:"list_warnings"`
	// RestoreSince is when NeoDesk first could not put the files of
	// before back; 0 when it never failed to.
	RestoreSince httpx.MilliTime `json:"restore_pending_since"`
	// Error is NeoDesk's sentence for why the run failed or was refused.
	Error string `json:"error"`
	// Requests is how many requests the run sent to Wazuh.
	Requests int `json:"request_count"`
	// Seconds is how long the run took.
	Seconds float64 `json:"duration_seconds"`
	// AuditWritten says whether the run's audit entry was written;
	// AuditError why not.
	AuditWritten bool   `json:"audit_written"`
	AuditError   string `json:"audit_error"`
}

// runInWork is a run's record as progress writes save it: what it does,
// with its actor and the token of the lease it holds. It has no state,
// result or end, so no progress write can say that a run ended: only the
// terminal write adds a runEnd.
type runInWork struct {
	ID           string          `json:"id"`
	Operation    string          `json:"operation"`
	Stage        string          `json:"stage"`
	Version      int             `json:"version"`
	Base         int             `json:"base_rule_id"`
	By           string          `json:"by"`
	StartedAt    httpx.MilliTime `json:"started_at"`
	Stages       []PackStage     `json:"stages"`
	Recovered    bool            `json:"recovered"`
	ToRestore    []string        `json:"to_restore"`
	RestoreSince httpx.MilliTime `json:"restore_pending_since"`
	Error        string          `json:"error"`
	Requests     int             `json:"request_count"`
	Actor        RunActor        `json:"actor"`
	Lease        string          `json:"lease"`
	NeedsSetup   bool            `json:"needs_setup,omitempty"`
	LeftOut      []PackLeftOut   `json:"left_out,omitempty"`
	ListWarnings []PackListEntry `json:"list_warnings,omitempty"`
}

// runEnd is how a run ended: only in the terminal write.
type runEnd struct {
	Result         string          `json:"result"`
	EndedAt        httpx.MilliTime `json:"ended_at"`
	Seconds        float64         `json:"duration_seconds"`
	RestartNeeded  bool            `json:"restart_needed"`
	RestartCommand string          `json:"restart_command"`
	Restored       bool            `json:"restored"`
}

// runRecord is a run as the database keeps it (pack_run): in work, or
// with its end. Whether its audit entry is written is in pack_audit.
type runRecord struct {
	runInWork
	End *runEnd `json:"end,omitempty"`
}

// view is the run as the routes answer it; audited says whether its
// audit entry is written.
func (r *runRecord) view(audited bool) PackRun {
	v := PackRun{ID: r.ID, Operation: r.Operation, State: RunRunning, Stage: r.Stage, Version: r.Version, Base: r.Base, By: r.By,
		StartedAt: r.StartedAt, Stages: r.Stages, Recovered: r.Recovered, ToRestore: r.ToRestore, RestoreSince: r.RestoreSince,
		Error: r.Error, Requests: r.Requests, AuditWritten: audited, NeedsSetup: r.NeedsSetup, LeftOut: r.LeftOut,
		ListWarnings: r.ListWarnings}
	if v.Stages == nil {
		v.Stages = []PackStage{}
	}
	if v.LeftOut == nil {
		v.LeftOut = []PackLeftOut{}
	}
	if v.ListWarnings == nil {
		v.ListWarnings = []PackListEntry{}
	}
	if v.ToRestore == nil {
		v.ToRestore = []string{}
	}
	if e := r.End; e != nil {
		v.State, v.Result, v.EndedAt, v.Seconds = RunDone, e.Result, e.EndedAt, e.Seconds
		v.RestartNeeded, v.RestartCommand, v.Restored = e.RestartNeeded, e.RestartCommand, e.Restored
		if !audited {
			v.AuditError = "The audit entry is not written yet; NeoDesk tries again every minute."
		}
	}
	return v
}

// snapFile is one file of the snapshot: its text as the manager gave it,
// or absent.
type snapFile struct {
	Name    string   `json:"name"`
	Kind    FileKind `json:"kind"`
	Present bool     `json:"present"`
	Text    string   `json:"text,omitempty"`
}

// The stages of a run, in their order. A stage with a Subject appears
// once per file, node or check.
const (
	PackStageVersion  = "version"   // the Wazuh version takes the pack
	PackStageRead     = "read"      // a file under the pack's names, and what the run does with it
	PackStageDeclare  = "declare"   // which lists the pack's rules use the manager declares
	PackStageBaseline = "baseline"  // the configuration loads, and Wazuh's warnings before the change
	PackStageSnapshot = "snapshot"  // the files of before are kept, sealed
	PackStageUpload   = "upload"    // a file uploaded, created, kept or left out
	PackStageRemove   = "remove"    // a file removed
	PackStageReadBack = "read_back" // the uploaded files are on the manager as sent
	PackStageValidate = "validate"  // the configuration and the ruleset load
	PackStageWarnings = "warnings"  // no new warning that a rule is dropped or skipped
	PackStageLogtest  = "logtest"   // the spot check
	PackStageLoad     = "load"      // analysisd reloaded, or a restart by the admin is needed
	PackStageRestore  = "restore"   // a file put back as it was before the run
	PackStageRecord   = "record"    // NeoDesk saved the end of the run
	PackStageRecover  = "recover"   // the recovery job ended a run that stopped in the middle
)

// StateWaiting is a stage waiting for the admin or for the manager to
// accept requests again.
const StateWaiting = "waiting"

// PackStage is one step of a run, in NeoDesk's words. Code is Wazuh's
// error number of a failure; Wazuh's own text is never kept, and of the
// names a manager gives only those of NeoDesk's pack are.
// PackListEntry is an entry of one of the manager's lists that can never
// match, and how to write it.
type PackListEntry struct {
	List  string `json:"list"`
	Entry string `json:"entry"`
	Write string `json:"write"`
}

// PackLeftOut is a rule of the pack Wazuh left out, and the rule of its
// own it needs.
type PackLeftOut struct {
	RuleID  int `json:"rule_id"`
	NeedsID int `json:"needs_rule_id"`
}

type PackStage struct {
	ID       string    `json:"id"`
	Subject  string    `json:"subject,omitempty"`
	State    string    `json:"state"`
	Message  string    `json:"message"`
	Code     int       `json:"wazuh_error_code,omitempty"`
	Warnings []Warning `json:"warnings,omitempty"`
}
