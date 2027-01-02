package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

func lastJob(t *testing.T, ro *fakeRollout) actionJob {
	t.Helper()
	ro.mu.Lock()
	defer ro.mu.Unlock()
	var j actionJob
	if err := json.Unmarshal(ro.jobs[len(ro.jobs)-1], &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func answerAction(b *rolloutBench, deviceID, status, result string) {
	b.t.Helper()
	b.s.RunAnswered(b.t.Context(), deviceID, b.job(deviceID).RunID, status, json.RawMessage(result))
}

// Removing an agent NeoDesk manages: a client that knows the action, a
// job without a key, and Wazuh's registration deleted only after the
// device's answer says the agent is gone; the rollout then leaves the
// device alone. An answer that doesn't say so, or a failure, deletes
// nothing. An agent someone else installed is not offered.
func TestRemoveAgentDeletesItInWazuhOnlyAfterTheDevice(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.11")
		agent := b.job(dev(1)).AgentID
		req := ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}

		b.ro.oldActions = map[string]bool{dev(1): true}
		jobs := len(b.ro.jobs)
		if _, err := b.s.RemoveAgent(ctx, req); !errors.Is(err, ErrClientTooOld) || len(b.ro.jobs) != jobs {
			t.Fatalf("a client without the action: %v", err)
		}
		b.ro.oldActions = nil
		view, err := b.s.RemoveAgent(ctx, req)
		if err != nil || view.State != AgentRemoving || view.AgentID != agent {
			t.Fatalf("remove: %+v %v", view, err)
		}
		job := lastJob(t, b.ro)
		if job.Do != ActionRemove || job.AgentID != agent || job.Manager != nil || job.Labels != nil {
			t.Errorf("job %+v", job)
		}
		if raw, d := b.s.Enrolment(ctx, dev(1), b.job(dev(1)).RunID, b.ro.jobs[len(b.ro.jobs)-1], b.ro.DeviceKey(dev(1))); d != EnrolmentSend || raw != nil {
			t.Errorf("enrolment %s %v", raw, d)
		}
		// Still installed by the device's word: nothing goes
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"agent_id":"`+agent+`"}}`)
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "not_confirmed" || len(b.f.removed()) != 0 {
			t.Fatalf("not confirmed: %+v, removed %v", j, b.f.removed())
		}
		// A removal the device didn't confirm stays a removal: the
		// rollout doesn't repair the agent
		plan := b.run()
		if st, reason := b.state(dev(1)); st != AgentNotInScope || reason != ReasonRemovalFailed ||
			slices.ContainsFunc(plan.Queue, func(p PlannedJob) bool { return p.DeviceID == dev(1) }) {
			t.Fatalf("after an unconfirmed removal: %s %s %+v", st, reason, plan.Queue)
		}
		if _, err := b.s.RemoveAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(1), "failed", `{"code":"uninstall_failed","output":"dpkg failed"}`)
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "uninstall_failed" || len(b.f.removed()) != 0 {
			t.Fatalf("failed: %+v, removed %v", j, b.f.removed())
		}
		if _, err := b.s.RemoveAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(1), "success", `{"changes":["removed"],"wazuh_agent":{"installed":false}}`)
		if j := b.job(dev(1)); j.State != AgentRemoved || !slices.Equal(b.f.removed(), []string{agent}) {
			t.Fatalf("removed: %+v, Wazuh removed %v", j, b.f.removed())
		}
		if got := b.auditOf("wazuh_agent_remove_finished"); len(got) != 1 || !strings.Contains(got[0], "removed from the device") {
			t.Errorf("audit %q", got)
		}
		// The rollout doesn't put it back
		b.next()
		b.sync(b.c)
		b.next()
		b.sync(b.c)
		plan = b.run()
		if st, reason := b.state(dev(1)); st != AgentNotInScope || reason != "removed" || slices.ContainsFunc(plan.Queue, func(p PlannedJob) bool { return p.DeviceID == dev(1) }) {
			t.Errorf("after the removal: %s %s %+v", st, reason, plan.Queue)
		}
		// Someone else's agent is not NeoDesk's to remove
		b.device("300000009", "hand", "", "acme")
		b.exec(`UPDATE peers SET os = 'Linux' WHERE id = '300000009'`)
		b.f.mu.Lock()
		b.f.agents = append(b.f.agents, active("077", "hand", ""))
		b.f.mu.Unlock()
		b.next()
		b.sync(b.c)
		if _, err := b.s.Link(ctx, b.c.ID, "077", "300000009", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.RemoveAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: "300000009"}); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("someone else's agent: %v", err)
		}
	})
}

// Manage: an agent someone else installed, linked to the device by a
// person and reported by the device, takes NeoDesk's block without a key;
// the device's answer with the key's fingerprint makes it NeoDesk's, so
// upgrades and removal apply. An adopted agent Wazuh can't upgrade gets
// the upgrade job, never an ensure that would register it anew.
func TestManageAdoptsAnAgentSomeoneElseInstalled(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		ctx := t.Context()
		b.exec(`UPDATE peers SET hostname = 'hand' WHERE id = ?`, dev(1))
		b.f.set(active("077", "hand", ""))
		b.f.mu.Lock()
		b.f.agents[1].Version = "Wazuh v4.14.10"
		b.f.mu.Unlock()
		b.next()
		b.sync(b.c)
		req := ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin", PublicURL: "https://desk.example.com"}
		if _, err := b.s.ManageAgent(ctx, req); !errors.Is(err, ErrNoLinkedAgent) {
			t.Errorf("no link: %v", err)
		}
		if _, err := b.s.Link(ctx, b.c.ID, "077", dev(1), "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.ManageAgent(ctx, req); !errors.Is(err, ErrAgentNotReported) {
			t.Errorf("no report: %v", err)
		}
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("upgrade before manage: %v", err)
		}
		fp := KeyFingerprint(testKeyOf("077"))
		b.f.mu.Lock()
		if b.f.reg.keys == nil {
			b.f.reg.keys = map[string]string{}
		}
		b.f.reg.keys["077"] = testKeyOf("077")
		b.f.mu.Unlock()
		b.reportAt(dev(1), "077", fp, b.now)
		b.exec(`UPDATE device_telemetry_snapshots SET payload = `+b.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = ?`,
			`{"installed":true,"managed":false,"agent_id":"077","key_fp":"`+fp+`"}`, dev(1))
		// With the client policy switched on, manage carries it as it is now
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductDesktop}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1 WHERE id = ?`, b.c.ID)
		view, err := b.s.ManageAgent(ctx, req)
		if err != nil || view.State != AgentInstalling {
			t.Fatalf("manage: %+v %v", view, err)
		}
		job := lastJob(t, b.ro)
		if want, _ := GeneratePolicy(testServers, "", PolicyTarget{OS: "linux", Product: ProductDesktop, Format: "deb"}); job.SCAPolicy == nil ||
			*job.SCAPolicy != *want {
			t.Errorf("manage carries the policy %+v", job.SCAPolicy)
		}
		if job.Do != ActionManage || job.AgentID != "077" || job.Manager == nil || job.Manager.Address != "wazuh.example.org" ||
			job.Labels["neodesk.device_id"] != dev(1) || job.Labels["neodesk.url"] != "https://desk.example.com/devices?open="+dev(1) ||
			job.AuditFile == nil || !*job.AuditFile || len(job.Packages) != 0 {
			t.Errorf("job %+v", job)
		}
		if raw := string(b.ro.jobs[len(b.ro.jobs)-1]); strings.Contains(raw, `"key"`) || strings.Contains(raw, "enrolment") ||
			strings.Contains(raw, testKeyOf("077")) {
			t.Errorf("the manage job names a key: %s", b.ro.jobs[len(b.ro.jobs)-1])
		}
		// An answer that names another agent adopts nothing
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"agent_id":"078","key_fp":"`+fp+`"}}`)
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("adopted from another agent's answer: %v", err)
		}
		// An answer without the fingerprint of the agent's own key, or
		// with another key's, adopts nothing
		for _, wrong := range []string{"", KeyFingerprint(testKeyOf("078"))} {
			if _, err := b.s.ManageAgent(ctx, req); err != nil {
				t.Fatal(err)
			}
			answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"managed":true,"agent_id":"077","key_fp":"`+wrong+`"}}`)
			if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "not_confirmed" {
				t.Errorf("key_fp %q: %+v", wrong, j)
			}
			if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); !errors.Is(err, ErrNoManagedAgent) {
				t.Errorf("adopted with key_fp %q: %v", wrong, err)
			}
		}
		if _, err := b.s.ManageAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(1), "success", `{"changes":["config","service"],"wazuh_agent":{"installed":true,"managed":true,"agent_id":"077","key_fp":"`+fp+`"}}`)
		if got := b.auditOf("wazuh_agent_manage_finished"); len(got) != 1 {
			t.Errorf("audit %q", got)
		}
		if _, err := b.s.ManageAgent(ctx, req); !errors.Is(err, ErrAgentManagedAlready) {
			t.Errorf("twice: %v", err)
		}
		// NeoDesk's now, by the adoption alone (another job replaces the
		// manage job's row): the upgrade goes to Wazuh
		b.exec(`DELETE FROM wazuh_agent_jobs WHERE device_id = ?`, dev(1))
		if v, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); err != nil || v.Upgrade == nil {
			t.Fatalf("upgrade after manage: %+v %v", v, err)
		}
		// Wazuh fails it twice: the rollout's fallback is the upgrade job
		b.on(RolloutInput{})
		b.f.finish("077", UpgradeFailed)
		b.s.FollowUpgrades(ctx)
		b.run()
		b.f.finish("077", UpgradeFailed)
		b.s.FollowUpgrades(ctx)
		registers := len(b.f.reg.registers)
		plan := b.run()
		if len(plan.Queue) != 1 || plan.Queue[0].Action != jobUpgrade || len(b.f.reg.registers) != registers {
			t.Fatalf("fallback %+v, registered %v", plan.Queue, b.f.reg.registers)
		}
		job = lastJob(t, b.ro)
		if job.Do != ActionUpgrade || job.AgentID != "077" || len(job.Packages) == 0 || job.Packages[0].Version != "4.14.11" || job.Labels != nil {
			t.Errorf("upgrade job %+v", job)
		}
		answerAction(b, dev(1), "success", `{"changes":["upgraded"],"wazuh_agent":{"installed":true,"managed":true,"agent_id":"077","version":"4.14.11","key_fp":"`+fp+`"}}`)
		if j := b.job(dev(1)); j.State != AgentInstalled || j.Version != "4.14.11" {
			t.Errorf("after the upgrade job: %+v", j)
		}
		// And removal applies
		if _, err := b.s.RemoveAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); err != nil {
			t.Errorf("remove an adopted agent: %v", err)
		}
	})
}

// A device that reports another machine's agent can't have NeoDesk
// manage it: the answer must carry the fingerprint of that agent's own
// key, which only the machine that runs it has. Neither removal nor
// upgrade then applies to that agent through the device.
func TestManageRefusesADeviceThatClaimsAnotherMachinesAgent(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.10")
		theirs := b.job(dev(1)).AgentID
		// Device 2 is made to claim device 1's agent: a person links it
		// there, device 2 reports it
		b.exec(`DELETE FROM wazuh_agent_jobs WHERE device_id = ?`, dev(2))
		b.exec(`UPDATE wazuh_agents SET device_id = '', link_kind = '' WHERE connection_id = ? AND device_id = ?`, b.c.ID, dev(2))
		b.exec(`UPDATE wazuh_agents SET device_id = ?, link_kind = 'manual' WHERE connection_id = ? AND agent_id = ?`, dev(2), b.c.ID, theirs)
		forged := KeyFingerprint(testKeyOf("999"))
		b.reportAt(dev(2), theirs, forged, b.now)
		b.exec(`UPDATE device_telemetry_snapshots SET payload = `+b.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = ?`,
			`{"installed":true,"managed":false,"agent_id":"`+theirs+`","key_fp":"`+forged+`"}`, dev(2))
		req := ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(2), Account: "admin"}
		if _, err := b.s.ManageAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(2), "success", `{"wazuh_agent":{"installed":true,"managed":true,"agent_id":"`+theirs+`","key_fp":"`+forged+`"}}`)
		if j := b.job(dev(2)); j.State != AgentFailed || j.Code != "not_confirmed" {
			t.Fatalf("manage: %+v", j)
		}
		var n int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_adoptions`).Scan(&n)
		if n != 0 {
			t.Errorf("%d adoptions", n)
		}
		if _, err := b.s.RemoveAgent(ctx, req); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("remove through the device: %v", err)
		}
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(2)}); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("upgrade through the device: %v", err)
		}
		if len(b.f.removed()) != 0 || len(b.f.up.batches) != 0 {
			t.Errorf("Wazuh was asked: removed %v, upgrades %v", b.f.removed(), b.f.up.batches)
		}
	})
}

// Wazuh's registration goes only while the agent is still linked to the
// device that removed it and managed through it: an agent a person
// unlinked meanwhile stays.
func TestRemovalChecksTheLinkAgainBeforeWazuhDeletes(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.11")
		agent := b.job(dev(1)).AgentID
		if _, err := b.s.RemoveAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); err != nil {
			t.Fatal(err)
		}
		b.exec(`UPDATE wazuh_agents SET device_id = '', link_kind = '' WHERE connection_id = ? AND agent_id = ?`, b.c.ID, agent)
		answerAction(b, dev(1), "success", `{"changes":["removed"],"wazuh_agent":{"installed":false}}`)
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "agent_not_managed" {
			t.Errorf("job %+v", j)
		}
		var n int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE connection_id = ? AND agent_id = ?`, b.c.ID, agent).Scan(&n)
		if n != 0 || len(b.f.removed()) != 0 {
			t.Errorf("noted %d, removed %v", n, b.f.removed())
		}
	})
}

// An answer without a fingerprint is the device's failed proof, whatever
// Wazuh says. When Wazuh can't be read to check a fingerprint, nothing is
// adopted yet: the job says so and stays open, and the job sweep adopts
// once Wazuh answers with the same key (or ends the job when the key
// differs).
func TestManageWaitsForWazuhToCheckTheKey(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		ctx := t.Context()
		b.exec(`UPDATE peers SET hostname = 'hand' WHERE id = ?`, dev(1))
		b.f.set(active("077", "hand", ""))
		b.f.mu.Lock()
		b.f.agents[1].Version = "Wazuh v4.14.10"
		b.f.reg.keys = map[string]string{}
		b.f.mu.Unlock()
		b.next()
		b.sync(b.c)
		if _, err := b.s.Link(ctx, b.c.ID, "077", dev(1), "admin"); err != nil {
			t.Fatal(err)
		}
		fp := KeyFingerprint(testKeyOf("077"))
		b.reportAt(dev(1), "077", fp, b.now)
		b.exec(`UPDATE device_telemetry_snapshots SET payload = `+b.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = ?`,
			`{"installed":true,"managed":false,"agent_id":"077","key_fp":"`+fp+`"}`, dev(1))
		req := ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}
		notManaged := func(when string) {
			t.Helper()
			if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); !errors.Is(err, ErrNoManagedAgent) {
				t.Errorf("%s: adopted (%v)", when, err)
			}
		}
		// Wazuh can't be read (the fake has no key for 077), and the
		// answer has no fingerprint: the device's proof failed
		if _, err := b.s.ManageAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"managed":true,"agent_id":"077","key_fp":""}}`)
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "not_confirmed" {
			t.Fatalf("an empty fingerprint: %+v", j)
		}
		// With the fingerprint: the adoption waits for Wazuh (the device
		// answers two hours after the job was queued)
		if _, err := b.s.ManageAgent(ctx, req); err != nil {
			t.Fatal(err)
		}
		b.now = b.now.Add(2 * time.Hour)
		answerAction(b, dev(1), "success", `{"wazuh_agent":{"installed":true,"managed":true,"agent_id":"077","key_fp":"`+fp+`"}}`)
		if j := b.job(dev(1)); j.State != AgentInstalling || j.Code != codeWazuhUnreadable || j.Message != waitingForWazuh {
			t.Fatalf("waiting for Wazuh: %+v", j)
		}
		notManaged("while Wazuh can't be read")
		b.s.sweepJobs(ctx)
		if j := b.job(dev(1)); j.State != AgentInstalling {
			t.Fatalf("the sweep ended a waiting job: %+v", j)
		}
		// A day after the job was queued, but not after the answer: still
		// waiting, not "not picked up"
		b.now = b.now.Add(jobCutoff - time.Hour)
		b.s.sweepJobs(ctx)
		if j := b.job(dev(1)); j.State != AgentInstalling {
			t.Fatalf("a day after the job: %+v", j)
		}
		// Wazuh answers with the agent's key: adopted
		b.f.mu.Lock()
		b.f.reg.keys["077"] = testKeyOf("077")
		b.f.mu.Unlock()
		b.s.sweepJobs(ctx)
		if j := b.job(dev(1)); j.State != AgentInstalled {
			t.Fatalf("after Wazuh answered: %+v", j)
		}
		if got := b.auditOf("wazuh_agent_manage_finished"); len(got) != 1 {
			t.Errorf("audit %q", got)
		}
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1)}); err != nil {
			t.Errorf("upgrade after the adoption: %v", err)
		}
	})
}
