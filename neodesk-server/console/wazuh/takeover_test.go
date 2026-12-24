package wazuh

import (
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A device that came from another NeoDesk server reports an agent that
// server manages: the page offers to take it over or to remove it. The job
// says take_over, a client that doesn't know it is refused before anything
// is registered, and a removal deletes nothing in this server's own Wazuh,
// where the same id is another computer's agent.
func TestAFormerServersAgentIsTakenOverOrRemoved(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		theirs := KeyFingerprint(strings.Repeat("ab", 32))
		former := func(managed string) {
			b.reportAt(dev(1), "001", theirs, b.now)
			b.exec(`UPDATE device_telemetry_snapshots SET payload = `+b.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = ?`,
				`{"installed":true,"managed":`+managed+`,"agent_id":"001","key_fp":"`+theirs+`"}`, dev(1))
		}
		offered := func() bool {
			t.Helper()
			views, err := b.s.DeviceAgentStates(ctx, dev(1))
			if err != nil || len(views) != 1 {
				t.Fatalf("states %+v, %v", views, err)
			}
			return views[0].FormerServer
		}
		install := InstallRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}
		remove := ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}

		// Someone else's agent stays theirs
		former("false")
		if _, err := b.s.InstallAgent(ctx, install); !errors.Is(err, ErrAgentNotManaged) || offered() {
			t.Errorf("an agent nobody's NeoDesk manages: %v", err)
		}
		former("true")
		if !offered() {
			t.Error("the page doesn't say that a former server manages the agent")
		}
		b.ro.oldTakeOver = map[string]bool{dev(1): true}
		_, installErr := b.s.InstallAgent(ctx, install)
		_, removeErr := b.s.RemoveAgent(ctx, remove)
		if !errors.Is(installErr, ErrClientTooOld) || !errors.Is(removeErr, ErrClientTooOld) || len(b.ro.jobs) != 0 {
			t.Errorf("a client that takes nothing over: %v, %v, %d jobs", installErr, removeErr, len(b.ro.jobs))
		}
		b.ro.oldTakeOver = nil

		// Removed: Wazuh keeps its own agent 001
		if _, err := b.s.RemoveAgent(ctx, remove); err != nil {
			t.Fatal(err)
		}
		if job := lastJob(t, b.ro); job.Do != ActionRemove || job.AgentID != "001" || !job.TakeOver {
			t.Errorf("job %+v", job)
		}
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"managed":true,"agent_id":"001"}}`)
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "not_confirmed" {
			t.Errorf("an answer that confirms nothing: %+v", j)
		}
		for _, answer := range []string{`{"wazuh_agent":{"installed":true,"managed":false,"agent_id":"001"}}`, `{"wazuh_agent":{"installed":false}}`} {
			if _, err := b.s.RemoveAgent(ctx, remove); err != nil {
				t.Fatal(err)
			}
			answerAction(b, dev(1), "success", answer)
			if j := b.job(dev(1)); j.State != AgentRemoved || len(b.f.removed()) != 0 {
				t.Errorf("%s: %+v, removed in Wazuh %v", answer, j, b.f.removed())
			}
		}
		var waiting int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals`).Scan(&waiting); err != nil || waiting != 0 {
			t.Errorf("%d removals wait for this server's Wazuh, %v", waiting, err)
		}

		// An install the device refused: the agent registered for it isn't
		// the one that is there
		if _, err := b.s.InstallAgent(ctx, install); err != nil {
			t.Fatal(err)
		}
		refused := b.job(dev(1)).AgentID
		answerAction(b, dev(1), "error", `{"code":"agent_not_managed"}`)
		if _, err := b.s.RemoveAgent(ctx, remove); err != nil {
			t.Fatal(err)
		}
		if job := lastJob(t, b.ro); job.AgentID != "001" || !job.TakeOver || refused == "001" {
			t.Errorf("a removal after a refused install of agent %s: %+v", refused, job)
		}
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"managed":false,"agent_id":"001"}}`)

		// Installed over it: from then on it is this server's
		if _, err := b.s.InstallAgent(ctx, install); err != nil {
			t.Fatal(err)
		}
		if job := b.jobOf(dev(1)); !job.TakeOver {
			t.Errorf("job %+v", job)
		}
		b.succeed(dev(1))
		j := b.job(dev(1))
		var fp string
		if err := db.QueryRow(ctx, `SELECT key_fp FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ?`, b.c.ID, j.AgentID).Scan(&fp); err != nil {
			t.Fatal(err)
		}
		b.reportAt(dev(1), j.AgentID, fp, b.now)
		if j.State != AgentInstalled || offered() {
			t.Errorf("after the take-over: %+v", j)
		}
		// The report from before the take-over arrived last: a removal still
		// names the agent that is there now
		former("true")
		b.exec(`UPDATE wazuh_agent_jobs SET updated_ms = updated_ms + 5000 WHERE device_id = ?`, dev(1))
		if _, err := b.s.RemoveAgent(ctx, remove); err != nil {
			t.Fatal(err)
		}
		if job := lastJob(t, b.ro); job.AgentID != j.AgentID || job.TakeOver {
			t.Errorf("a removal after the take-over of agent %s: %+v", j.AgentID, job)
		}
		// A device that never had one gets an ordinary install
		if _, err := b.s.InstallAgent(ctx, InstallRequest{ConnectionID: b.c.ID, DeviceID: dev(2), Account: "admin"}); err != nil {
			t.Fatal(err)
		}
		if job := b.jobOf(dev(2)); job.TakeOver {
			t.Errorf("a fresh install takes over: %+v", job)
		}
	})
}

// A rollout takes a former server's agent over like an install does.
func TestARolloutTakesAFormerServersAgentOver(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.reportAt(dev(1), "001", KeyFingerprint(strings.Repeat("ab", 32)), b.now)
		b.on(RolloutInput{})
		b.run()
		if job := b.jobOf(dev(1)); job.Do != ActionEnsure || !job.TakeOver {
			state, reason := b.state(dev(1))
			t.Errorf("job %+v, the device is %s %s", job, state, reason)
		}
	})
}
