package wazuh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The end of a run: one terminal write (packTiming, store.go), then the
// audit entry, once per run id.

// runOutcome is what a run knows about its end before the terminal
// write; it becomes the runEnd of that write.
type runOutcome struct {
	restartNeeded bool
	restored      bool
}

func (r *packRun) endOf(result string) runEnd {
	now := r.s.o.Now()
	e := runEnd{Result: result, EndedAt: httpx.MilliTimeOf(now), Seconds: now.Sub(r.start).Seconds(), Restored: r.out.restored}
	if r.out.restartNeeded {
		e.RestartNeeded, e.RestartCommand = true, RestartCommand
	}
	return e
}

// terminal is the terminal write: what the manager runs, the run with its
// end, and the snapshot dropped, at once.
func (r *packRun) terminal(st PackState, end runEnd) error {
	if r.lost.Load() {
		return ErrChanged
	}
	r.rec.Requests = int(r.cl.api.sent.Load())
	if r.s.failTerminal > 0 {
		r.s.failTerminal--
		return errors.New("the database refused the write (test)")
	}
	ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
	defer cancel()
	err := terminalWrite(ctx, r.s.o.DB, r.c.ID, st, r.rec, end)
	if err == nil && r.s.loseTerminalAnswer > 0 {
		r.s.loseTerminalAnswer--
		return errors.New("the database's answer was lost (test)")
	}
	return err
}

// committed reads the row back after a terminal write that reported an
// error: the write may have gone through and only its answer got lost.
func (r *packRun) committed() bool {
	ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
	defer cancel()
	c, err := loadConnection(ctx, r.s.o.DB, r.c.ID)
	return err == nil && c.PackRun != nil && c.PackRun.ID == r.rec.ID && c.PackRun.End != nil && c.PackSnapshot == ""
}

// finish ends a run with a result and the state the manager runs now,
// then writes its audit entry. A terminal write whose outcome is unknown
// is read back before anything else happens. When it didn't go through
// after the run wrote to the manager, the files of before go back and the
// run ends failed; when that write doesn't go through either, the
// snapshot stays for the recovery job.
func (r *packRun) finish(result string, st PackState) {
	end := r.endOf(result)
	err := r.terminal(st, end)
	if err != nil && !r.lost.Load() && r.committed() {
		err = nil
	}
	if err != nil && r.snap != nil && !r.lost.Load() {
		r.add(PackStage{ID: PackStageRecord, State: StateFailed, Message: "NeoDesk could not save the end of the run, so it puts the files of before back."})
		r.rec.Error = "NeoDesk could not save the end of the run, so it put the files of before back."
		if !r.canMutate() {
			r.leave()
			return
		}
		if !r.restore() {
			r.keep()
			return
		}
		r.out.restored = true
		end = r.endOf(PackFailed)
		if err = r.terminal(r.c.Pack, end); err != nil && r.committed() {
			err = nil
		}
	}
	if err != nil {
		// Nothing more can be saved: the record stays in work and the
		// recovery job ends it
		return
	}
	r.s.metrics.packRun(r.c.ID, r.rec.Operation, end.Result, r.out.restored)
	r.crash(crashTerminal)
	r.audit(end.Result)
}

// refuse ends a run that changed nothing.
func (r *packRun) refuse(msg string) {
	if msg != "" {
		r.rec.Error = msg
	}
	r.finish(PackRefused, r.c.Pack)
}

// failed ends a run that failed, after putting back the files of before
// when it wrote any. A run that can't confirm its lease leaves that to
// the recovery job.
func (r *packRun) failed(msg, result string) {
	r.rec.Error = msg
	if r.snap != nil {
		if !r.canMutate() {
			r.leave()
			return
		}
		if !r.restore() {
			r.keep()
			return
		}
		r.out.restored = true
	}
	r.finish(result, r.c.Pack)
}

// keep leaves a run whose files could not all be put back in work: its
// record says which files and since when, the snapshot stays, and the
// recovery job tries again every minute. The run is audited now, once.
func (r *packRun) keep() {
	if r.rec.RestoreSince == 0 {
		r.rec.RestoreSince = httpx.MilliTimeOf(r.s.o.Now())
	}
	if !strings.Contains(r.rec.Error, "by hand") {
		r.rec.Error = strings.TrimSpace(r.rec.Error + " NeoDesk could not put back every file of before; it keeps them and tries again every minute. Meanwhile, by hand: " +
			strings.Join(r.rec.ToRestore, "; ") + ".")
	}
	r.progress()
	r.audit(PackFailed)
}

// audit writes the run's audit entry as the person who started it, once
// per run id: a run whose entry is recorded (pack_audit) or found in the
// audit log is not audited again. The record of it is written after the
// entry; the recovery job writes an entry still owed.
func (r *packRun) audit(result string) {
	if r.lost.Load() {
		return
	}
	if r.c.PackAudit == r.rec.ID {
		return
	}
	run := r.rec.view(result, r.out)
	if !r.s.audited(r.alive, r.rec.ID) {
		details := runDetails(r.c, &run)
		var err error
		switch {
		case r.s.o.AuditAs == nil:
			err = errors.New("this NeoDesk writes no audit entries for the content pack")
		case r.rec.Operation == OpInstall && slices.Contains([]string{PackInstalled, PackPartial, PackUnchanged}, result):
			err = r.auditAs("wazuh_pack_installed", details)
		case result == PackRestartNeeded:
			err = r.auditAs("wazuh_pack_staged", details)
		case r.rec.Operation == OpInstall:
			err = r.auditAs("wazuh_pack_install_failed", details)
		case result == PackRemoved:
			err = r.auditAs("wazuh_pack_uninstalled", details)
		default:
			err = r.auditAs("wazuh_pack_uninstall_failed", details)
		}
		if err != nil {
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
	defer cancel()
	if saveAudited(ctx, r.s.o.DB, r.c.ID, r.rec.ID, r.rec.Lease) == nil {
		r.c.PackAudit = r.rec.ID
	}
}

// audited reports whether the audit log has the entry of a run already
// (an entry written just before NeoDesk stopped).
func (s *Service) audited(ctx context.Context, run string) bool {
	if s.o.AuditHas == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	has, err := s.o.AuditHas(ctx, runMark(run))
	return err == nil && has
}

func (r *packRun) auditAs(action, details string) error {
	ctx, cancel := context.WithTimeout(r.alive, 30*time.Second)
	defer cancel()
	return r.s.o.AuditAs(ConnectionRefs(ctx, r.c, ""), r.rec.Actor, action, details)
}

// view is the run as its audit entry and the status tell it, with the
// result of a run that is about to end.
func (w *runInWork) view(result string, out runOutcome) PackRun {
	rec := runRecord{runInWork: *w, End: &runEnd{Result: result, Restored: out.restored, RestartNeeded: out.restartNeeded}}
	return rec.view(true)
}

// runMark names a run in its audit entry, so the entry can be found.
func runMark(run string) string { return "(run " + run + ")" }

// runDetails is the audit entry's text for a run: what it did and how it
// ended, in NeoDesk's words, never Wazuh's.
func runDetails(c *Connection, run *PackRun) string {
	d := Label(c) + ": " + run.Operation + " " + run.Result + " " + runMark(run.ID)
	if run.Version > 0 {
		d += fmt.Sprintf(", pack version %d, rule ids from %d", run.Version, run.Base)
	}
	if run.RestartNeeded {
		d += ", loads when the admin restarts the manager"
	}
	if run.Error != "" {
		d += "; " + run.Error
	}
	switch {
	case run.Recovered && run.Restored:
		d += "; it stopped half way and NeoDesk put the files of before back"
	case run.Restored:
		d += "; the files of before are back"
	}
	return d + fmt.Sprintf("; %d requests to Wazuh", run.Requests)
}
