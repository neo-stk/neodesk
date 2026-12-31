package db

import "encoding/json"

// What a permanent delete (HardDeletePeer) removes with the device besides
// its row and its device tokens: everything the server keeps of that
// install, so that a new install that takes the same ID starts with none
// of it (L464). The device's history (audit, connections, availability,
// help requests, billing) stays.

// deviceConfigPrefixes are the server_config keys kept per device: its
// telemetry sequences, whether its app seals recordings, public key, key request and refusal, its background
// service's key, second factor, name, sync mode, bundle, CDAP manifest, mesh
// node and group with what its MeshAgent last said, quick support mark, the
// strategy options a RustDesk client got, the hybrid key its packets are
// sealed to, the key exchange it last ran, the mark that its app was
// deleted while its service runs, and its security-chip attestation record.
// They go with the device, and move with it when its ID changes.
var deviceConfigPrefixes = []string{
	"telemetry_seq_", "telemetry_service_seq_", "telemetry_root_seq_", "telemetry_recording_seq_", "recording_seal_", "device_public_key_", "device_key_request_", "device_key_refused_", "device_service_key_",
	"device_totp_secret_", "device_totp_enabled_", "device_display_name_", "device_sync_mode_", "device_bundle_id_",
	"cdap_manifest_", "mesh_node_id_", "mesh_group_id_", "mesh_last_msg_", "mesh_coreinfo_", "mesh_netinfo_",
	"quick_support_device_", "strategy_sent_", "device_packet_key_", "kx_seen_", "app_missing_",
	"device_attest_rec_", "device_attest_pending_",
}

// deviceRowTables are the tables with rows of the device: its passwords
// stored for organizations, its organization, its access policy and
// password, the accounts' grants, its groups and folder, its connection
// policy and commands, its telemetry and metrics.
var deviceRowTables = []struct{ table, column string }{
	{"org_peer_credentials", "peer_id"},
	{"org_devices", "device_id"},
	{"access_policies", "peer_id"},
	{"user_peer_grants", "peer_id"},
	{"device_group_members", "peer_id"},
	{"device_folder_assignments", "device_id"},
	{"device_connection_policies", "device_id"},
	{"device_connection_mode_commands", "device_id"},
	{"device_telemetry_snapshots", "device_id"},
	{"device_telemetry_commands", "device_id"},
	{"peer_metrics", "peer_id"},
	{"fleet_device_resources", "device_id"},
	{"fleet_compliance", "device_id"},
	{"device_passwords", "device_id"},
	{"device_response_actions", "device_id"},
	{"device_response_state", "device_id"},
	{"device_response_auto", "device_id"},
}

// deviceConfigKeys are the server_config keys of the device id.
func deviceConfigKeys(id string) []any {
	keys := make([]any, len(deviceConfigPrefixes))
	for i, prefix := range deviceConfigPrefixes {
		keys[i] = prefix + id
	}
	return keys
}

// enrollmentDecisionPrefix is the server_config key of what an admin decided
// on a device that asked to join.
const enrollmentDecisionPrefix = "enrollment_decision_"

// movedApproval is a stored approval as it reads under the device's new ID;
// false for a refusal, which stays with the ID it was given for.
func movedApproval(stored, newID string) (string, bool) {
	var decision map[string]json.RawMessage
	var status string
	if json.Unmarshal([]byte(stored), &decision) != nil || json.Unmarshal(decision["status"], &status) != nil || status != "approved" {
		return "", false
	}
	id, err := json.Marshal(newID)
	if err != nil {
		return "", false
	}
	decision["device_id"] = id
	moved, err := json.Marshal(decision)
	return string(moved), err == nil
}

// peerIDStatement is a statement of an ID change (cascadePeerIDInTx).
type peerIDStatement struct {
	query string
	args  []any
}
