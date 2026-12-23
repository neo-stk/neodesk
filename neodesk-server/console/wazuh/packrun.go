package wazuh

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// packTiming are the clocks of a run, in one place.
//
// A run holds the installation's pack lease for lease and renews it every
// renew (each renewal may take renewTimeout). A request that changes the
// manager (an upload, a delete, a reload) gets a context of request, the
// wait for the connection's rate limit included, and goes out only when
// the lease was last confirmed so recently that the request ends before
// the lease can run out. The recovery job takes the lease only margin
// after it ran out, so a holder that stopped renewing has stopped
// sending by then, whatever the instances' clocks say within margin. The
// inequality that makes this hold, renew + renewTimeout + request <
// lease, is a test (TestTheLeaseFencesByTime).
//
// A run works for at most work; putting files back gets a window of its
// own, tail, which starts after a rate limit Wazuh set has ended. The
// connection's claim (the setup's) is held for claim.
type packTiming struct {
	lease, renew, renewTimeout, request, margin time.Duration
	work, tail                                  time.Duration
}

var defaultPackTiming = packTiming{
	lease:        2 * time.Minute,
	renew:        20 * time.Second,
	renewTimeout: 10 * time.Second,
	request:      requestTimeout,
	margin:       30 * time.Second,
	work:         10 * time.Minute,
	tail:         5 * time.Minute,
}

// fenced reports whether a request sent right after a confirmation ends
// before the lease can run out, also when the next renewal fails.
func (t packTiming) fenced() bool { return t.renew+t.renewTimeout+t.request < t.lease }

func (t packTiming) claim() time.Duration { return t.work + t.tail + 5*time.Minute }

// errFenced is a change of the manager not sent because the lease was not
// confirmed recently enough: another holder may take it before the
// request would end.
var errFenced = errors.New("NeoDesk could not confirm that it still holds the run's lease, so it sends no more changes to Wazuh")

// The points at which a test stops a run as if NeoDesk ended there: after
// the snapshot is saved and before the first write, between two writes,
// after the last write and before the validation, after the reload and
// before the terminal write, after the terminal write and before the
// audit entry, and in the middle of putting files back.
const (
	crashSnapshot = "snapshot"
	crashBetween  = "between_writes"
	crashWritten  = "written"
	crashReloaded = "reloaded"
	crashTerminal = "terminal"
	crashRestore  = "restoring"
)

type packRun struct {
	s   *Service
	c   *Connection
	cl  *v4
	rec *runInWork
	t   packTiming
	// alive ends when another holder took the lease; ctx is the work's,
	// with t.work, inside alive. Putting files back works inside alive
	// too.
	alive context.Context
	kill  context.CancelFunc
	ctx   context.Context
	stop  context.CancelFunc
	start time.Time
	info  Info
	// confirmed is when the lease was last confirmed, by this process's
	// clock (taken before the confirming write was sent)
	mu        sync.Mutex
	confirmed time.Time
	// lost: another holder took the lease; the run writes nothing more
	lost atomic.Bool
	// gone: the run stopped as NeoDesk's end would (a test), or left the
	// rest to the recovery job because it could not confirm its lease; no
	// cleanup, the lease and the claim run out
	gone bool
	// snap is the snapshot saved before the first write; reloaded says
	// analysisd was asked to load the new files
	snap     []snapFile
	reloaded bool
	// lastWrite is when the run last wrote a file to the manager
	lastWrite time.Time
	// out is what the run knows of its end before the terminal write
	out runOutcome
}

func (r *packRun) fail(id, subject, msg string, err error) {
	st := PackStage{ID: id, Subject: subject, State: StateFailed, Message: msg + "."}
	var re *RequestError
	switch {
	case errors.As(err, &re):
		st.Code = re.Code
		st.Message = msg + ": " + re.Error() + "."
	case err != nil:
		st.Message = msg + ": " + err.Error() + "."
	}
	r.add(st)
}

// failLog is fail for Wazuh's refusals whose reason only the manager's
// log has: NeoDesk keeps none of Wazuh's text.
func (r *packRun) failLog(id, subject, msg string, err error) {
	r.fail(id, subject, msg, err)
	st := &r.rec.Stages[len(r.rec.Stages)-1]
	st.Message += " The reason is in the manager's log (/var/ossec/logs/ossec.log)."
}

// readInfo reads the version and whether Wazuh runs as a cluster. A
// version NeoDesk doesn't support (Wazuh 5) ends the run here, after the
// API's root and before anything else is asked or written.
func (r *packRun) readInfo() bool {
	if v, _, err := r.cl.apiVersion(r.ctx); err == nil {
		if why := chooseClient(v, r.cl).Supported(v); why != "" {
			r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: why})
			r.rec.Error = why
			return false
		}
	}
	info, err := r.cl.Info(r.ctx)
	if err != nil {
		r.fail(PackStageVersion, "", "NeoDesk could not read Wazuh's version", err)
		r.rec.Error = "NeoDesk could not read Wazuh's version."
		return false
	}
	r.info = info
	return true
}

// onCluster ends a run on a manager that runs as a cluster: NeoDesk
// doesn't install the pack on a cluster yet (a worker only queues a
// reload, and lists are declared per node); the admin installs it with
// install.sh on the master. It reports whether it ended the run.
func (r *packRun) onCluster() bool {
	if !r.info.Cluster.Running {
		return false
	}
	msg := "Wazuh runs as a cluster here, and NeoDesk doesn't install the content pack on a cluster yet. Install it on the master with contrib/wazuh/install.sh."
	r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: msg})
	r.rec.Error = msg
	r.finish(PackCluster, r.c.Pack)
	return true
}

// reloadAllowed checks, from Wazuh 4.13 on, that the connection's user
// may reload analysisd (manager:restart, which the role has only from
// 4.13 on), and ends the run refused when it may not.
func (r *packRun) reloadAllowed() bool {
	if !r.cl.CanReload(r.info.Version) {
		return true
	}
	need := Permission{Action: "manager:restart", Resource: "*:*:*"}
	grants, err := r.cl.OwnPermissions(r.ctx)
	if err != nil {
		r.fail(PackStageVersion, "", "NeoDesk could not read the permissions of the connection's Wazuh user", err)
		r.rec.Error = "NeoDesk could not read the permissions of the connection's Wazuh user."
		r.finish(PackFailed, r.c.Pack)
		return false
	}
	if ok, _ := grants.Check(need); ok {
		return true
	}
	msg := "The connection's Wazuh user lacks manager:restart on *:*:*, which reloading analysisd needs from Wazuh 4.13 on. Run the connection's setup again: it adds the permission."
	r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: msg})
	r.refuse(msg)
	return false
}

// filesAllowed checks that the connection's user has the permissions the
// pack's files need (the role names each file), and ends the run refused
// with NeedsSetup when it hasn't: a connection set up before the pack had
// a file. Permissions that can't be read leave it to the reads.
func (r *packRun) filesAllowed(p *pack.Pack) bool {
	files := map[FileKind][]string{}
	for _, f := range p.Files {
		if k, ok := fileKindOfDir(f.Dir); ok {
			files[k] = append(files[k], f.Name)
		}
	}
	grants, err := r.cl.OwnPermissions(r.ctx)
	if err != nil {
		return true
	}
	var missing []string
	for _, need := range buildV4Permissions(files, false) {
		if !strings.Contains(need.Resource, ":file:") || strings.HasSuffix(need.Resource, ":*") {
			continue
		}
		if ok, _ := grants.Check(need); !ok {
			missing = append(missing, need.String())
		}
	}
	if len(missing) == 0 {
		return true
	}
	msg := "The connection's Wazuh user lacks " + strings.Join(missing, ", ") +
		", which the pack's files need. Run the connection's setup again: it adds the permissions."
	r.add(PackStage{ID: PackStageRead, State: StateFailed, Message: msg})
	r.rec.NeedsSetup = true
	r.refuse(msg)
	return false
}

// stockParentGone are the pack's rules that name a rule of Wazuh's own
// this manager doesn't have in their if_sid (7617, "Signature ID '2946'
// was not found ... of rule '117911'"), with that rule: an endpoint rule
// on a Wazuh version or ruleset without its stock parent. Wazuh drops
// such a rule when no parent is left (7619), and nothing of the site
// hangs on the pack's endpoint rules, so neither warning stops a change.
// Base 0 (a removal) has none.
func stockParentGone(ws []Warning, base int) map[int]int {
	out := map[int]int{}
	if base == 0 {
		return out
	}
	ours := func(id int) bool { return id >= base && id < base+catalogue.Size }
	for _, w := range ws {
		if w.Code == 7617 && len(w.IDs) == 2 && !ours(w.IDs[0]) && ours(w.IDs[1]) {
			out[w.IDs[1]] = w.IDs[0]
		}
	}
	return out
}

// leftOut records the pack's rules a logtest session's warnings say lack
// a rule of Wazuh's own they hang on, once per rule and missing rule: an
// if_sid parent gone (7617; with 7619 Wazuh drops the rule, without it
// the rule still answers its other parents) or an if_matched_sid one
// (7620, the rule is dropped). One stage per rule names them.
func (r *packRun) leftOut(ws []Warning, base int) {
	gone := stockParentGone(ws, base)
	ours := func(id int) bool { return id >= base && id < base+catalogue.Size }
	dropped := map[int]bool{}
	needs := map[int][]string{}
	var order []int
	for _, w := range ws {
		var rule, parent int
		switch {
		case w.Code == 7619 && len(w.IDs) == 1 && gone[w.IDs[0]] != 0:
			dropped[w.IDs[0]] = true
			continue
		case w.Code == 7617 && len(w.IDs) == 2 && gone[w.IDs[1]] != 0 && !ours(w.IDs[0]):
			rule, parent = w.IDs[1], w.IDs[0]
		case w.Code == 7620:
			for _, id := range w.IDs {
				if ours(id) {
					rule = id
				} else {
					parent = id
				}
			}
			dropped[rule] = true
		}
		l := PackLeftOut{RuleID: rule, NeedsID: parent}
		if rule == 0 || slices.Contains(r.rec.LeftOut, l) {
			continue
		}
		r.rec.LeftOut = append(r.rec.LeftOut, l)
		if needs[rule] == nil {
			order = append(order, rule)
		}
		needs[rule] = append(needs[rule], strconv.Itoa(parent))
	}
	for _, rule := range order {
		list := strings.Join(needs[rule], " and ")
		msg := fmt.Sprintf("Wazuh leaves out rule %d: it hangs on Wazuh's rule %s, which this manager doesn't have.", rule, list)
		if !dropped[rule] {
			msg = fmt.Sprintf("Rule %d answers without Wazuh's rule %s, which this manager doesn't have; it still hangs on its other rules.", rule, list)
		}
		r.add(PackStage{ID: PackStageWarnings, Subject: strconv.Itoa(rule), State: StateWarning, Message: msg})
	}
}

// checkServers reads the manager's neodesk-servers and names the entries
// that can never match a session's server: the device decoder hands the
// rules the host as the app writes it (lower case, an IPv6 address in its
// short form) and a CDB lookup compares exactly. It only warns; a list it
// can't read is left unchecked.
func (r *packRun) checkServers(name string) {
	data, found, err := r.cl.ReadFile(r.ctx, FileLists, name)
	if err != nil || !found {
		return
	}
	for _, e := range neverMatching(string(data)) {
		e.List = ListName(name)
		r.rec.ListWarnings = append(r.rec.ListWarnings, e)
		r.add(PackStage{ID: PackStageUpload, Subject: e.List + " " + e.Entry, State: StateWarning,
			Message: fmt.Sprintf("The entry %s in %s never matches a session's server: write it as %s.", e.Entry, e.List, e.Write)})
	}
}

// neverMatching are the keys of a CDB list's text that differ from how
// the app writes a host: with an upper-case letter, or an IPv6 address
// not in its short lower-case form. The line neodesk:maintained is the
// list's mark, not a host.
func neverMatching(text string) []PackListEntry {
	var out []PackListEntry
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var key string
		if rest, ok := strings.CutPrefix(line, `"`); ok {
			key, _, _ = strings.Cut(rest, `"`)
		} else {
			key, _, _ = strings.Cut(line, ":")
		}
		if key == "neodesk" {
			continue
		}
		if a, err := netip.ParseAddr(key); err == nil && a.Is6() {
			if short := a.String(); short != key {
				out = append(out, PackListEntry{Entry: key, Write: short})
			}
			continue
		}
		if lower := strings.ToLower(key); lower != key {
			out = append(out, PackListEntry{Entry: key, Write: lower})
		}
	}
	return out
}

func (r *packRun) confirm(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if at.After(r.confirmed) {
		r.confirmed = at
	}
}

// canMutate reports whether a change of the manager may go out now.
func (r *packRun) canMutate() bool {
	if r.lost.Load() {
		return false
	}
	r.mu.Lock()
	since := time.Since(r.confirmed)
	r.mu.Unlock()
	if hook := r.s.pausedFor; hook != nil {
		since += hook()
	}
	return since+r.t.request <= r.t.lease
}

// mutation is the context of one request that changes the manager: its
// own timeout, inside the lease. errFenced when it may not go out.
func (r *packRun) mutation() (context.Context, context.CancelFunc, error) {
	if hook := r.s.beforeMutation; hook != nil {
		hook()
	}
	if !r.canMutate() {
		return nil, nil, errFenced
	}
	ctx, cancel := context.WithTimeout(r.alive, r.t.request)
	return ctx, cancel, nil
}

// crash stops the run here when a test asks for it: no cleanup, the
// lease and the claim are left to run out.
func (r *packRun) crash(point string) {
	if r.s.crashAt == point {
		r.gone = true
		runtime.Goexit()
	}
}

// leave hands the rest of the run to the recovery job: the run could not
// confirm its lease, so it neither sends nor writes anything more.
func (r *packRun) leave() {
	r.gone = true
}

// add appends a stage; a new stage is saved for the status.
func (r *packRun) add(st PackStage) {
	r.rec.Stages = append(r.rec.Stages, st)
	if r.rec.Stage != st.ID {
		r.rec.Stage = st.ID
		r.progress()
	}
}

// at marks the stage a step that takes a while is in, for the status.
func (r *packRun) at(id string) {
	if r.rec.Stage != id {
		r.rec.Stage = id
		r.progress()
	}
}

// progress saves the run's record in work. A lost lease stops the run.
func (r *packRun) progress() {
	if r.lost.Load() {
		return
	}
	r.rec.Requests = int(r.cl.api.sent.Load())
	ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
	defer cancel()
	if err := savePackRun(ctx, r.s.o.DB, r.c.ID, r.rec); errors.Is(err, ErrChanged) {
		r.lose()
	}
}

func (r *packRun) lose() {
	r.lost.Store(true)
	r.kill()
}

// keepLease renews the lease until stop. A renewal that the database
// confirms moves the confirmation on; one another holder refused ends the
// run's work and every context inside alive; one that failed otherwise
// moves nothing, so the run stops sending changes once its last
// confirmation is too old (see packTiming).
func (r *packRun) keepLease() (stop func()) {
	done := make(chan struct{})
	var once atomic.Bool
	go func() {
		t := time.NewTicker(r.t.renew)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-r.alive.Done():
				return
			case <-t.C:
				at := time.Now()
				ctx, cancel := context.WithTimeout(r.alive, r.t.renewTimeout)
				var err error
				if hook := r.s.renewFails; hook != nil && hook() {
					err = errors.New("the database didn't answer (test)")
				} else {
					err = renewPackLease(ctx, r.s.o.DB, r.rec.Lease, r.t.lease)
				}
				cancel()
				switch {
				case err == nil:
					r.confirm(at)
				case errors.Is(err, ErrChanged):
					r.lose()
					return
				}
			}
		}
	}()
	return func() {
		if once.CompareAndSwap(false, true) {
			close(done)
		}
	}
}

// waitOutRateLimit waits until a rate limit Wazuh set for the
// connection has ended, so the window for putting files back starts with
// requests that can go out.
func (r *packRun) waitOutRateLimit() {
	until := r.cl.api.bucket.closedUntil()
	if d := time.Until(until); d > 0 {
		r.add(PackStage{ID: PackStageRestore, State: StateWaiting, Message: "Wazuh refused requests for a while; NeoDesk waits until it takes them again."})
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.alive.Done():
		}
	}
}

// newRun makes the run of a connection with its client, record and lease
// token; confirmed is when the lease was taken.
func (s *Service) newRun(parent context.Context, c *Connection, cl *v4, rec *runInWork, confirmed time.Time) *packRun {
	alive, kill := context.WithCancel(context.WithoutCancel(parent))
	work, stop := context.WithTimeout(alive, s.timing.work)
	return &packRun{s: s, c: c, cl: cl, rec: rec, t: s.timing, alive: alive, kill: kill, ctx: work, stop: stop,
		start: s.o.Now(), confirmed: confirmed}
}

// StartPackInstall starts an install or update of the content pack this
// server ships on the connection's Wazuh, at the connection's rule id
// base, and answers the run as it starts: it works in the server, and
// the pack's status follows it. See the package doc for its stages.
func (s *Service) StartPackInstall(ctx context.Context, id string, who RunActor) (*PackRun, error) {
	return s.startPack(ctx, id, OpInstall, who)
}

// StartPackUninstall starts the removal of the pack's rule and decoder
// files from the connection's Wazuh. Lists stay.
func (s *Service) StartPackUninstall(ctx context.Context, id string, who RunActor) (*PackRun, error) {
	return s.startPack(ctx, id, OpUninstall, who)
}

// startPack takes the installation's lease and the connection's claim,
// checks that no run on any connection left files to put back or an
// audit entry to write, saves the run as running and starts it.
func (s *Service) startPack(ctx context.Context, id, op string, who RunActor) (*PackRun, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	if s.orgMissing(ctx, c) {
		return nil, errOrgGone
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	confirmed := time.Now()
	ok, err := acquirePackLease(ctx, s.o.DB, token, id, s.timing.lease, s.timing.margin)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrPackBusy
	}
	letGo := func(claimed bool) {
		tail, end := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer end()
		if claimed {
			releaseSetup(tail, s.o.DB, id, token)
		}
		releasePackLease(tail, s.o.DB, token)
	}
	// Under the lease no run can leave a snapshot meanwhile: one on any
	// connection, also another connection to the same manager, waits for
	// the recovery job first
	all, err := listConnections(ctx, s.o.DB)
	if err != nil {
		letGo(false)
		return nil, err
	}
	for _, o := range all {
		if packInWork(o) || auditOwed(o) {
			letGo(false)
			return nil, ErrPackBusy
		}
	}
	// One connection of a manager installs the pack (shared.go)
	if elsewhere, err := s.packElsewhere(ctx, c); err != nil || elsewhere {
		letGo(false)
		if err == nil {
			err = ErrPackElsewhere
		}
		return nil, err
	}
	if err := claimSetup(ctx, s.o.DB, id, token, s.timing.claim()); err != nil {
		letGo(false)
		return nil, ErrBusy
	}
	// The connection as the claim found it
	if c, err = loadConnection(ctx, s.o.DB, id); err != nil {
		letGo(true)
		return nil, err
	}
	cl, err := s.privateClient(c)
	if err != nil {
		letGo(true)
		return nil, err
	}
	runID, err := newToken()
	if err != nil {
		letGo(true)
		return nil, err
	}
	rec := &runInWork{ID: runID[:16], Operation: op, Stage: "start", By: who.Name, StartedAt: httpx.MilliTimeOf(s.o.Now()),
		Stages: []PackStage{}, ToRestore: []string{}, Actor: who, Lease: token}
	if err := savePackRun(ctx, s.o.DB, id, rec); err != nil {
		letGo(true)
		return nil, err
	}
	r := s.newRun(ctx, c, cl, rec, confirmed)
	answer := (&runRecord{runInWork: *rec}).view(false)
	s.runs.Add(1)
	go r.main(func() { letGo(true) })
	return &answer, nil
}

// main is the run in the server.
func (r *packRun) main(letGo func()) {
	defer r.s.runs.Done()
	keep := r.keepLease()
	defer func() {
		keep()
		r.stop()
		r.kill()
		if r.gone {
			return
		}
		if p := recover(); p != nil {
			// A run that broke: its snapshot and record stay for the
			// recovery job, the lease goes so the job can start
			letGo()
			panic(p)
		}
		letGo()
	}()
	if r.rec.Operation == OpUninstall {
		r.uninstall()
		return
	}
	r.install()
}
