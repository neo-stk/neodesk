package wazuh

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// ErrPackBusy is a run refused because another run of the content pack
// works now, on any connection of this NeoDesk, or one left files to put
// back or an audit entry to write.
var ErrPackBusy = errors.New("wazuh: another run of the content pack works now, or one that stopped half way waits to be restored")

// RestartCommand is what the admin runs on the manager (on every node of
// a cluster) to load a change on Wazuh before 4.13. NeoDesk never
// restarts a manager.
const RestartCommand = "systemctl restart wazuh-manager"

// setPackSource replaces how the installer builds the pack for a base;
// nil goes back to pack.Generate. Tests use it for a broken pack.
func (s *Service) setPackSource(fn func(base int) (*pack.Pack, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.packSource = fn
	s.packs = map[int]*pack.Pack{}
}

// packOf is the pack this server ships, built for a base.
func (s *Service) packOf(base int) (*pack.Pack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.packs[base]; p != nil {
		return p, nil
	}
	gen := s.packSource
	if gen == nil {
		gen = func(base int) (*pack.Pack, error) { return pack.Generate(pack.Options{Base: base}) }
	}
	p, err := gen(base)
	if err != nil {
		return nil, err
	}
	s.packs[base] = p
	return p, nil
}

// ---- the files on the manager

// Who a file under one of the pack's names belongs to, as a run and the
// status see it. A rule or decoder file is NeoDesk's by its name and the
// generator's header; a list is always the admin's.
const (
	OwnerNone    = "absent"
	OwnerNeoDesk = "neodesk"
	OwnerOther   = "other"
	OwnerAdmin   = "admin"
)

// text is a file as Wazuh's API gives it back: its API reads files in
// Python's text mode, which turns CRLF into LF.
func text(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }

// headerBase reads the first rule id from the header of a pack file
// ("Rule ids 117000 to 118999."); 0 when the header has none.
var headerBase = regexp.MustCompile(`(?m)^\s*Rule ids (\d+) to \d+\.`)

// ownerOf says whose a rule or decoder file under one of the pack's names
// is, and the base its header names.
func ownerOf(name string, data []byte, found bool) (string, int) {
	if !found {
		return OwnerNone, 0
	}
	t := strings.TrimLeft(strings.TrimPrefix(text(data), "\uFEFF"), " \t\n")
	if !pack.Ours(name, []byte(t)) {
		return OwnerOther, 0
	}
	head := t
	if len(head) > 2000 {
		head = head[:2000]
	}
	base := 0
	if m := headerBase.FindStringSubmatch(head); m != nil {
		base, _ = strconv.Atoi(m[1])
	}
	return OwnerNeoDesk, base
}

// packTarget is one rule or decoder file under a pack name: what the
// manager has, what the run does with it, and why.
type packTarget struct {
	name    string
	kind    FileKind
	present bool
	data    []byte
	owner   string
	// next is what the run writes; nil writes nothing. remove deletes
	// the file. keep: the file stays as it is and is the pack's.
	next   []byte
	remove bool
	keep   bool
	// needs are the lists a rule file uses
	needs []string
}

// kindOrder is the order of uploads: decoders before the rules that name
// them. Removals go the other way.
var kindOrder = map[FileKind]int{FileDecoders: 0, FileLists: 1, FileRules: 2}

func sortTargets(ts []*packTarget, reverse bool) {
	sort.SliceStable(ts, func(i, j int) bool {
		a, b := kindOrder[ts[i].kind], kindOrder[ts[j].kind]
		if reverse {
			return a > b
		}
		return a < b
	})
}

// ---- writes

// write uploads a file (overwriting one that is there) or deletes it.
func (r *packRun) write(t *packTarget) error {
	ctx, cancel, err := r.mutation()
	if err != nil {
		return err
	}
	defer cancel()
	if t.remove {
		_, err = r.cl.DeleteFile(ctx, t.kind, t.name)
	} else {
		err = r.cl.PutFile(ctx, t.kind, t.name, t.next, t.present)
	}
	r.lastWrite = r.s.o.Now()
	return err
}

// saveSnap saves the snapshot of the files the run writes, sealed, with
// the run in one write, before the first write to the manager.
func (r *packRun) saveSnap(targets []*packTarget) bool {
	snap := []snapFile{}
	for _, t := range targets {
		if t.next != nil || t.remove {
			f := snapFile{Name: t.name, Kind: t.kind, Present: t.present}
			if t.present {
				f.Text = text(t.data)
			}
			snap = append(snap, f)
		}
	}
	sealed, err := r.s.sealSnapshot(r.c, snap)
	if err == nil {
		r.rec.Stage = PackStageSnapshot
		ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
		err = saveSnapshot(ctx, r.s.o.DB, r.c.ID, r.rec, sealed)
		cancel()
	}
	if err != nil {
		r.fail(PackStageSnapshot, "", "NeoDesk could not keep the files of before, so it changed nothing", err)
		r.rec.Error = "NeoDesk could not save its record; nothing was changed."
		return false
	}
	r.snap = snap
	r.add(PackStage{ID: PackStageSnapshot, State: StateOK, Message: filesSentence("NeoDesk keeps the %s as %s, sealed, until the run ends.", len(snap), "it was", "they were")})
	return true
}

// readBack reads each uploaded file again and compares it with what was
// sent, as Wazuh's API gives text back.
func (r *packRun) readBack(targets []*packTarget) bool {
	r.at(PackStageReadBack)
	n := 0
	for _, t := range targets {
		if t.next == nil {
			continue
		}
		n++
		data, found, err := r.cl.ReadFile(r.ctx, t.kind, t.name)
		switch {
		case err != nil:
			r.fail(PackStageReadBack, t.name, "NeoDesk could not read the file back", err)
			return false
		case !found || text(data) != text(t.next):
			r.add(PackStage{ID: PackStageReadBack, Subject: t.name, State: StateFailed, Message: "The manager doesn't have the file as NeoDesk sent it."})
			return false
		}
	}
	if n > 0 {
		r.add(PackStage{ID: PackStageReadBack, State: StateOK, Message: filesSentence("The manager has the %s as NeoDesk sent %s.", n, "it", "them")})
	}
	return true
}

// validate checks the configuration and the ruleset as they are on disk.
func (r *packRun) validate(with string) bool {
	r.at(PackStageValidate)
	val, err := r.cl.Validate(r.ctx)
	if err != nil {
		r.fail(PackStageValidate, "", "NeoDesk could not check the configuration", err)
		return false
	}
	if !val.OK {
		r.validationStages(PackStageValidate, val, "The configuration doesn't load "+with)
		return false
	}
	r.add(PackStage{ID: PackStageValidate, State: StateOK, Message: "The configuration and the ruleset load " + with + "."})
	return true
}

// load has analysisd run the files on disk: a reload from Wazuh 4.13 on,
// judged by its answer (Wazuh answers error 1914 when it fails) and the
// warnings it gives. Before 4.13 the run ends restart_needed: the admin
// restarts the manager. On a cluster it ends so on every version
// (loadOnCluster). It reports whether the reload went well, and
// restart when the change waits for the admin.
func (r *packRun) load(before map[string]int) (ok, restart bool) {
	if r.onCluster() {
		r.loadOnCluster()
		return true, true
	}
	if !r.cl.CanReload(r.info.Version) {
		r.out.restartNeeded = true
		r.add(PackStage{ID: PackStageLoad, State: StateWaiting, Message: fmt.Sprintf(
			"Wazuh %s loads changed rules only when it restarts, and NeoDesk never restarts a manager. Run %s on the manager (or restart its container); until then it runs the rules of before. The pack's status shows when analysisd started with the new files.",
			r.info.Version, RestartCommand)})
		return true, true
	}
	r.at(PackStageLoad)
	ctx, cancel, err := r.mutation()
	var rl *Reload
	if err == nil {
		r.reloaded = true
		rl, err = r.cl.Reload(ctx)
		cancel()
	}
	r.crash(crashReloaded)
	if err != nil {
		r.failLog(PackStageLoad, "", "analysisd could not reload the rules", err)
		return false, false
	}
	if added := newWarnings(before, rl.Warnings, r.rec.Base); len(added) > 0 {
		r.add(PackStage{ID: PackStageLoad, State: StateFailed, Warnings: added,
			Message: "analysisd reloaded and drops or skips rules it didn't before: " + warningSentences(added)})
		return false, false
	}
	r.add(PackStage{ID: PackStageLoad, State: StateOK, Message: "analysisd reloaded the rules and decoders."})
	return true, false
}

// pendingRestart is the state's change that waits for a restart after a
// run that wrote on Wazuh before 4.13.
func (r *packRun) pendingRestart() *PendingRestart {
	return &PendingRestart{Operation: r.rec.Operation, RunID: r.rec.ID, LastWriteMS: r.lastWrite.UnixMilli(), Command: RestartCommand,
		Nodes: r.nodes, Synced: r.synced, Started: r.started, Logged: r.logged}
}

// loadedSince reports whether analysisd started after ms (a restart since
// the change was written), by its start time.
func loadedSince(ctx context.Context, cl *v4, ms int64) (bool, error) {
	started, err := cl.AnalysisdStarted(ctx)
	if err != nil {
		return false, err
	}
	at, err := time.Parse(time.RFC3339, started)
	if err != nil {
		return false, err
	}
	return at.UnixMilli() > ms, nil
}

// ---- install

// installTargets reads every rule and decoder file under the pack's
// names, and those of an older pack NeoDesk installed, and decides what
// the install does with each.
func (r *packRun) installTargets(p *pack.Pack) ([]*packTarget, bool) {
	byName := map[string]*packTarget{}
	var targets []*packTarget
	for _, f := range p.Files {
		kind, ok := fileKindOfDir(f.Dir)
		if !ok || kind == FileLists {
			if f.Dir != "" && !ok {
				r.add(PackStage{ID: PackStageRead, Subject: f.Name, State: StateFailed,
					Message: "The pack has a file for " + f.Dir + ", which this NeoDesk can't install."})
				r.rec.Error = "The pack has a file this NeoDesk can't install."
				return nil, false
			}
			continue
		}
		t := &packTarget{name: f.Name, kind: kind, next: f.Data}
		if kind == FileRules {
			t.needs = neededLists(f.Data)
		}
		byName[f.Name] = t
		targets = append(targets, t)
	}
	if in := r.c.Pack.Installed; in != nil {
		for _, f := range in.Files {
			if byName[f.Name] == nil && f.Kind != FileLists {
				t := &packTarget{name: f.Name, kind: f.Kind}
				byName[f.Name] = t
				targets = append(targets, t)
			}
		}
	}
	var refused []string
	for _, t := range targets {
		data, found, err := r.cl.ReadFile(r.ctx, t.kind, t.name)
		if err != nil {
			r.fail(PackStageRead, t.name, "NeoDesk could not read the file", err)
			r.rec.Error = "NeoDesk could not read what the manager has under the pack's names."
			return nil, false
		}
		t.present, t.data = found, data
		owner, base := ownerOf(t.name, data, found)
		t.owner = owner
		switch {
		case owner == OwnerOther:
			refused = append(refused, t.name)
			t.next = nil
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateFailed, Message: "The manager has a file of this name without the pack's header: " +
				"it isn't NeoDesk's, and NeoDesk doesn't touch it. Move it to a name of your own, then install again."})
		case owner == OwnerNeoDesk && base != 0 && base != r.c.PackBase:
			refused = append(refused, t.name)
			t.next = nil
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateFailed, Message: fmt.Sprintf(
				"The pack on the manager has rule ids from %d, the connection from %d: remove it first, or set the connection's rule id base to %d.", base, r.c.PackBase, base)})
		case t.next == nil && owner == OwnerNeoDesk:
			t.remove = true
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateOK, Message: "A file of an older pack; the new pack has none, so NeoDesk removes it."})
		case t.next == nil:
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateOK, Message: "A file of an older pack, not on the manager any more."})
		case !found:
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateOK, Message: "Not on the manager."})
		case text(data) == text(t.next):
			t.next, t.keep = nil, true
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateOK, Message: "The manager has this file of the pack already."})
		default:
			r.add(PackStage{ID: PackStageRead, Subject: t.name, State: StateOK, Message: "A file of the pack in another version, or edited: NeoDesk replaces it, and edits in it are lost."})
		}
	}
	if len(refused) > 0 {
		r.rec.Error = "The manager has files under the pack's names that NeoDesk doesn't replace: " + strings.Join(refused, ", ") + "."
		return nil, false
	}
	return targets, true
}

// listsNeeded are the lists the pack's rules use, sorted.
func listsNeeded(targets []*packTarget) []string {
	var need []string
	for _, t := range targets {
		for _, n := range t.needs {
			if !slices.Contains(need, n) {
				need = append(need, n)
			}
		}
	}
	sort.Strings(need)
	return need
}

// declared checks which of need, the lists the pack's rules use, the manager
// declares. A rule file that uses an undeclared list is left out, and one
// the manager has already stays as it is; the stage names the lines the
// admin adds. It answers the files left out and the lists missing.
func (r *packRun) declared(targets []*packTarget, need []string) (left, missing []string, ok bool) {
	if len(need) == 0 {
		return nil, nil, true
	}
	r.at(PackStageDeclare)
	lists, err := r.cl.DeclaredLists(r.ctx)
	if err != nil {
		r.fail(PackStageDeclare, "", "NeoDesk could not read which lists the manager declares", err)
		r.rec.Error = "NeoDesk could not read which lists the manager declares."
		return nil, nil, false
	}
	gone := map[string]bool{}
	for _, n := range need {
		if !slices.Contains(lists, n) {
			gone[n] = true
		}
	}
	if len(gone) == 0 {
		r.add(PackStage{ID: PackStageDeclare, State: StateOK, Message: fmt.Sprintf("The manager declares the %s the pack's rules use.", englishCount(len(need), "list", "lists"))})
		return nil, nil, true
	}
	for _, t := range targets {
		for _, n := range t.needs {
			if gone[n] {
				left = append(left, t.name)
				if t.next != nil && t.present {
					// The manager's file stays as it is
					t.keep = true
				}
				t.next = nil
				break
			}
		}
	}
	var lines []string
	for _, n := range need {
		if gone[n] {
			missing = append(missing, n)
			lines = append(lines, "<list>etc/lists/"+n+"</list>")
		}
	}
	place := "the <ruleset> section of the manager's /var/ossec/etc/ossec.conf"
	msg := fmt.Sprintf("Wazuh loads a list only when its configuration declares it. Add %s to %s, then install again: that install completes the pack.",
		strings.Join(lines, " "), place)
	if len(left) > 0 {
		msg = "Left out or left as they are for now: " + strings.Join(left, ", ") + ". " + msg
	}
	r.add(PackStage{ID: PackStageDeclare, State: StateWaiting, Message: msg})
	return left, missing, true
}

// createLists uploads the pack's lists where the manager has none, with
// an upload that doesn't overwrite: a list of that name, whatever it
// holds, is the admin's and stays. It reports whether it created any.
func (r *packRun) createLists(p *pack.Pack) (created bool, ok bool) {
	r.at(PackStageUpload)
	for _, f := range p.Files {
		if kind, k := fileKindOfDir(f.Dir); !k || kind != FileLists {
			continue
		}
		ctx, cancel, err := r.mutation()
		if err == nil {
			err = r.cl.PutFile(ctx, FileLists, f.Name, f.Data, false)
			cancel()
		}
		switch {
		case failedWith(err, v4FileExists):
			r.add(PackStage{ID: PackStageUpload, Subject: f.Name, State: StateSkipped, Message: "The manager has a list of this name: it is the admin's, and NeoDesk leaves it as it is."})
			if ListName(f.Name) == catalogue.ListServers {
				r.checkServers(f.Name)
			}
		case err != nil:
			r.failLog(PackStageUpload, f.Name, "Wazuh refused the list", err)
			return created, false
		default:
			created = true
			r.lastWrite = r.s.o.Now()
			r.add(PackStage{ID: PackStageUpload, Subject: f.Name, State: StateOK, Message: "Created: the manager had no list of this name. It is the admin's from now on; NeoDesk never changes or removes it."})
		}
	}
	return created, true
}

func (r *packRun) install() {
	if !r.readInfo() {
		r.finish(PackFailed, r.c.Pack)
		return
	}
	v := r.info.Version
	minV, _ := ParseVersion(pack.MinWazuh)
	below, _ := ParseVersion(pack.BelowWazuh)
	switch {
	case !v.AtLeast(minV):
		msg := fmt.Sprintf("Wazuh %s is older than the pack needs (%s).", v, pack.MinWazuh)
		r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: msg})
		r.refuse(msg)
		return
	case v.AtLeast(below):
		msg := fmt.Sprintf("Wazuh %s has no XML rules; this pack is for Wazuh 4.x.", v)
		r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: msg})
		r.refuse(msg)
		return
	}
	base := r.c.PackBase
	if in := r.c.Pack.Installed; in != nil && in.Base != base {
		r.add(PackStage{ID: PackStageVersion, State: StateFailed, Message: fmt.Sprintf(
			"The installed pack's rule ids start at %d, the connection's at %d: remove the installed pack first, or set the connection's rule id base to %d.", in.Base, base, in.Base)})
		r.refuse("The installed pack has another rule id base.")
		return
	}
	p, err := r.s.packOf(base)
	if err != nil {
		r.fail(PackStageVersion, "", "The pack doesn't build", err)
		r.refuse("The pack doesn't build.")
		return
	}
	r.rec.Version, r.rec.Base = p.Version, p.Base
	checks, err := spotChecks(p)
	if err != nil {
		r.fail(PackStageVersion, "", "The pack's checks can't be read", err)
		r.refuse("The pack's checks can't be read.")
		return
	}
	how := "reloads changed rules without a restart"
	switch {
	case r.onCluster():
		how = "runs as a cluster, whose nodes each load changed rules when the admin reloads or restarts them"
	case !r.cl.CanReload(v):
		how = "loads changed rules only when the admin restarts the manager"
	}
	r.add(PackStage{ID: PackStageVersion, State: StateOK, Message: fmt.Sprintf("Wazuh %s takes pack version %d; it %s.", v, p.Version, how)})

	r.at(PackStageRead)
	if !r.filesAllowed(p) {
		return
	}
	targets, ok := r.installTargets(p)
	if !ok {
		r.refuse("")
		return
	}
	need := listsNeeded(targets)
	left, missing, ok := r.declared(targets, need)
	if !ok {
		r.finish(PackFailed, r.c.Pack)
		return
	}
	workers := r.workersDeclare(need)
	sortTargets(targets, false)
	target := &InstalledPack{Version: p.Version, SHA256: p.SHA256, Base: p.Base, Partial: left, Missing: missing, WorkersMissing: workers}
	files := false
	for _, t := range targets {
		switch {
		case t.next != nil:
			target.Files = append(target.Files, PackFile{Name: t.name, Kind: t.kind})
			files = true
		case t.remove:
			files = true
		case t.keep:
			target.Files = append(target.Files, PackFile{Name: t.name, Kind: t.kind})
		}
	}
	result := PackInstalled
	if len(left) > 0 {
		result = PackPartial
	}
	r.at(PackStageBaseline)
	before, ok := r.baseline(checks[0].event())
	if !ok {
		r.refuse("")
		return
	}
	if !r.reloadAllowed() {
		return
	}

	// The snapshot of the files the run replaces or removes, then the
	// writes: lists where none is, decoders, rules, then the files of an
	// older pack
	if !r.saveSnap(targets) {
		r.finish(PackFailed, r.c.Pack)
		return
	}
	r.crash(crashSnapshot)
	created, ok := r.createLists(p)
	if !ok {
		r.failed("Wazuh refused a list of the pack.", PackFailed)
		return
	}
	wrote := 0
	for _, t := range targets {
		if t.next == nil {
			if t.keep {
				r.add(PackStage{ID: PackStageUpload, Subject: t.name, State: StateSkipped, Message: "Unchanged."})
			}
			continue
		}
		if wrote == 1 {
			r.crash(crashBetween)
		}
		if err := r.write(t); err != nil {
			r.failLog(PackStageUpload, t.name, "Wazuh refused the file", err)
			r.failed("Wazuh refused a file of the pack.", PackFailed)
			return
		}
		wrote++
		r.add(PackStage{ID: PackStageUpload, Subject: t.name, State: StateOK, Message: fmt.Sprintf("Uploaded (%d bytes).", len(t.next))})
	}
	for i := len(targets) - 1; i >= 0; i-- {
		t := targets[i]
		if !t.remove {
			continue
		}
		if wrote == 1 {
			r.crash(crashBetween)
		}
		if err := r.write(t); err != nil {
			r.fail(PackStageRemove, t.name, "NeoDesk could not remove the file of the older pack", err)
			r.failed("NeoDesk could not remove a file of the older pack.", PackFailed)
			return
		}
		wrote++
		r.add(PackStage{ID: PackStageRemove, Subject: t.name, State: StateOK, Message: "Removed: the new pack has no such file."})
	}
	r.crash(crashWritten)
	if files && !r.readBack(targets) {
		r.failed("The manager doesn't have the files as NeoDesk sent them.", PackFailed)
		return
	}
	changed := files || created
	if changed && !r.validate("with the new files") {
		r.failed("Wazuh's configuration doesn't load with the new files.", PackFailed)
		return
	}
	// The check runs also when nothing changed: it confirms the files on
	// the manager raise the pack's rules before NeoDesk says so
	if !r.check(checks, base, before) {
		r.failed("The pack's files don't raise the rules the pack expects.", PackFailed)
		return
	}
	state := PackState{Installed: target, Restart: r.c.Pack.Restart}
	if !changed {
		if in := r.c.Pack.Installed; in != nil && in.SHA256 == target.SHA256 {
			target.InstalledMS, target.InstalledBy = in.InstalledMS, in.InstalledBy
		} else {
			target.InstalledMS, target.InstalledBy = r.s.o.Now().UnixMilli(), r.rec.By
		}
		r.add(PackStage{ID: PackStageLoad, State: StateSkipped, Message: "Nothing changed on the manager."})
		if result == PackInstalled {
			result = PackUnchanged
		}
		// A change of before that waits for a restart still waits, until
		// analysisd started after it
		if w := state.Restart; w != nil {
			if loaded, _ := changeLoaded(r.ctx, r.cl, w); loaded == "loaded" {
				state.Restart = nil
			} else {
				r.out.restartNeeded = true
				result = PackRestartNeeded
			}
		}
		r.finish(result, state)
		return
	}
	target.InstalledMS, target.InstalledBy = r.s.o.Now().UnixMilli(), r.rec.By
	ok, restart := r.load(before)
	if !ok {
		r.failed("The manager could not load the new files.", PackFailed)
		return
	}
	state.Restart = nil
	if restart {
		state.Restart = r.pendingRestart()
		result = PackRestartNeeded
	}
	r.finish(result, state)
}

// ---- uninstall

// uninstall removes the pack's rule and decoder files: those NeoDesk
// recorded and those under the shipped pack's names that carry the
// pack's header. Lists stay, named with their <list> lines. It refuses
// and puts the files back when the configuration doesn't load without
// them or Wazuh would drop a rule of the site that hangs on one of the
// pack's (new warnings 7617, 7619, 7616).
func (r *packRun) uninstall() {
	if !r.readInfo() {
		r.finish(PackFailed, r.c.Pack)
		return
	}
	r.add(PackStage{ID: PackStageVersion, State: StateOK, Message: "Wazuh " + r.info.Version.String() + "."})
	in := r.c.Pack.Installed
	if in != nil {
		r.rec.Version, r.rec.Base = in.Version, in.Base
	}
	names := map[string]FileKind{}
	var order []string
	add := func(name string, kind FileKind) {
		if _, ok := names[name]; !ok && kind != FileLists {
			names[name] = kind
			order = append(order, name)
		}
	}
	if in != nil {
		for _, f := range in.Files {
			add(f.Name, f.Kind)
		}
	}
	var lists []string
	if p, err := r.s.packOf(r.c.PackBase); err == nil {
		for _, f := range p.Files {
			if kind, ok := fileKindOfDir(f.Dir); ok {
				if kind == FileLists {
					lists = append(lists, ListName(f.Name))
				}
				add(f.Name, kind)
			}
		}
	}
	r.at(PackStageRead)
	var targets []*packTarget
	var foreign []string
	for _, name := range order {
		t := &packTarget{name: name, kind: names[name]}
		data, found, err := r.cl.ReadFile(r.ctx, t.kind, name)
		if err != nil {
			r.fail(PackStageRead, name, "NeoDesk could not read the file", err)
			r.rec.Error = "NeoDesk could not read the pack's files."
			r.finish(PackFailed, r.c.Pack)
			return
		}
		t.present, t.data = found, data
		owner, _ := ownerOf(name, data, found)
		switch owner {
		case OwnerNone:
			r.add(PackStage{ID: PackStageRead, Subject: name, State: StateOK, Message: "Not on the manager."})
		case OwnerOther:
			foreign = append(foreign, name)
			r.add(PackStage{ID: PackStageRead, Subject: name, State: StateFailed, Message: "A file of this name without the pack's header: it isn't NeoDesk's. NeoDesk removes nothing while it stands under a name of the pack: move it to a name of your own."})
		default:
			t.remove = true
			targets = append(targets, t)
			r.add(PackStage{ID: PackStageRead, Subject: name, State: StateOK, Message: "A file of the pack; it is removed."})
		}
	}
	if len(foreign) > 0 {
		r.refuse("The manager has files under the pack's names without the pack's header: " + strings.Join(foreign, ", ") + ". NeoDesk removed nothing.")
		return
	}
	r.listsStay(lists)
	sortTargets(targets, true)
	state := PackState{Restart: r.c.Pack.Restart}
	if len(targets) == 0 {
		r.add(PackStage{ID: PackStageRemove, State: StateSkipped, Message: "The manager has no rule or decoder file of the pack."})
		r.finish(PackRemoved, state)
		return
	}
	r.at(PackStageBaseline)
	before, ok := r.baseline(probe)
	if !ok {
		r.refuse("")
		return
	}
	if !r.reloadAllowed() {
		return
	}
	if !r.saveSnap(targets) {
		r.finish(PackFailed, r.c.Pack)
		return
	}
	r.crash(crashSnapshot)
	r.at(PackStageRemove)
	for i, t := range targets {
		if i == 1 {
			r.crash(crashBetween)
		}
		if err := r.write(t); err != nil {
			r.fail(PackStageRemove, t.name, "NeoDesk could not remove the file", err)
			r.failed("NeoDesk could not remove a file of the pack.", PackFailed)
			return
		}
		r.add(PackStage{ID: PackStageRemove, Subject: t.name, State: StateOK, Message: "Removed."})
	}
	r.crash(crashWritten)
	if !r.validate("without the pack") {
		r.failed("Wazuh's configuration doesn't load without the pack: a rule or decoder of the site uses one of the pack's. Change it first.", PackRefused)
		return
	}
	warnings, broken, err := r.session(probe)
	switch {
	case err != nil:
		r.fail(PackStageWarnings, "", "NeoDesk could not start a logtest session", err)
		r.failed("NeoDesk could not read Wazuh's warnings without the pack.", PackFailed)
		return
	case broken:
		r.add(PackStage{ID: PackStageWarnings, State: StateFailed, Warnings: warnings,
			Message: "Wazuh's ruleset doesn't load without the pack. The reason is in the manager's log (/var/ossec/logs/ossec.log)."})
		r.failed("Wazuh's ruleset doesn't load without the pack.", PackRefused)
		return
	}
	if added := newWarnings(before, warnings, r.rec.Base); len(added) > 0 {
		r.add(PackStage{ID: PackStageWarnings, State: StateFailed, Warnings: added,
			Message: "Without the pack Wazuh drops rules of the site that hang on the pack's: " + warningSentences(added)})
		r.failed("Rules of the site hang on the pack's rules: change or remove them first.", PackRefused)
		return
	}
	r.add(PackStage{ID: PackStageWarnings, State: StateOK, Message: "No rule of the site hangs on the pack's."})
	ok, restart := r.load(before)
	if !ok {
		r.failed("The manager could not load the ruleset without the pack.", PackFailed)
		return
	}
	result := PackRemoved
	state.Restart = nil
	if restart {
		state.Restart = r.pendingRestart()
		result = PackRestartNeeded
	}
	r.finish(result, state)
}

// listsStay names the pack's lists, which a removal leaves, and the
// <list> lines of the manager's configuration that name them.
func (r *packRun) listsStay(lists []string) {
	if len(lists) == 0 {
		return
	}
	sort.Strings(lists)
	msg := "NeoDesk never removes a list: etc/lists/" + strings.Join(lists, ", etc/lists/") + " stay on the manager where they are."
	declared, err := r.cl.DeclaredLists(r.ctx)
	if err != nil {
		r.add(PackStage{ID: PackStageDeclare, State: StateWarning, Message: msg + " NeoDesk could not read which of them the configuration declares."})
		return
	}
	var lines []string
	for _, n := range lists {
		if slices.Contains(declared, n) {
			lines = append(lines, "<list>etc/lists/"+n+"</list>")
		}
	}
	sort.Strings(lines)
	if len(lines) > 0 {
		msg += " These lines of the <ruleset> section stay too: " + strings.Join(lines, " ") + "."
	}
	r.add(PackStage{ID: PackStageDeclare, State: StateWarning, Message: msg})
}
