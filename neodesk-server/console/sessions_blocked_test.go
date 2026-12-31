package console

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The remote relay's block check reads the block through the API server
// and fails when the block can't be read.
func TestRelayReadsTheBlockThroughTheAPI(t *testing.T) {
	sdb := storetest.Migrated(t)
	w, gdb, _ := apiWorld(t, sdb, false)
	for _, id := range []string{"BLOCKED1", "OPEN1"} {
		if err := gdb.UpsertPeer(&db.Peer{ID: id, UUID: "u-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := gdb.Response().SaveResponseState(&db.ResponseState{DeviceID: "BLOCKED1", Revision: 1, Blocked: true}, 0); err != nil {
		t.Fatal(err)
	}
	blocked := sessionsBlockedBy(w.s.Deps().GoAPI)
	ctx := context.Background()
	if got, err := blocked(ctx, "BLOCKED1"); err != nil || !got {
		t.Errorf("blocked device: %v %v", got, err)
	}
	if got, err := blocked(ctx, "OPEN1"); err != nil || got {
		t.Errorf("device without a block: %v %v", got, err)
	}
	// An organization that refuses unverified devices counts like the block
	if err := gdb.CreateOrganization(&db.Organization{ID: "org-chip", Name: "Org", Slug: "org-chip"}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-chip", DeviceID: "OPEN1"}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.SetOrgSetting("org-chip", "policy_security", `{"refuse_unverified_sessions":true}`); err != nil {
		t.Fatal(err)
	}
	if got, err := blocked(ctx, "OPEN1"); err != nil || !got {
		t.Errorf("unverified device of an organization that refuses it: %v %v", got, err)
	}
	if _, err := sdb.Exec(ctx, `DROP TABLE device_response_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := blocked(ctx, "OPEN1"); err == nil {
		t.Error("an unreadable block was taken as none")
	}
}
