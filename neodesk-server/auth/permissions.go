// Each permission is a dot-separated action string: "resource.action".
// Roles map to a set of granted permissions via DefaultRolePermissions.
// Custom overrides are stored in the role_permissions DB table.

package auth

import (
	"slices"
	"strings"
)

// Permission constants define every discrete action in the system.
const (
	// Device permissions
	PermDeviceView           = "device.view"
	PermDeviceConnect        = "device.connect"
	PermGuestCreate          = "guest.create"
	PermDeviceEdit           = "device.edit"   // notes, tags, display name
	PermDeviceDelete         = "device.delete" // soft-delete + revoke
	PermDeviceBan            = "device.ban"    // ban/unban
	PermDeviceChangeID       = "device.change_id"
	PermDeviceConnectionMode = "device.connection_mode" // normal <-> incoming-only
	// Saved sign-in (L469): use the account name and password saved for a
	// device to sign in at its lock screen, and set, replace or clear them.
	// Only the super admins hold them unless a role is given them.
	PermDeviceSigninUse     = "device.signin_use"
	PermDeviceSigninManage  = "device.signin_manage"
	PermRemoteTargetView    = "remote_target.view"
	PermRemoteTargetConnect = "remote_target.connect"
	PermRemoteTargetEdit    = "remote_target.edit"
	PermRemoteTargetDelete  = "remote_target.delete"
	PermRemoteTargetTest    = "remote_target.test"

	// Device passwords set from the console: set, generate, change and
	// remove them and their policies; connect with them without seeing
	// them; show them readable. Only the super admins hold them unless a
	// role is given them.
	PermDevicePasswordSet  = "device.password_set"
	PermDevicePasswordUse  = "device.password_use"
	PermDevicePasswordView = "device.password_view"

	// User management permissions
	PermUserView   = "user.view"
	PermUserCreate = "user.create"
	PermUserEdit   = "user.edit"
	PermUserDelete = "user.delete"
	// PermUserSecurity is the sign-in security of other accounts: a
	// temporary password, a password change at the next sign-in, unlocking
	// an account locked after failed sign-ins, requiring or resetting its
	// two-factor sign-in and new recovery codes.
	PermUserSecurity = "user.security"
	// PermUserImpersonate is "Sign in as": looking at the console as an
	// account with fewer rights, read-only. Only the super admins hold it
	// unless a role is given it.
	PermUserImpersonate = "user.impersonate"
	// PermUserPersonalData is exporting everything the server keeps about
	// one account as a file, and erasing the account with its personal
	// data in the records that stay. Only the super admins hold it unless
	// a role is given it.
	PermUserPersonalData = "user.personal_data"

	// Server configuration
	PermServerConfig      = "server.config"      // read/write server_config
	PermServerKeys        = "server.keys"        // manage API keys
	PermServerAttestation = "server.attestation" // run/view server performance attestation

	// Organization permissions
	PermOrgCreate        = "org.create"
	PermOrgEdit          = "org.edit"
	PermOrgDelete        = "org.delete"
	PermOrgManageUsers   = "org.manage_users"
	PermOrgManageDevices = "org.manage_devices"

	// Audit + monitoring
	PermAuditView     = "audit.view"
	PermMetricsView   = "metrics.view"
	PermBlocklistEdit = "blocklist.edit"

	// CDAP
	PermCDAPView     = "cdap.view"
	PermCDAPCommand  = "cdap.command"
	PermCDAPTerminal = "cdap.terminal"
	PermCDAPFiles    = "cdap.files"

	// MeshCentral compatibility (NeoCore / MeshAgent)
	PermMeshTerminal = "mesh.terminal"
	PermMeshFiles    = "mesh.files"
	PermMeshPower    = "mesh.power"

	// NeoDesk agent console tools: the terminal and the files. The screen,
	// the input and the clipboard are remote control (device.connect), the
	// lists of services, processes and events device.view.
	PermAgentTerminal = "agent.terminal"
	PermAgentFiles    = "agent.files"

	// PermDeviceShell opens a shell on a device in the web viewer's
	// terminal session (A281), apart from Connect to devices: a devices
	// without a desktop vouches it, and the browser bridge lets a terminal
	// session through only with it.
	PermDeviceShell = "device.shell"

	// Enrollment
	PermEnrollmentManage  = "enrollment.manage"
	PermEnrollmentApprove = "enrollment.approve"

	// Chat (A242): Support chat with the people at computers, Team chat
	// between console accounts, assigning support conversations, the
	// shared canned replies and the teams of Team chat.
	PermChatSupport      = "chat.support"
	PermChatTeam         = "chat.team"
	PermChatAssign       = "chat.assign"
	PermChatCannedManage = "chat.canned_manage"
	PermChatTeamsManage  = "chat.teams_manage"
	// PermChatAccess is the one chat permission before A242. It is no
	// permission of its own any more: a role override or an API token that
	// still names it means Support chat and Team chat (LegacyPermissions).
	PermChatAccess = "chat.access"

	// Branding
	PermBrandingEdit = "branding.edit"

	// Billing / commercialization
	PermBillingView    = "billing.view"
	PermBillingManage  = "billing.manage"
	PermBillingReports = "billing.reports"
	PermBillingExport  = "billing.export"

	// Recordings kept on the server: list and play them, download them
	// as files, delete them, and edit the rules (off, on request, always)
	// and the retention. The storage settings are server.config.
	PermRecordingView     = "recording.view"
	PermRecordingDownload = "recording.download"
	PermRecordingDelete   = "recording.delete"
	PermRecordingManage   = "recording.manage"
	// PermRecordingHold sets and lifts legal holds on recordings: a held
	// recording outlives its retention and can't be deleted. Seeing a hold
	// needs only recording.view. Only the super admins hold it unless a
	// role is given it.
	PermRecordingHold = "recording.hold"

	// Device fields (console/devicefields): PermDeviceFieldsEdit sets and
	// clears the values of the fields an account sees, and with a
	// server-level role (or as an organization's owner or admin) defines
	// fields. The roles that edit devices hold it. PermDeviceFieldsRestricted
	// sees the fields marked restricted and their values; the super admins
	// and global admins hold it.
	PermDeviceFieldsEdit       = "device.fields_edit"
	PermDeviceFieldsRestricted = "device.fields_restricted"

	// PermAuditVerify runs the check of the audit log's hash chain
	// (POST /api/settings/audit/verify), which also needs audit.view. The
	// admin roles hold it: super admins, server admins and global admins.
	PermAuditVerify = "audit.verify"

	// PermDeviceSecurityView sees the security data of the devices an
	// account may see: the Wazuh agent linked to a device and its state
	// (GET /api/devices/{id}/wazuh), later its alerts, vulnerabilities and
	// configuration checks. The admin roles hold it: super admins, server
	// admins and global admins.
	PermDeviceSecurityView = "device.security_view"

	// PermDeviceRespond takes the response actions on the devices an
	// account may manage: end their sessions, block and allow new
	// sessions, lock the screen, message the user (api/response.go).
	// PermDeviceIsolate isolates a device from the network and releases
	// it, which cuts the device off from everything but NeoDesk and Wazuh.
	// The admin roles hold both: super admins and global admins.
	PermDeviceRespond = "device.respond"
	PermDeviceIsolate = "device.isolate"

	// PermWazuhManage manages the Wazuh connections an account reaches
	// (console/routes/wazuh), as server.config does, and opens nothing
	// else: an organization's admin gets its organization's connections
	// without every server setting.
	PermWazuhManage = "wazuh.manage"
)

// AllPermissions is the complete list of permission strings for validation.
var AllPermissions = []string{
	PermDeviceView, PermDeviceConnect, PermGuestCreate, PermDeviceEdit, PermDeviceDelete,
	PermDeviceBan, PermDeviceChangeID, PermDeviceConnectionMode,
	PermDeviceSigninUse, PermDeviceSigninManage,
	PermRemoteTargetView, PermRemoteTargetConnect, PermRemoteTargetEdit,
	PermRemoteTargetDelete, PermRemoteTargetTest,
	PermUserView, PermUserCreate, PermUserEdit, PermUserDelete,
	PermUserSecurity, PermUserImpersonate, PermUserPersonalData,
	PermServerConfig, PermServerKeys, PermServerAttestation,
	PermOrgCreate, PermOrgEdit, PermOrgDelete, PermOrgManageUsers, PermOrgManageDevices,
	PermAuditView, PermMetricsView, PermBlocklistEdit,
	PermCDAPView, PermCDAPCommand, PermCDAPTerminal, PermCDAPFiles,
	PermMeshTerminal, PermMeshFiles, PermMeshPower,
	PermAgentTerminal, PermAgentFiles,
	PermEnrollmentManage, PermEnrollmentApprove,
	PermChatSupport, PermChatTeam, PermChatAssign, PermChatCannedManage, PermChatTeamsManage,
	PermBrandingEdit,
	PermBillingView, PermBillingManage, PermBillingReports, PermBillingExport,
	PermRecordingView, PermRecordingDownload, PermRecordingDelete, PermRecordingManage,
	PermDevicePasswordSet, PermDevicePasswordUse, PermDevicePasswordView,
	PermDeviceShell,
	PermRecordingHold,
	PermDeviceFieldsEdit, PermDeviceFieldsRestricted,
	PermAuditVerify,
	PermDeviceSecurityView,
	PermDeviceRespond, PermDeviceIsolate,
	PermWazuhManage,
}

// DefaultRolePermissions maps each built-in role to its default set of permissions.
// Custom overrides from the DB take precedence.
//
// Role scoping:
//
//	super_admin  — all permissions, manages other super admins
//	server_admin — server infrastructure only, read-only user list
//	global_admin — all-org user/device/org management, NO server access
//	admin        — legacy alias, equivalent to super_admin
//	operator     — technician: daily support work on devices, sessions, requests and chat
//	viewer       — read-only support, monitoring and log pages
//	pro          — API-only RustDesk PRO activation; no device or org device access
var DefaultRolePermissions = map[string]map[string]bool{
	RoleSuperAdmin: buildPermMap(AllPermissions),
	RoleAdmin:      buildPermMap(AllPermissions), // legacy admin = super_admin

	// Server Admin: infrastructure + monitoring, read-only user visibility.
	// Cannot create/edit/delete users, cannot manage orgs.
	RoleServerAdmin: buildPermMap([]string{
		PermServerConfig, PermServerKeys, PermServerAttestation,
		PermBlocklistEdit,
		PermUserView,   // read-only
		PermDeviceView, // read-only
		PermRemoteTargetView,
		PermAuditView, PermAuditVerify,
		PermMetricsView,
		PermEnrollmentManage,
		PermDeviceSecurityView,
	}),

	// Global Admin: all user/org management, NO server config/keys.
	RoleGlobalAdmin: buildPermMap([]string{
		PermUserView, PermUserCreate, PermUserEdit, PermUserDelete, PermUserSecurity,
		PermOrgCreate, PermOrgEdit, PermOrgDelete, PermOrgManageUsers, PermOrgManageDevices,
		PermDeviceView, PermDeviceConnect, PermDeviceEdit, PermDeviceDelete,
		PermGuestCreate,
		PermDeviceBan, PermDeviceChangeID, PermDeviceConnectionMode,
		PermRemoteTargetView, PermRemoteTargetConnect, PermRemoteTargetEdit,
		PermRemoteTargetDelete, PermRemoteTargetTest,
		PermAuditView, PermMetricsView,
		PermCDAPView, PermCDAPCommand, PermCDAPTerminal, PermCDAPFiles,
		PermMeshTerminal, PermMeshFiles, PermMeshPower,
		PermAgentTerminal, PermAgentFiles,
		PermChatSupport, PermChatTeam, PermChatAssign, PermChatCannedManage, PermChatTeamsManage,
		PermEnrollmentManage, PermEnrollmentApprove,
		PermBrandingEdit,
		PermBillingView, PermBillingManage, PermBillingReports, PermBillingExport,
		PermRecordingView, PermRecordingDownload, PermRecordingDelete, PermRecordingManage,
		PermDeviceShell,
		PermDeviceFieldsEdit, PermDeviceFieldsRestricted,
		PermAuditVerify,
		PermDeviceSecurityView,
		PermDeviceRespond, PermDeviceIsolate,
	}),

	// Technician: the daily support pages (devices, remote sessions, help
	// requests, tickets, chat, network tools) and nothing an admin
	// manages. billing.reports is the work report after a billed session
	// in the remote viewer, not the Billing page (billing.view).
	RoleOperator: buildPermMap([]string{
		PermDeviceView, PermDeviceConnect, PermDeviceEdit, PermDeviceConnectionMode,
		PermRemoteTargetView, PermRemoteTargetConnect, PermRemoteTargetTest,
		PermGuestCreate,
		PermMeshPower,
		PermChatSupport, PermChatTeam, PermChatAssign,
		PermBillingReports,
		PermDeviceFieldsEdit,
	}),
	// Viewer: the support pages and the monitoring and log pages, read-only.
	// IoT devices (cdap.view) are for admins.
	RoleViewer: buildPermMap([]string{
		PermDeviceView,
		PermRemoteTargetView,
		PermAuditView, PermMetricsView,
		PermChatSupport, PermChatTeam,
	}),
	RolePro:         buildPermMap([]string{}),
	RoleGuestIssuer: buildPermMap([]string{PermDeviceView, PermGuestCreate}),
	// Device credentials authenticate an agent to its own transport only.
	// They never confer panel/API permissions.
	RoleDevice: buildPermMap([]string{}),
}

// buildPermMap converts a slice of permission strings into a lookup map.
func buildPermMap(perms []string) map[string]bool {
	m := make(map[string]bool, len(perms))
	for _, p := range perms {
		m[p] = true
	}
	return m
}

// IsProRole returns true for the API-only RustDesk PRO activation role.
func IsProRole(role string) bool {
	return role == RolePro
}

// ProRoleBlocksPermission reports permissions the pro role must never hold,
// even via DB overrides (device inventory and org device assignment).
func ProRoleBlocksPermission(permission string) bool {
	return strings.HasPrefix(permission, "device.") ||
		strings.HasPrefix(permission, "remote_target.") ||
		permission == PermOrgManageDevices
}

// RoleHasPermission checks whether a role (by name) has a specific permission
// according to default role mappings. Returns true for super_admin and legacy admin.
// The overrides of the role_permissions table are not part of it.
func RoleHasPermission(role, permission string) bool {
	if IsDeviceRole(role) {
		return false
	}
	if IsProRole(role) && ProRoleBlocksPermission(permission) {
		return false
	}
	if IsSuperAdminRole(role) {
		return true
	}
	perms, ok := DefaultRolePermissions[role]
	if !ok {
		return false
	}
	return perms[permission]
}

// LegacyPermissions are permission names of older versions, each with the
// permissions it stands for now. A stored role override or an API token
// that still names one is read as those (ExpandLegacy); the migrations
// write the new names.
var LegacyPermissions = map[string][]string{
	PermChatAccess: {PermChatSupport, PermChatTeam},
}

// ExpandLegacy is the permission's current names: the ones a legacy name
// stands for, else the name itself.
func ExpandLegacy(permission string) []string {
	if now, ok := LegacyPermissions[permission]; ok {
		return now
	}
	return []string{permission}
}

// ValidPermission returns true if the given string is a recognized permission.
func ValidPermission(p string) bool {
	return slices.Contains(AllPermissions, p)
}
