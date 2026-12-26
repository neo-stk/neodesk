package auth

import "testing"

func TestProRoleHasNoDevicePermissions(t *testing.T) {
	devicePerms := []string{
		PermDeviceView, PermDeviceConnect, PermDeviceEdit,
		PermDeviceDelete, PermDeviceBan, PermDeviceChangeID, PermDeviceConnectionMode,
	}
	for _, perm := range devicePerms {
		if RoleHasPermission(RolePro, perm) {
			t.Fatalf("pro role must not have %s", perm)
		}
	}
	if RoleHasPermission(RolePro, PermOrgManageDevices) {
		t.Fatal("pro role must not have org.manage_devices")
	}
}
