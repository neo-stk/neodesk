package db

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestChangePeerIDMovesAccessAndGroups: a device that changes its id keeps
// its unattended access policy, its direct grants, its device groups and
// its folder on both databases; nothing stays under the old id. Rows a
// device that once had the new id left behind give way to the moving
// device's (BUGS RV76).
func TestChangePeerIDMovesAccessAndGroups(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		store := database.(PanelGroupStore)
		const oldID, newID = "RV76OLD", "RV76NEW"
		if err := database.UpsertPeer(&Peer{ID: oldID, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		group := &DeviceGroup{Name: "RV76 group", SourceType: "manual"}
		if err := database.CreateDeviceGroup(group); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDeviceGroupPeers(group.GUID, []string{oldID, newID}); err != nil {
			t.Fatal(err)
		}
		folder := &Folder{Name: "RV76 folder"}
		if err := store.CreatePanelFolder(folder); err != nil {
			t.Fatal(err)
		}
		other := &Folder{Name: "RV76 other folder"}
		if err := store.CreatePanelFolder(other); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDevicePanelFolder(oldID, folder.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDevicePanelFolder(newID, other.ID); err != nil {
			t.Fatal(err)
		}
		user := &User{Username: "rv76user", PasswordHash: "x", Role: "viewer"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		if err := store.SetUserPeerGrants(user.ID, []string{oldID, newID}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []*AccessPolicy{
			{PeerID: oldID, UnattendedEnabled: true, AllowedOperators: "moving"},
			{PeerID: newID, UnattendedEnabled: false, AllowedOperators: "stale"},
		} {
			if err := database.SaveAccessPolicy(p); err != nil {
				t.Fatal(err)
			}
		}

		// What the server keeps for the device moves over a row left under the
		// new ID: a heartbeat that was under way when a device was deleted or
		// changed its ID writes its row after that.
		for _, prefix := range deviceKeys {
			for id, value := range map[string]string{oldID: "moving", newID: "stale"} {
				if err := database.SetConfig(prefix+id, value); err != nil {
					t.Fatal(err)
				}
			}
		}

		// A password stored for an organization is sealed for the ID: it opens
		// under no other one, and is not for the next device with the old ID
		rawExec(t, database, `INSERT INTO organizations (id, name, slug) VALUES ('org-1', 'Org', 'org')`)
		for _, id := range []string{oldID, newID} {
			rawExec(t, database, `INSERT INTO org_peer_credentials (org_id, peer_id, ciphertext, nonce) VALUES ('org-1', ?, 'c', 'n')`, id)
		}

		if err := database.ChangePeerID(oldID, newID, "client"); err != nil {
			t.Fatalf("ChangePeerID: %v", err)
		}

		if n := rowCount(t, database, "org_peer_credentials", "org_id", "org-1"); n != 0 {
			t.Errorf("%d passwords stored for organizations left", n)
		}
		for _, prefix := range deviceKeys {
			for id, want := range map[string]string{oldID: "", newID: "moving"} {
				if got, err := database.GetConfig(prefix + id); err != nil || got != want {
					t.Errorf("%s%s: %q, %v; want %q", prefix, id, got, err, want)
				}
			}
		}
		if members, err := store.ListDeviceGroupPeerIDs(group.GUID); err != nil || strings.Join(members, ",") != newID {
			t.Errorf("group members %q, %v; want %s", members, err, newID)
		}
		folders, err := store.ListPanelDeviceFolderAssignments()
		if err != nil {
			t.Fatal(err)
		}
		if _, left := folders[oldID]; left || folders[newID] != folder.ID {
			t.Errorf("folder assignments %v, want %s in folder %d", folders, newID, folder.ID)
		}
		if grants, err := store.ListPanelUserPeerGrants(user.ID); err != nil || strings.Join(grants, ",") != newID {
			t.Errorf("grants %q, %v; want %s", grants, err, newID)
		}
		moved, err := database.GetAccessPolicy(newID)
		if err != nil || moved == nil || !moved.UnattendedEnabled || moved.AllowedOperators != "moving" {
			t.Errorf("policy under the new id: %+v %v", moved, err)
		}
		// GetAccessPolicy answers a missing policy with the driver's no-rows error
		if left, _ := database.GetAccessPolicy(oldID); left != nil {
			t.Errorf("policy under the old id: %+v", left)
		}
	})
}

// TestChangePeerIDMovesTheApproval: an admin's approval of a device goes with
// it when its ID changes and names the new one; a refusal stays with its ID.
func TestChangePeerIDMovesTheApproval(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, c := range []struct{ id, to, status string }{{"RV77OLD", "RV77NEW", "approved"}, {"RV78OLD", "RV78NEW", "rejected"}} {
			if err := database.UpsertPeer(&Peer{ID: c.id, Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
			if err := database.SetConfig("enrollment_decision_"+c.id, `{"device_id":"`+c.id+`","status":"`+c.status+`","actor":"root"}`); err != nil {
				t.Fatal(err)
			}
			if err := database.ChangePeerID(c.id, c.to, "client"); err != nil {
				t.Fatal(err)
			}
			stays, goes := c.to, c.id
			if c.status == "rejected" {
				stays, goes = c.id, c.to
			}
			want := `{"actor":"root","device_id":"` + stays + `","status":"` + c.status + `"}`
			var got map[string]string
			raw, err := database.GetConfig("enrollment_decision_" + stays)
			if err != nil || json.Unmarshal([]byte(raw), &got) != nil {
				t.Fatalf("%s: decision of %s: %q, %v", c.status, stays, raw, err)
			}
			if sorted, _ := json.Marshal(got); string(sorted) != want {
				t.Errorf("%s: decision %s, want %s", c.status, sorted, want)
			}
			if left, err := database.GetConfig("enrollment_decision_" + goes); err != nil || left != "" {
				t.Errorf("%s: decision of %s: %q, %v; want none", c.status, goes, left, err)
			}
		}
	})
}

// TestChangePeerIDBackDropsStalePending: a device changed from A to B
// that enrolled under A meanwhile left pending_device_A; when the console
// changes it back to A, that entry goes, so the approved device takes
// sessions and leaves the pending list. Other pending entries stay (L241).
func TestChangePeerIDBackDropsStalePending(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		const idA, idB, other = "L241AAAA", "L241BBBB", "L241OTHER"
		if err := database.UpsertPeer(&Peer{ID: idA, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := database.ChangePeerID(idA, idB, "panel"); err != nil {
			t.Fatalf("ChangePeerID A to B: %v", err)
		}
		for _, id := range []string{idA, other} {
			if err := database.SetConfig("pending_device_"+id, `{"device_id":"`+id+`"}`); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.ChangePeerID(idB, idA, "panel"); err != nil {
			t.Fatalf("ChangePeerID B to A: %v", err)
		}
		if v, err := database.GetConfig("pending_device_" + idA); err != nil || v != "" {
			t.Fatalf("pending_device_%s = %q, %v after the change back", idA, v, err)
		}
		if v, err := database.GetConfig("pending_device_" + other); err != nil || v == "" {
			t.Fatalf("pending_device_%s = %q, %v, want it kept", other, v, err)
		}
	})
}

func TestChangePeerIDMovesFleetTargets(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		const oldID, newID = "FLEETOLD", "FLEETNEW"
		if err := database.UpsertPeer(&Peer{ID: oldID, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateDeviceGroup(&DeviceGroup{Name: "Lab FLEETOLD", SourceType: "manual"}); err != nil {
			t.Fatal(err)
		}
		fleet := database.Fleet()
		task := &FleetTask{Targets: "FLEETOLD; FLEETOLD2; group:FLEETOLD; tag:FLEETOLD"}
		group := &FleetTask{Targets: "Lab FLEETOLD"}
		resource := &FleetResource{OrgID: "org", Scope: "device", ScopeValue: "FLEETOLD OTHER"}
		for _, err := range []error{fleet.CreateFleetTask(task), fleet.CreateFleetTask(group), fleet.CreateFleetResource(resource),
			fleet.SaveFleetResourcesSent(oldID, "revision", 12), fleet.SaveFleetResourcesResult(oldID, 12, true, "revision", "[]"),
			database.ChangePeerID(oldID, newID, "panel")} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if got, err := fleet.GetFleetTask(task.ID); err != nil || got.Targets != "FLEETNEW, FLEETOLD2, group:FLEETOLD, tag:FLEETOLD" {
			t.Errorf("task: %+v %v", got, err)
		}
		if got, err := fleet.GetFleetTask(group.ID); err != nil || got.Targets != group.Targets {
			t.Errorf("group: %+v %v", got, err)
		}
		if got, err := fleet.GetFleetResource(resource.OrgID, resource.ID); err != nil || got.ScopeValue != "FLEETNEW, OTHER" {
			t.Errorf("resource: %+v %v", got, err)
		}
		if got, err := fleet.GetFleetDeviceResources(newID); err != nil || got == nil || got.Applied != "revision" {
			t.Errorf("delivery: %+v %v", got, err)
		}
	})
}
