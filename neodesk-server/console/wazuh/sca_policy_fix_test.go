package wazuh

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The unattended check follows what the server decides for the device,
// as policy/unattended.Evaluate does: the organization's connection mode
// first (ask_always: off, unattended: on), then the device's access
// policy row; no mode and no row: no check (W93). A policy that can't be
// read is off, as the server refuses then.
func TestTheUnattendedCheckFollowsTheServersDecision(t *testing.T) {
	on, off := true, false
	state := func(b *bool) string {
		if b == nil {
			return "none"
		}
		return fmt.Sprint(*b)
	}
	for _, c := range []struct {
		mode  string
		known bool
		row   *bool
		want  string
	}{
		{"", true, nil, "none"},
		{"", true, &on, "true"},
		{"", true, &off, "false"},
		{"attended", true, nil, "false"},
		{"attended", true, &on, "true"},
		{"ask_always", true, &on, "false"},
		{"ask_always", true, nil, "false"},
		{"unattended", true, &off, "true"},
		{"unattended", true, nil, "true"},
		{"", false, &on, "false"},
	} {
		if got := state(unattendedOf([]orgModeOf{{c.mode, c.known}}, c.row)); got != c.want {
			t.Errorf("mode %q (known %v), row %s: %s, want %s", c.mode, c.known, state(c.row), got, c.want)
		}
	}
	if got := state(unattendedOf([]orgModeOf{{"unattended", true}, {"ask_always", true}}, &on)); got != "false" {
		t.Errorf("two organizations, one asks always: %s, want false", got)
	}
	// The organization's mode as the server stores it, and the row, decide
	// whether a Desktop device's policy has the unattended check
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductDesktop}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1 WHERE id = ?`, b.c.ID)
		c, err := loadConnection(t.Context(), db, b.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		hasCheck := func() bool {
			p := b.s.devicePolicy(t.Context(), c, dev(1), []string{"acme"}, "Ubuntu 24.04")
			return p != nil && strings.Contains(p.Content, fmt.Sprintf("id: %d", checkUnattended))
		}
		if hasCheck() {
			t.Error("no mode, no row: a check")
		}
		// The row the device's own password report makes (unattended off,
		// no administrator's save) is no rule (#1017)
		b.exec(`INSERT INTO access_policies (peer_id, unattended_enabled, password_hash) VALUES (?, ?, 'LOCAL_ONLY')`, dev(1), false)
		if hasCheck() {
			t.Error("the device's own password marker: a check")
		}
		b.exec(`UPDATE access_policies SET unattended_enabled = ?, updated_at = ? WHERE peer_id = ?`,
			true, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), dev(1))
		if hasCheck() {
			t.Error("row on: a check")
		}
		b.exec(`INSERT INTO org_settings (org_id, key, value) VALUES ('acme', 'policy_connection', '{"mode":"ask_always"}')`)
		if !hasCheck() {
			t.Error("ask_always with the row on: no check")
		}
		b.exec(`UPDATE org_settings SET value = '{"mode":"unattended"}' WHERE org_id = 'acme' AND key = 'policy_connection'`)
		b.exec(`UPDATE access_policies SET unattended_enabled = ? WHERE peer_id = ?`, false, dev(1))
		if hasCheck() {
			t.Error("unattended mode with the row off: a check")
		}
		b.exec(`UPDATE org_settings SET value = '{"mode":"attended"}' WHERE org_id = 'acme' AND key = 'policy_connection'`)
		if !hasCheck() {
			t.Error("attended mode with the row off: no check")
		}
	})
}

// A run that can't read this installation's key judges no device by its
// policy: no job, and the next run with the key back finds every device
// as it was (W93). The connection's view reads the servers once a minute
// at most.
func TestAKeyMissingForARunChangesNoPolicy(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		unreadable := false
		reads := 0
		b.s.o.ClientServers = func(context.Context) ClientServers {
			reads++
			if unreadable {
				return ClientServers{IDServer: testServers.IDServer, Relay: testServers.Relay}
			}
			return testServers
		}
		b.ro.products = map[string]string{dev(1): ProductHeadless, dev(2): ProductHeadless}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1 WHERE id = ?`, b.c.ID)
		want, _ := GeneratePolicy(testServers, "", PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"})
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 2; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		b.next()
		for i := 1; i <= 2; i++ {
			b.reportPolicy(dev(i), &want.Name)
		}
		before := len(b.ro.jobs)
		unreadable = true
		if plan := b.run(); len(plan.Queue) != 0 || len(b.ro.jobs) != before {
			t.Errorf("the run without the key queued %v", queuedIDs(plan))
		}
		unreadable = false
		if plan := b.run(); len(plan.Queue) != 0 || len(b.ro.jobs) != before {
			t.Errorf("the run with the key back queued %v", queuedIDs(plan))
		}
		// The view, read again and again, asks once a minute
		c, _ := loadConnection(t.Context(), db, b.c.ID)
		reads = 0
		for range 5 {
			b.s.ViewOf(t.Context(), c)
		}
		if reads > 1 {
			t.Errorf("five views read the servers %d times", reads)
		}
	})
}

// A run that can't read every device's access policy judges no device by
// its policy: one whose row is missing from the read is not taken for a
// device without one.
func TestAccessPoliciesReadHalfwayChangeNoPolicy(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductDesktop, dev(2): ProductDesktop}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1 WHERE id = ?`, b.c.ID)
		off := false
		for i := 1; i <= 2; i++ {
			b.exec(`INSERT INTO access_policies (peer_id, unattended_enabled, updated_at) VALUES (?, ?, ?)`,
				dev(i), off, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		}
		want, err := GeneratePolicy(testServers, "", PolicyTarget{OS: "linux", Product: ProductDesktop, Format: "deb", Unattended: &off})
		if err != nil {
			t.Fatal(err)
		}
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 2; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		b.next()
		for i := 1; i <= 2; i++ {
			b.reportPolicy(dev(i), &want.Name)
		}
		if plan := b.run(); len(plan.Queue) != 0 {
			t.Fatalf("with every policy in place the run queued %v", queuedIDs(plan))
		}
		before := len(b.ro.jobs)
		b.exec(`ALTER TABLE access_policies RENAME TO kept_access_policies`)
		b.exec(`CREATE VIEW access_policies AS SELECT peer_id, CASE WHEN peer_id = '` + dev(2) + `' THEN ` + db.Pick(
			`abs(length(peer_id) - length(peer_id) - 9223372036854775807 - 1)`, `1 / (length(peer_id) - length(peer_id)) = 1`) +
			` ELSE unattended_enabled END AS unattended_enabled, updated_at FROM kept_access_policies`)
		if plan := b.run(); len(plan.Queue) != 0 || len(b.ro.jobs) != before {
			t.Errorf("the run that read one policy of two queued %v", queuedIDs(plan))
		}
	})
}

// The client's busy is no failure: it neither backs the device off nor
// counts for the stop, and the next run tries again (W93).
func TestABusyAnswerIsRetriedAtTheNextRun(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.on(RolloutInput{})
		b.run()
		b.failJob(dev(1), "busy")
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != "busy" {
			t.Fatalf("job %+v", j)
		}
		before := b.queuedFor(dev(1))
		b.run()
		if b.queuedFor(dev(1)) != before+1 {
			t.Error("the next run didn't try the device again")
		}
		saved, err := b.s.savedDevices(t.Context(), b.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if tr := saved[dev(1)].Track; tr.Attempts != 0 || tr.FirstFailed {
			t.Errorf("busy counted: %+v", tr)
		}
	})
}

// Switching the policy on (or another minimum version) starts a new
// judgement for the stop, like a version change: a policy every device
// refuses stops the rollout, although each device's first install was
// counted already (W86, W93).
func TestAPolicyEveryDeviceRefusesStopsTheRollout(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		n := rolloutMinFinished
		b := newRolloutBench(t, db, n)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		products := map[string]string{}
		for i := 1; i <= n; i++ {
			products[dev(i)] = ProductHeadless
		}
		b.ro.products = products
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= n; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		r, _ := b.s.Rollout(t.Context(), b.c.ID)
		started := r.StartedAt
		b.next()
		if _, _, err := b.s.Update(t.Context(), b.c.ID, Input{SCAPolicy: new(true)}); err != nil {
			t.Fatal(err)
		}
		if r, _ := b.s.Rollout(t.Context(), b.c.ID); r.StartedAt <= started {
			t.Fatalf("switching the policy on kept the judgement from %v", r.StartedAt)
		}
		b.next()
		none := ""
		for i := 1; i <= n; i++ {
			b.reportPolicy(dev(i), &none)
		}
		plan := b.run()
		if len(plan.Queue) != n {
			t.Fatalf("queued %v", queuedIDs(plan))
		}
		for i := 1; i <= n; i++ {
			b.failJob(dev(i), "invalid_job")
		}
		b.next()
		if plan := b.run(); plan.Stopped == nil {
			t.Fatalf("a policy every device refuses didn't stop the rollout: %+v", plan)
		}
	})
}

// One device's install and manage carry the policy as it is at that
// moment, whether or not a rollout runs.
func TestASingleJobCarriesThePolicyAsItIsThen(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductHeadless}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1, client_min_version = '1.6.5' WHERE id = ?`, b.c.ID)
		if _, err := b.s.InstallAgent(t.Context(), InstallRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); err != nil {
			t.Fatal(err)
		}
		want, _ := GeneratePolicy(testServers, "1.6.5", PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"})
		if got := b.jobOf(dev(1)).SCAPolicy; got == nil || *got != *want {
			t.Errorf("install carries %+v", got)
		}
	})
}

// A package size above the client's limit is left out, never sent.
func TestASizeAboveTheClientsLimitIsLeftOut(t *testing.T) {
	s := testService(t, nil)
	s.fetchPackageFile = fakePackageFiles(nil)
	for size, want := range map[int64]int64{6111232: 6111232, maxPackageSize: maxPackageSize, maxPackageSize + 1: 0, 1 << 40: 0} {
		s.packageSize = func(context.Context, string) (int64, error) { return size, nil }
		s.packages.list = nil
		win, err := s.AgentPackages(t.Context(), Version{4, 14, 11}, "windows")
		if err != nil || len(win) != 1 || win[0].Size != want {
			t.Errorf("size %d: %+v %v", size, win, err)
		}
		raw, _ := json.Marshal(win[0])
		if want == 0 && strings.Contains(string(raw), `"size"`) {
			t.Errorf("size %d is in the job: %s", size, raw)
		}
	}
}
