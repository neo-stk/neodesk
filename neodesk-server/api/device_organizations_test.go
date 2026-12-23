package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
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
