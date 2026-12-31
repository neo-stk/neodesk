package wazuh

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// reportPolicy stores the device's report of the agent NeoDesk installed,
// naming policy (nil: the report doesn't say), received now.
func (b *rolloutBench) reportPolicy(deviceID string, policy *string) {
	b.t.Helper()
	j := b.job(deviceID)
	b.f.mu.Lock()
	key := b.f.reg.keys[j.AgentID]
	b.f.mu.Unlock()
	payload := map[string]any{"v": 1, "supported": true, "readable": true, "installed": true, "managed": true, "agent_id": j.AgentID,
		"key_fp": KeyFingerprint(key), "state": "connected"}
	if policy != nil {
		payload["policy"] = *policy
	}
	raw, _ := json.Marshal(payload)
	b.exec(`DELETE FROM device_telemetry_snapshots WHERE device_id = ? AND kind = 'wazuh_agent'`, deviceID)
	received := b.db.Pick(b.now.UTC().Format("2006-01-02 15:04:05"), b.now.UTC().Format(time.RFC3339))
	b.exec(`INSERT INTO device_telemetry_snapshots (device_id, kind, sample_id, status, payload, collected_at, received_at)
		VALUES (?, 'wazuh_agent', 's', 'ok', `+b.db.Pick("?", "CAST(? AS JSONB)")+`, ?, ?)`, deviceID, string(raw), received, received)
}

// jobOf reads the last job queued for the device.
func (b *rolloutBench) jobOf(deviceID string) agentJobJSON {
	b.t.Helper()
	b.ro.mu.Lock()
	defer b.ro.mu.Unlock()
	for i := len(b.ro.devices) - 1; i >= 0; i-- {
		if b.ro.devices[i] == deviceID {
			var job agentJobJSON
			if err := json.Unmarshal(b.ro.jobs[i], &job); err != nil {
				b.t.Fatal(err)
			}
			return job
		}
	}
	b.t.Fatalf("no job for %s", deviceID)
	return agentJobJSON{}
}

func (b *rolloutBench) queuedFor(deviceID string) int {
	b.ro.mu.Lock()
	defer b.ro.mu.Unlock()
	n := 0
	for _, d := range b.ro.devices {
		if d == deviceID {
			n++
		}
	}
	return n
}

// With the connection's switch on, every ensure carries the policy for
// the device's system and product, none for a product without one. A
// device that reports another policy name than it should have, in a
// report newer than its last job, gets ensure again; one that names the
// right policy, or whose client doesn't name its policy, gets nothing.
// With the switch off, a device that names a policy gets a job without
// one, which removes it.
func TestTheRolloutPutsTheNeoDeskClientPolicyRight(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductHeadless, dev(2): ProductDesktop}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1, client_min_version = '1.6.0' WHERE id = ?`, b.c.ID)
		// The bench's devices run Ubuntu: deb packages
		headless, _ := GeneratePolicy(testServers, "1.6.0", PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"})
		desktop, _ := GeneratePolicy(testServers, "1.6.0", PolicyTarget{OS: "linux", Product: ProductDesktop, Format: "deb"})

		b.on(RolloutInput{})
		b.run()
		if got := b.jobOf(dev(1)).SCAPolicy; got == nil || *got != *headless {
			t.Fatalf("headless job's policy %+v", got)
		}
		if got := b.jobOf(dev(2)).SCAPolicy; got == nil || got.Name != desktop.Name {
			t.Fatalf("desktop job's policy %+v", got)
		}
		if got := b.jobOf(dev(3)).SCAPolicy; got != nil {
			t.Fatalf("a device without a product got %+v", got)
		}
		for i := 1; i <= 3; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		b.next()

		// The right name, no name at all, another name
		right, old, none := headless.Name, "neodesk-client-00000000.yml", ""
		b.reportPolicy(dev(1), &right)
		b.reportPolicy(dev(2), &old)
		b.reportPolicy(dev(3), nil)
		before := []int{b.queuedFor(dev(1)), b.queuedFor(dev(2)), b.queuedFor(dev(3))}
		plan := b.run()
		if got := queuedIDs(plan); !slices.Equal(got, []string{dev(2)}) {
			t.Fatalf("queued %v", got)
		}
		if plan.Queue[0].Action != "ensure" || plan.Queue[0].Reason != ReasonPolicy {
			t.Errorf("job %+v", plan.Queue[0])
		}
		if got := b.jobOf(dev(2)).SCAPolicy; got == nil || got.Name != desktop.Name {
			t.Errorf("the repair's policy %+v", got)
		}
		if b.queuedFor(dev(1)) != before[0] || b.queuedFor(dev(3)) != before[2] {
			t.Error("a device with the right policy, or without a word on it, got a job")
		}

		// The report from before the job's end judges nothing: the job may
		// have placed the right policy already
		b.succeed(dev(2))
		b.connectAll()
		b.run()
		if b.queuedFor(dev(2)) != before[1]+1 {
			t.Errorf("a report older than the job queued again: %d jobs", b.queuedFor(dev(2)))
		}

		// Switched off: the device that names a policy gets a job without
		// one; the one that names none stays
		b.exec(`UPDATE wazuh_connections SET sca_policy = 0 WHERE id = ?`, b.c.ID)
		b.next()
		b.reportPolicy(dev(1), &right)
		b.reportPolicy(dev(2), &none)
		plan = b.run()
		if got := queuedIDs(plan); !slices.Equal(got, []string{dev(1)}) {
			t.Fatalf("queued after the switch went off: %v", got)
		}
		if got := b.jobOf(dev(1)).SCAPolicy; got != nil {
			t.Errorf("the job carries %+v with the switch off", got)
		}
		raw := b.ro.jobs[len(b.ro.jobs)-1]
		var members map[string]json.RawMessage
		_ = json.Unmarshal(raw, &members)
		if _, ok := members["sca_policy"]; ok {
			t.Errorf("the job names sca_policy: %s", raw)
		}
	})
}

// judgeDevice with a differing policy: ensure for an agent NeoDesk
// registered, manage for an adopted one; nothing for a report that
// doesn't name its policy, a report older than the last job, or an agent
// NeoDesk doesn't manage.
func TestADifferingPolicyNeedsEnsureOrManage(t *testing.T) {
	now := int64(10_000_000)
	other, wanted := "neodesk-client-0badc0de.yml", "neodesk-client-12345678.yml"
	agent := &AgentRow{AgentID: "007", Status: "active", VersionNum: versionNum(Version{4, 14, 11}), RegisteredDeviceID: "200000001"}
	base := func() rolloutFacts {
		return rolloutFacts{device: device{ID: "200000001"}, Online: true, Agent: agent, WantPolicy: wanted, PolicyKnown: true,
			Report: &deviceReport{Installed: true, Managed: true, AgentID: "007", Policy: &other}, ReportMS: now - 1000,
			Job: &jobRow{State: AgentInstalled, AgentID: "007", UpdatedMS: now - 5000}}
	}
	want := Version{4, 14, 11}
	if v := judgeDevice(base(), want, now, 0); v.Action != "ensure" || v.Reason != ReasonPolicy {
		t.Errorf("registered agent: %+v", v)
	}
	adopted := base()
	adopted.Adopted, adopted.Agent = true, &AgentRow{AgentID: "007", Status: "active", VersionNum: agent.VersionNum, RegisteredDeviceID: ""}
	if v := judgeDevice(adopted, want, now, 0); v.Action != ActionManage || v.Reason != ReasonPolicy {
		t.Errorf("adopted agent: %+v", v)
	}
	same := base()
	same.Report.Policy = &wanted
	silent := base()
	silent.Report.Policy = nil
	stale := base()
	stale.ReportMS = stale.Job.UpdatedMS - 1
	unmanaged := base()
	unmanaged.Report.Managed = false
	unknown := base()
	unknown.PolicyKnown = false
	for name, f := range map[string]rolloutFacts{"the right name": same, "no word on it": silent, "older than the job": stale,
		"not managed": unmanaged, "servers unreadable this run": unknown} {
		if v := judgeDevice(f, want, now, 0); v.Need != "" {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

// A Windows device whose client announces the job gets ensure with the
// MSI like a Linux device gets its packages, in the rollout's scope, with
// the MSI read from Wazuh's own checksum file ("dist/<name>").
func TestWindowsDevicesAreInScope(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		msi := map[string]string{}
		for _, v := range []string{"4.14.11", "4.10.5"} {
			file := "wazuh-agent-" + v + "-1.msi"
			msi[v+"/"+file+".sha512"] = recordedChecksums[file] + "\n"
		}
		b.s.fetchPackageFile = fakePackageFiles(msi)
		b.exec(`UPDATE peers SET os = 'Windows 11 Pro' WHERE id = ?`, dev(1))
		b.on(RolloutInput{})
		plan := b.run()
		if got := queuedIDs(plan); !slices.Equal(got, []string{dev(1), dev(2)}) {
			t.Fatalf("queued %v", got)
		}
		job := b.jobOf(dev(1))
		if len(job.Packages) != 1 || job.Packages[0].OS != "windows" || job.Packages[0].Format != "msi" ||
			job.Packages[0].SHA512 != strings.Fields(recordedChecksums[fmt.Sprintf("wazuh-agent-%s-1.msi", job.Manager.Version)])[0] {
			t.Errorf("windows job packages %+v", job.Packages)
		}
		if st, _ := b.state(dev(1)); st != AgentInstalling {
			t.Errorf("windows device: %s", st)
		}
	})
}
