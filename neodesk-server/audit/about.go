package audit

import (
	"net"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Who an event is about, by its action: target and actor hold a device's
// ID for some, an account's name for others, and the number of a task, the
// key of a setting or an address for the rest. An action that is in none
// of the lists is about nobody. The name of an account can be the ID of a
// device, so nothing here is told by looking for one.
var (
	// aboutTarget: the target is a device
	aboutTarget = actions(
		ActionPeerBanned, ActionPeerUnbanned, ActionPeerDeleted, ActionPeerRevoked, ActionPeerRestored,
		ActionPeerUpdated, ActionPeerIDChanged, ActionPeerTagsUpdated, ActionConnectionModeChanged,
		ActionPeerRegistrationRejected, ActionConnectionDenied, ActionConnectionAllowed,
		ActionTelemetryCommandQueued, ActionFleetScanRequested,
		ActionOrgPeerCredentialSet, ActionOrgPeerCredentialClear, ActionOrgPeerCredentialFetch,
		ActionGuestSessionOpened, ActionGuestSessionClosed, ActionUSBStoragePluggedIn, ActionDiscDriveUsed,
		ActionAuditRecordsMissing, ActionServerAllowed, ActionServerWithdrawn, ActionHelpRequestCreated, ActionChatMessage,
		"device_key_replaced", "device_service_key_approved", "device_service_key_refused", "device_service_key_withdrawn",
		"device_enrolled", "device_pending", "device_approved", "device_rejected", "enrollment_rejection_cleared",
		"cdap_command_sent", "cdap_revoke", "clipboard_sync", "cdap_register_refused", "cdap_register",
		"cdap_command_response", "cdap_unregister",
		"token_bound", "pairing_code_redeemed", "support_session_grant_issued", "quick_support_device_removed",
	)
	// byDevice: the actor is a device, and the event is about it
	byDevice = actions(
		ActionTelemetrySnapshotError, ActionTelemetryCommandResult, ActionSysinfoUpdated, ActionSysinfoError,
		ActionEnrollmentPending, ActionUSBStoragePluggedIn, ActionDiscDriveUsed, ActionAuditRecordsMissing,
		ActionServerAllowed, ActionServerWithdrawn,
	)
	// inDetails: the details name the device as device_id, and the target
	// is the account
	inDetails = actions(
		"cdap_audio_started", "cdap_audio_ended", "cdap_file_started", "cdap_file_ended",
		"cdap_desktop_started", "cdap_desktop_ended", "cdap_terminal_started", "cdap_terminal_ended",
		"cdap_video_started", "cdap_video_ended",
	)
	// aboutAccount: the target is an account
	aboutAccount = actions(
		ActionAuthLogin, ActionAuthLoginFailed, ActionUserCreated, ActionUserUpdated, ActionUserDeleted,
	)
)

// notAnAccount are the actors that are no account.
var notAnAccount = actions("system", "api", "cdap", "mesh", "operator")

func actions(list ...Action) map[Action]bool {
	out := make(map[Action]bool, len(list))
	for _, a := range list {
		out[a] = true
	}
	return out
}

// about is the device the event is about, the account it is about and the
// account that acted; "" for none. An event about an account that also has
// a device keeps both.
func (e Event) about() (device, account, by string) {
	switch {
	case byDevice[e.Action]:
		device = e.Actor
	case aboutTarget[e.Action]:
		device = e.Target
	case inDetails[e.Action]:
		device, account = e.Details["device_id"], e.Target
	case aboutAccount[e.Action]:
		account = e.Target
	}
	if n := e.Details["peer_count"]; n != "" && n != "1" {
		device = "" // about several, and the target is the first
	}
	if !byDevice[e.Action] && !notAnAccount[Action(e.Actor)] && !strings.HasPrefix(e.Actor, "device:") && net.ParseIP(e.Actor) == nil {
		by = e.Actor
	}
	return device, account, by
}

// seenBy reports whether view reads the event.
func (e Event) seenBy(view *db.AuditView) bool {
	device, account, by := e.about()
	return view.Sees(device, e.Timestamp.Time, account, by)
}
