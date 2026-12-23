package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A run saves one snapshot before its first write to the manager: each
// rule or decoder file it replaces or removes, with its earlier text or
// as absent. Putting it back is by name and idempotent (a file already
// as it was is left), so a run that stopped anywhere goes forward to the
// same target: the files of before. Lists are never in it: NeoDesk never
// changes or removes a list, also not to undo a run. A file that now
// stands under one of the names without the pack's header is not
// NeoDesk's: putting back leaves it, keeps the snapshot and says so.

const snapshotField = "pack_snapshot"

func (s *Service) sealSnapshot(c *Connection, snap []snapFile) (string, error) {
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return s.seal(c, snapshotField, string(raw))
}

func (s *Service) openSnapshot(c *Connection) ([]snapFile, error) {
	if c.PackSnapshot == "" {
		return nil, nil
	}
	raw, err := s.open(c, snapshotField, c.PackSnapshot)
	if err != nil {
		return nil, err
	}
	snap := []snapFile{}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, err
	}
	return snap, nil
}

func kindWord(k FileKind) string {
	if k == FileDecoders {
		return "decoder"
	}
	return "rule"
}

// byHand is what a person does on the manager for a file NeoDesk could
// not put back.
func byHand(f snapFile) string {
	if f.Present {
		return "put back " + kindWord(f.Kind) + " file " + f.Name + " as it was before the run (NeoDesk does it itself once the manager takes it)"
	}
	return "remove " + kindWord(f.Kind) + " file " + f.Name + " (it wasn't there before the run)"
}

// restore puts the snapshot's files back after a rate limit Wazuh set has
// ended, within the window t.tail, each change inside the lease (see
// packTiming). Then the configuration must validate, and analysisd
// reloads when the run asked it to load the new files (the recovery job
// always does, from Wazuh 4.13 on). Only then is all as before; anything
// short of that keeps the snapshot, and ToRestore says what is left.
func (r *packRun) restore() bool {
	if r.lost.Load() {
		return false
	}
	r.waitOutRateLimit()
	ctx, cancel := context.WithTimeout(r.alive, r.t.tail)
	defer cancel()
	r.at(PackStageRestore)
	r.rec.ToRestore = []string{}
	for i, f := range r.snap {
		if i == 1 {
			r.crash(crashRestore)
		}
		data, found, err := r.cl.ReadFile(ctx, f.Kind, f.Name)
		if err == nil {
			owner, _ := ownerOf(f.Name, data, found)
			switch {
			case owner == OwnerOther:
				r.add(PackStage{ID: PackStageRestore, Subject: f.Name, State: StateFailed,
					Message: "A file without the pack's header stands under this name now: it isn't NeoDesk's, and NeoDesk leaves it."})
				r.rec.ToRestore = append(r.rec.ToRestore, kindWord(f.Kind)+" file "+f.Name+" has no pack header now: move it to a name of your own, or remove it, so NeoDesk can put back the file of before")
				continue
			case f.Present && found && text(data) == f.Text, !f.Present && !found:
				r.add(PackStage{ID: PackStageRestore, Subject: f.Name, State: StateOK, Message: "As it was before."})
				continue
			}
			mctx, mcancel, ferr := r.mutation()
			if ferr != nil {
				err = ferr
			} else {
				if f.Present {
					err = r.cl.PutFile(mctx, f.Kind, f.Name, []byte(f.Text), found)
				} else {
					_, err = r.cl.DeleteFile(mctx, f.Kind, f.Name)
				}
				mcancel()
			}
		}
		if err != nil {
			r.fail(PackStageRestore, f.Name, "NeoDesk could not put the file back", err)
			r.rec.ToRestore = append(r.rec.ToRestore, byHand(f))
			continue
		}
		msg := "Put back as it was."
		if !f.Present {
			msg = "Removed: it wasn't there before."
		}
		r.add(PackStage{ID: PackStageRestore, Subject: f.Name, State: StateOK, Message: msg})
	}
	if len(r.rec.ToRestore) > 0 {
		if r.reloaded {
			r.rec.ToRestore = append(r.rec.ToRestore, "then reload analysisd or restart the manager: it may run the files NeoDesk wrote")
		}
		return false
	}
	v, err := r.cl.Validate(ctx)
	switch {
	case err != nil:
		r.fail(PackStageRestore, "", "The files of before are back, but NeoDesk could not check the configuration", err)
		r.rec.ToRestore = append(r.rec.ToRestore, "NeoDesk checks the configuration again on its next round; nothing to do unless the manager stays down")
		return false
	case !v.OK:
		r.validationStages(PackStageRestore, v, "The files of before are back, but the configuration doesn't load with them")
		r.rec.ToRestore = append(r.rec.ToRestore, "fix what keeps the configuration from loading (the manager's log says what); NeoDesk checks again every minute")
		return false
	}
	if r.reloaded && !r.onCluster() && r.cl.CanReload(r.info.Version) {
		mctx, mcancel, err := r.mutation()
		if err == nil {
			_, err = r.cl.Reload(mctx)
			mcancel()
		}
		if err != nil {
			r.failLog(PackStageRestore, "", "The files of before are back, but analysisd could not reload them", err)
			r.rec.ToRestore = append(r.rec.ToRestore, "reload analysisd or restart the manager: it may run the files NeoDesk wrote, which are gone from disk")
			return false
		}
		r.add(PackStage{ID: PackStageRestore, State: StateOK, Message: "analysisd reloaded the files of before."})
	}
	return true
}

// RunPackRecovery ends, every minute, the runs that stopped half way.
func (s *Service) RunPackRecovery(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.RecoverPackRuns(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RecoverPackRuns ends the runs that stopped half way: a run still in
// work while no run holds the lease (NeoDesk stopped, or the run lost or
// couldn't confirm its lease), a run that left its snapshot because files
// could not be put back, and a run whose audit entry is still owed. For
// each it takes the lease (only margin after it ran out), puts the
// snapshot back, validates, reloads on Wazuh 4.13 and later, writes the
// terminal state and the audit entry, and drops the snapshot. When the
// files can't be put back the snapshot stays, the run's record says what
// to do by hand and since when, and the next minute tries again. The
// connection's stored record is used also when its organization is gone.
func (s *Service) RecoverPackRuns(ctx context.Context) {
	all, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return
	}
	for _, c := range all {
		if packInWork(c) || auditOwed(c) {
			s.recoverRun(ctx, c.ID)
		}
	}
}

// packInWork: a run works on the connection, stopped half way, or left
// files to put back.
func packInWork(c *Connection) bool {
	return c.PackSnapshot != "" || (c.PackRun != nil && c.PackRun.End == nil)
}

// auditOwed: the last run ended and its audit entry is not written yet.
func auditOwed(c *Connection) bool {
	return c.PackRun != nil && c.PackRun.End != nil && c.PackAudit != c.PackRun.ID
}

func (s *Service) recoverRun(ctx context.Context, id string) {
	token, err := newToken()
	if err != nil {
		return
	}
	confirmed := time.Now()
	if ok, err := acquirePackLease(ctx, s.o.DB, token, id, s.timing.lease, s.timing.margin); err != nil || !ok {
		return
	}
	var r *packRun
	claimed := false
	defer func() {
		if r != nil && r.gone {
			return
		}
		tail, end := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer end()
		if claimed {
			releaseSetup(tail, s.o.DB, id, token)
		}
		releasePackLease(tail, s.o.DB, token)
	}()
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil || !(packInWork(c) || auditOwed(c)) {
		return
	}
	old := ""
	if c.PackRun != nil {
		old = c.PackRun.Lease
	}
	// The stopped run's claim is taken over; a setup's is waited for
	if takeClaim(ctx, s.o.DB, id, token, old, s.timing.claim()) != nil {
		return
	}
	claimed = true
	if c, err = loadConnection(ctx, s.o.DB, id); err != nil || !(packInWork(c) || auditOwed(c)) {
		return
	}
	cl, err := s.storedClient(c)
	if err != nil {
		return
	}
	rec := &runInWork{ID: "unknown", Operation: OpInstall}
	var end *runEnd
	if c.PackRun != nil {
		w := c.PackRun.runInWork
		rec, end = &w, c.PackRun.End
	}
	rec.Lease = token
	r = s.newRun(ctx, c, cl, rec, confirmed)
	keep := r.keepLease()
	defer func() {
		keep()
		r.stop()
		r.kill()
	}()
	if end != nil && c.PackSnapshot == "" {
		// The run ended; only its audit entry is owed
		r.out = runOutcome{restored: end.Restored, restartNeeded: end.RestartNeeded}
		r.audit(end.Result)
		return
	}
	// One attempt's stages: those of an earlier attempt go
	for i, st := range rec.Stages {
		if st.ID == PackStageRecover {
			rec.Stages = rec.Stages[:i]
			break
		}
	}
	if rec.Stages == nil {
		rec.Stages = []PackStage{}
	}
	rec.Recovered = true
	r.add(PackStage{ID: PackStageRecover, State: StateOK, Message: "The run stopped half way (NeoDesk stopped, or the run could not confirm its lease): NeoDesk puts back the files of before."})
	if r.snap, err = s.openSnapshot(c); err != nil {
		r.fail(PackStageRecover, "", "NeoDesk can't open the files of before it kept", err)
		r.rec.Error = "NeoDesk can't open the files of before it kept."
		r.keep()
		return
	}
	if r.snap == nil {
		// Nothing was written: the record only ends
		r.rec.Error = "The run stopped before it wrote anything to the manager."
		r.finish(PackFailed, c.Pack)
		return
	}
	if !r.readInfo() {
		r.rec.ToRestore = []string{}
		for _, f := range r.snap {
			r.rec.ToRestore = append(r.rec.ToRestore, byHand(f))
		}
		r.keep()
		return
	}
	// The run may have asked for the reload before it stopped
	r.reloaded = true
	if !r.restore() {
		r.keep()
		return
	}
	r.out.restored = true
	r.rec.Error = "The run stopped half way; the files of before are back."
	r.finish(PackFailed, c.Pack)
}

// takeClaim takes the connection's claim for d with token: a free one, or
// the one old holds (a run that stopped).
func takeClaim(ctx context.Context, db *store.DB, id, token, old string, d time.Duration) error {
	if old == "" {
		return claimSetup(ctx, db, id, token, d)
	}
	err := affected(db.Exec(ctx, `UPDATE wazuh_connections SET setup_claim_token = ?, setup_claim_until_ms = `+dbNow(db)+` + ?
		WHERE id = ? AND (`+unclaimed(db)+` OR setup_claim_token = ?)`, token, d.Milliseconds(), id, old))
	if errors.Is(err, ErrChanged) {
		return ErrBusy
	}
	return err
}
