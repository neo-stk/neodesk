package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
	"github.com/neodeskapp/neodesk/neodesk-server/policy/unattended"
)

// Every policy setting has a rule for a device in several organizations.
func TestEveryPolicySettingMerges(t *testing.T) {
	for _, group := range PolicyFields() {
		for _, field := range group.Fields {
			if !policy.Merges(group.Group, field) {
				t.Errorf("policy.Merge doesn't know %s.%s", group.Group, field)
			}
		}
	}
}

// A device in org-a and org-b (PEERAAA1) belongs to both wherever
// something is decided on its organization: a member of the second reads
// its policy, which holds both organizations' rules, sees its help
// request, and org-b's tasks, resources and workflows reach it.
func TestADeviceInTwoOrganizationsBelongsToBoth(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	for org, value := range map[string]string{"org-a": `{"mode":"unattended"}`, "org-b": `{"mode":"ask_always"}`} {
		if err := database.SetOrgSetting(org, "policy_connection", value); err != nil {
			t.Fatal(err)
		}
	}
	memberB := Identity{Username: "berta", Role: auth.RoleOperator, OrgID: "org-b"}

	status, body := callAs(t, srv, memberB, http.MethodGet, "/api/peers/PEERAAA1/policy", "")
	if status != http.StatusOK || !strings.Contains(body, `"mode":"ask_always"`) || !strings.Contains(body, `"org_id":"org-b"`) {
		t.Errorf("policy for a member of the second organization: %d %s", status, body)
	}

	if status, body := asConsole(t, srv, http.MethodPost, "/api/help/requests", `{"device_id":"PEERAAA1","message":"help"}`); status != http.StatusOK {
		t.Fatalf("help request: %d %s", status, body)
	}
	for _, org := range []string{"org-a", "org-b"} {
		if list, err := database.ListHelpRequests(db.HelpRequestFilter{OrgID: org}); err != nil || len(list) != 1 {
			t.Errorf("%s sees %d help requests (%v), want 1", org, len(list), err)
		}
	}
	if list, _ := database.ListHelpRequests(db.HelpRequestFilter{OrgID: "org"}); len(list) != 0 {
		t.Error("an organization whose id is part of another's sees the request")
	}

	for _, org := range []string{"org-a", "org-b"} {
		targets, terr := srv.resolveFleetTargets(nil, "PEERAAA1", fleetTargetOptions{org: org})
		if terr != nil || !slices.Contains(targets.Devices, "PEERAAA1") {
			t.Errorf("a task of %s doesn't reach the device: %+v", org, terr)
		}
		if err := database.Fleet().CreateFleetResource(&db.FleetResource{OrgID: org, Type: "printer", Name: "P-" + org, Address: "printer.example.invalid", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := srv.fleetResourcesOfDevice("PEERAAA1"); err != nil || len(list) != 2 {
		t.Errorf("resources of both organizations: %d %v, want 2", len(list), err)
	}

	saveEventWorkflow(t, srv, "org-b", `"type":"trigger_event","config":{"min_severity":"info"}`)
	res, err := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_two", Severity: "critical", DeviceID: "PEERAAA1", OrgID: "org-a"})
	if err != nil || res.Matched != 1 {
		t.Errorf("org-b's workflow on its device's alert: %+v %v, want one match", res, err)
	}
	res, _ = srv.StartEventWorkflows(WorkflowEvent{ID: "evt_wz", Source: "wazuh", Severity: "critical", DeviceID: "PEERAAA1", OrgID: "org-a"})
	if res.Matched != 0 {
		t.Errorf("org-b's workflow took an alert of org-a's Wazuh: %+v", res)
	}
}

// The access policy names the mode and the operators of a device's
// organizations only to an account that reads the policies of all of them:
// a technician sees neither, nor does an administrator who is a member of
// one of the two.
func TestOnlyPolicyReadersSeeTheOrganizationsOperators(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"org-a", "org-b"} {
		if err := database.SetOrgSetting(org, "policy_connection", `{"mode":"unattended"}`); err != nil {
			t.Fatal(err)
		}
		if err := database.SetOrgSetting(org, "policy_security", `{"allowed_operators":["anna.secret"]}`); err != nil {
			t.Fatal(err)
		}
	}
	const hidden, shown = `"org_mode":null,"org_operators":[]`, `"org_mode":"unattended","org_operators":["anna.secret"]`
	for _, saved := range []bool{false, true} {
		if saved {
			if err := database.SaveAccessPolicy(adminPolicy("PEERAAA1")); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			who  string
			id   Identity
			want string
		}{
			{"a technician of one organization", Identity{Username: "tina", Role: auth.RoleOperator, OrgID: "org-b"}, hidden},
			{"a server admin of one organization", Identity{Username: "sara", Role: auth.RoleServerAdmin, OrgID: "org-b"}, hidden},
			{"a global admin", Identity{Username: "gina", Role: auth.RoleGlobalAdmin}, shown},
			{"an admin", Identity{Username: "admin", Role: auth.RoleAdmin}, shown},
		} {
			status, body := callAs(t, srv, c.id, http.MethodGet, "/api/peers/PEERAAA1/access-policy", "")
			if status != http.StatusOK || !strings.Contains(body, c.want) {
				t.Errorf("%s, access policy saved %v: %d %s, want %s", c.who, saved, status, body, c.want)
			}
		}
	}
}

// The caller check and the heartbeat's unattended_access give the same
// answer for a device in two organizations, whatever the two set and
// whatever its own access policy says: off on the device wins unless every
// organization sets a mode of its own.
func TestCallerCheckAndHeartbeatAgreeForTwoOrganizations(t *testing.T) {
	srv, database := fleetServer(t)
	orgs := []string{"org-a", "org-b"}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	rule := func() string {
		policies, err := srv.policiesOfDevice("PEERAAA1", orgs)
		if err != nil {
			t.Fatal(err)
		}
		mode, operators, err := unattended.OrgInputs(policies)
		if err != nil {
			t.Fatal(err)
		}
		access, err := database.GetAccessPolicy("PEERAAA1")
		if err != nil {
			access = nil
		}
		return unattended.Evaluate(unattended.Input{Mode: mode, OrgOperators: operators, Access: unattended.FromDB(access), Caller: "anna", Now: time.Now()})
	}
	modes := []string{"", "unattended", "attended", "ask_always", "a later mode"}
	for _, row := range []string{"none", "the device's own", "off", "on"} {
		_ = database.DeleteAccessPolicy("PEERAAA1")
		var err error
		switch row {
		case "the device's own":
			err = database.SetAccessPolicyPasswordMarker("PEERAAA1", true)
		case "off", "on":
			p := &db.AccessPolicy{PeerID: "PEERAAA1", UnattendedEnabled: row == "on", UpdatedBy: "admin", UpdatedAt: httpx.TimeOf(time.Now())}
			err = database.SaveAccessPolicy(p)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range modes {
			for _, b := range modes {
				for org, mode := range map[string]string{"org-a": a, "org-b": b} {
					if err := database.SetOrgSetting(org, "policy_connection", fmt.Sprintf(`{"mode":%q}`, mode)); err != nil {
						t.Fatal(err)
					}
				}
				wire, ok := srv.unattendedAccessWire("PEERAAA1")
				decision := rule()
				// "none": nobody decided, and nobody gets in without asking
				if !ok || (wire == unattended.AccessOn) != (decision == unattended.Allow) {
					t.Errorf("modes %q and %q, access policy %s: the heartbeat says %q, the caller check %q", a, b, row, wire, decision)
				}
				if row == "off" && (a == "" || b == "") && decision == unattended.Allow {
					t.Errorf("modes %q and %q let a caller in although unattended access is off on the device", a, b)
				}
			}
		}
	}
}
