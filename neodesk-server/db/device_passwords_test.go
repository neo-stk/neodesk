package db

import (
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

func testDevicePassword(id string, serial int64) *DevicePassword {
	return &DevicePassword{DeviceID: id, Nonce: "n", Cipher: "c", KeyID: "s1", Salt: "salt-" + id,
		Serial: serial, Op: DevicePasswordOpSet, Source: "typed", Reason: "manual",
		State: DevicePasswordPending, SetAt: "2026-11-29T10:00:00Z", SetBy: "admin"}
}

// TestDevicePasswordRowsFollowWhatTheDeviceReports: a device password is
// stored and read back as written; an acknowledgement of another serial
// changes nothing; applied drops the password before it, changed marks
// it, and a confirmed clear removes the row; a permanent delete and an ID
// change leave no password (it is sealed for the ID), on SQLite and
// PostgreSQL.
func TestDevicePasswordRowsFollowWhatTheDeviceReports(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, id := range []string{"PWDEV1", "PWDEV2", "PWDEV3"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := database.GetDevicePassword("PWDEV1"); err != nil || got != nil {
			t.Fatalf("before a save: %+v %v", got, err)
		}
		row := testDevicePassword("PWDEV1", 5)
		row.PrevNonce, row.PrevCipher, row.PrevSalt = "pn", "pc", "ps"
		if err := database.SaveDevicePassword(row); err != nil {
			t.Fatal(err)
		}
		got, err := database.GetDevicePassword("PWDEV1")
		if err != nil || got == nil || *got != *row {
			t.Fatalf("read back: %+v %v, want %+v", got, err, row)
		}
		if _, changed, err := database.AckDevicePassword("PWDEV1", 4, DevicePasswordApplied, "", "t1"); err != nil || changed {
			t.Fatalf("an older serial changed the row: %v %v", changed, err)
		}
		after, changed, err := database.AckDevicePassword("PWDEV1", 5, DevicePasswordApplied, "", "2026-11-29T10:01:00Z")
		if err != nil || !changed || after.State != DevicePasswordApplied || after.AppliedAt != "2026-11-29T10:01:00Z" || after.PrevCipher != "" {
			t.Fatalf("applied: %+v %v %v", after, changed, err)
		}
		if stored, _ := database.GetDevicePassword("PWDEV1"); stored == nil || stored.State != DevicePasswordApplied || stored.PrevSalt != "" {
			t.Fatalf("applied not stored: %+v", stored)
		}
		if _, changed, _ := database.AckDevicePassword("PWDEV1", 5, DevicePasswordApplied, "", "t2"); changed {
			t.Fatal("a repeated applied changed the row")
		}
		if _, changed, _ := database.AckDevicePassword("PWDEV1", 5, DevicePasswordRefused, "locked", "t2"); changed {
			t.Fatal("a refusal after applied changed the row")
		}
		after, changed, _ = database.AckDevicePassword("PWDEV1", 5, DevicePasswordChanged, "", "2026-11-29T11:00:00Z")
		if !changed || after.State != DevicePasswordChanged || after.ChangedAt != "2026-11-29T11:00:00Z" {
			t.Fatalf("changed: %+v %v", after, changed)
		}
		if stored, _ := database.GetDevicePassword("PWDEV1"); stored == nil || stored.State != DevicePasswordChanged {
			t.Fatalf("changed not stored: %+v", stored)
		}

		clear := testDevicePassword("PWDEV1", 6)
		clear.Op, clear.Nonce, clear.Cipher = DevicePasswordOpClear, "", ""
		if err := database.SaveDevicePassword(clear); err != nil {
			t.Fatal(err)
		}
		if _, changed, _ := database.AckDevicePassword("PWDEV1", 6, DevicePasswordApplied, "", "t3"); !changed {
			t.Fatal("the clear was not taken")
		}
		if got, _ := database.GetDevicePassword("PWDEV1"); got != nil {
			t.Fatalf("a confirmed clear left %+v", got)
		}

		if err := database.SaveDevicePassword(testDevicePassword("PWDEV2", 1)); err != nil {
			t.Fatal(err)
		}
		after, changed, _ = database.AckDevicePassword("PWDEV2", 1, DevicePasswordRefused, "locked", "t")
		if !changed || after.State != DevicePasswordRefused || after.StateReason != "locked" {
			t.Fatalf("refused: %+v %v", after, changed)
		}
		if err := database.MarkDevicePasswordDelivered("PWDEV2", 1, "2026-11-29T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if got, _ := database.GetDevicePassword("PWDEV2"); got == nil || got.DeliveredAt != "2026-11-29T12:00:00Z" {
			t.Fatalf("delivered: %+v", got)
		}
		if list, err := database.ListDevicePasswords(); err != nil || len(list) != 1 || list[0].DeviceID != "PWDEV2" {
			t.Fatalf("list: %+v %v", list, err)
		}
		if err := database.HardDeletePeer("PWDEV2"); err != nil {
			t.Fatal(err)
		}
		if got, _ := database.GetDevicePassword("PWDEV2"); got != nil {
			t.Error("a permanently deleted device keeps its device password")
		}

		if err := database.SaveDevicePassword(testDevicePassword("PWDEV3", 1)); err != nil {
			t.Fatal(err)
		}
		if err := database.SaveDevicePasswordPolicy(&DevicePasswordPolicy{TargetType: DevicePasswordTargetDevice, TargetID: "PWDEV3", RotateDays: 7}); err != nil {
			t.Fatal(err)
		}
		if err := database.ChangePeerID("PWDEV3", "PWDEV9", "test"); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"PWDEV3", "PWDEV9"} {
			if got, _ := database.GetDevicePassword(id); got != nil {
				t.Errorf("after an ID change %s has a device password", id)
			}
		}
		if p, _ := database.GetDevicePasswordPolicy(DevicePasswordTargetDevice, "PWDEV9"); p == nil || p.RotateDays != 7 {
			t.Errorf("the device's policy did not follow the ID change: %+v", p)
		}
		if err := database.HardDeletePeer("PWDEV9"); err != nil {
			t.Fatal(err)
		}
		if p, _ := database.GetDevicePasswordPolicy(DevicePasswordTargetDevice, "PWDEV9"); p != nil {
			t.Error("a permanently deleted device keeps its device password policy")
		}
	})
}

// TestDevicePasswordPoliciesAndTargets: policies are stored per target
// and read back; the devices of a group, folder and organization and the
// memberships of a device are found, soft-deleted devices left out; an
// ended session after a time is seen from the relay's end and from the
// device's own report, on SQLite and PostgreSQL.
func TestDevicePasswordPoliciesAndTargets(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, id := range []string{"TGT1", "TGT2", "TGT3"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		rawExec(t, database, `INSERT INTO organizations (id, name, slug) VALUES ('org-1', 'Org', 'org')`)
		rawExec(t, database, `INSERT INTO device_groups (id, guid, name) VALUES (1, 'g-1', 'Group')`)
		rawExec(t, database, `INSERT INTO folders (id, name) VALUES (7, 'Folder')`)
		rawExec(t, database, `INSERT INTO device_group_members (device_group_id, peer_id) VALUES (1, 'TGT1')`)
		rawExec(t, database, `INSERT INTO device_group_members (device_group_id, peer_id) VALUES (1, 'TGT3')`)
		rawExec(t, database, `INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('TGT2', 7)`)
		rawExec(t, database, `INSERT INTO org_devices (org_id, device_id) VALUES ('org-1', 'TGT1')`)
		rawExec(t, database, `INSERT INTO org_devices (org_id, device_id) VALUES ('org-1', 'TGT2')`)
		if err := database.DeletePeer("TGT3"); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			kind, id string
			want     string
		}{
			{DevicePasswordTargetDevice, "TGT1", "TGT1"},
			{DevicePasswordTargetDevice, "TGT3", ""},
			{DevicePasswordTargetGroup, "g-1", "TGT1"},
			{DevicePasswordTargetFolder, "7", "TGT2"},
			{DevicePasswordTargetOrg, "org-1", "TGT1,TGT2"},
			{DevicePasswordTargetOrg, "org-2", ""},
		} {
			ids, err := database.DevicePasswordTargetDevices(c.kind, c.id)
			if err != nil {
				t.Fatalf("%s %s: %v", c.kind, c.id, err)
			}
			if got := strings.Join(ids, ","); got != c.want {
				t.Errorf("%s %s: %q, want %q", c.kind, c.id, got, c.want)
			}
		}
		if _, err := database.DevicePasswordTargetDevices("site", "x"); err == nil {
			t.Error("an unknown target was taken")
		}
		m, err := database.DeviceMembershipsOf("TGT1")
		if err != nil || m.FolderID != 0 || strings.Join(m.GroupGUIDs, ",") != "g-1" || strings.Join(m.OrgIDs, ",") != "org-1" {
			t.Fatalf("memberships of TGT1: %+v %v", m, err)
		}
		if m, _ := database.DeviceMembershipsOf("TGT2"); m.FolderID != 7 {
			t.Fatalf("memberships of TGT2: %+v", m)
		}

		policy := &DevicePasswordPolicy{TargetType: DevicePasswordTargetFolder, TargetID: "7", Generate: true, RotateDays: 30, RotateAfterSession: true, UpdatedAt: "t", UpdatedBy: "admin"}
		if err := database.SaveDevicePasswordPolicy(policy); err != nil {
			t.Fatal(err)
		}
		if got, err := database.GetDevicePasswordPolicy(DevicePasswordTargetFolder, "7"); err != nil || got == nil || *got != *policy {
			t.Fatalf("policy: %+v %v", got, err)
		}
		policy.Generate, policy.RotateDays = false, 0
		if err := database.SaveDevicePasswordPolicy(policy); err != nil {
			t.Fatal(err)
		}
		if list, err := database.ListDevicePasswordPolicies(); err != nil || len(list) != 1 || list[0].Generate || list[0].RotateDays != 0 || !list[0].RotateAfterSession {
			t.Fatalf("list: %+v %v", list, err)
		}
		if gone, err := database.DeleteDevicePasswordPolicy(DevicePasswordTargetFolder, "7"); err != nil || !gone {
			t.Fatalf("delete: %v %v", gone, err)
		}
		if got, _ := database.GetDevicePasswordPolicy(DevicePasswordTargetFolder, "7"); got != nil {
			t.Fatal("deleted policy still there")
		}

		before := time.Now().UTC().Add(-time.Minute)
		if ended, err := database.DeviceSessionEndedSince("TGT1", before); err != nil || ended {
			t.Fatalf("no session yet: %v %v", ended, err)
		}
		if _, err := database.StartPeerConnectionSession(&PeerConnectionSession{HostID: "TGT1", PeerID: "VIEWER", Transport: "relay", RelayUUID: "relay-1", StartedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
		if ended, _ := database.DeviceSessionEndedSince("TGT1", before); ended {
			t.Fatal("a running session counted as ended")
		}
		if err := database.EndPeerConnectionSessionByRelay("relay-1"); err != nil {
			t.Fatal(err)
		}
		if ended, _ := database.DeviceSessionEndedSince("TGT1", before); !ended {
			t.Fatal("the relay's end was not seen")
		}
		if ended, _ := database.DeviceSessionEndedSince("TGT1", time.Now().UTC().Add(time.Hour)); ended {
			t.Fatal("a session that ended before the time counted")
		}
		if _, err := database.InsertAuditConnection(&AuditConnection{HostID: "TGT2", PeerID: "VIEWER", Action: "close"}); err != nil {
			t.Fatal(err)
		}
		if ended, _ := database.DeviceSessionEndedSince("TGT2", before); !ended {
			t.Fatal("the device's report of a closed connection was not seen")
		}
	})
}
