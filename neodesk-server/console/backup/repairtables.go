package backup

import "slices"

// repairClass says what a repair may do with a table that can't be read.
type repairClass int

const (
	// repairRefused is a table a repair never empties: an empty one would
	// give somebody more access, or end what it protects or remembers
	// (blocks, revoked tokens, sign-in rules, approvals, policies, the links
	// to other systems). It is the class of a table that isn't sorted.
	repairRefused repairClass = iota
	// repairFill is a table a repair empties and a restore fills again.
	repairFill
	// repairOnly is a table a repair empties and no restore fills: its rows
	// of an earlier day would do something again (sign somebody in, send a
	// message, run a command).
	repairOnly
)

// repairTables sorts the tables of the database. Every table has to be in
// one of the lists (TestTheStartRepairsADamagedDatabase): before you add one
// to filled or emptied, make sure that nobody may do more while it is empty.
var repairTables = func() map[string]repairClass {
	out := map[string]repairClass{}
	for class, names := range map[repairClass][]string{
		repairFill: {
			// what people wrote and set up for themselves
			"account_profile", "address_books", "org_address_books", "user_avatars", "user_dashboards", "user_preferences",
			"branding_config", "branding_profiles", "chat_canned", "chat_message_edits", "chat_messages", "chat_reactions", "chat_reads",
			"help_requests", "saved_reports", "studio_flows", "ticket_attachments", "ticket_comments", "tickets", "mailintake_tickets",
			"network_checks", "network_targets", "remote_commands",
			// the log and the history of what happened
			"activity_sessions", "activity_summaries", "alert_history", "audit_alarms", "audit_connections", "audit_files", "audit_log",
			"agent_bundle_builds", "billing_session_ledger", "billing_work_reports", "dlp_events", "email_notification_log",
			"fleet_run_events", "notification_reads", "peer_availability_events", "peer_connection_sessions",
			"server_events", "ticketsync_log",
			// what the devices and the agents report again by themselves
			"companion_seen", "companion_update_devices", "device_field_values", "device_inventory", "device_telemetry",
			"device_telemetry_snapshots", "peer_metrics", "peer_sysinfo", "site_reachability",
			"wazuh_agents", "wazuh_alert_keys", "wazuh_alerts", "wazuh_device_state", "wazuh_link_suggestions", "wazuh_syncs",
			// quiet times: without them there are more messages, not fewer
			"maintenance_alert_marks", "maintenance_occurrences", "maintenance_quiet_hours", "maintenance_snoozes",
		},
		repairOnly: {
			// without its row a session is over
			"client_sessions", "panel_sessions",
			// what waits to be sent or run
			"alert_over", "alert_work", "device_field_alerts", "device_telemetry_commands", "integration_collected",
			"integration_deliveries", "integration_events", "maintenance_summary_queue", "security_alert_items", "ticketsync_pending",
		},
		repairRefused: {
			// accounts, sign-in and roles
			"access_tokens", "account_lifecycle", "account_lockouts", "account_security", "admin_tokens", "api_keys", "custom_roles",
			"email_changes", "known_browsers", "login_attempts", "passkey_credentials", "passkey_user_handles", "password_links",
			"role_permissions", "scim_groups", "scim_users", "users",
			// who may reach what
			"access_policies", "client_feature_policies", "device_folder_assignments", "device_group_members",
			"device_group_user_access", "device_group_user_group_access", "device_groups", "folders", "panel_access_policies",
			"shared_address_book_members", "shared_address_books", "strategies", "strategy_assignments", "user_group_members",
			"user_groups", "user_peer_grants",
			// organizations and tenants
			"org_devices", "org_invitations", "org_peer_credentials", "org_settings", "org_users", "organizations",
			"tenant_device_owners", "tenant_devices", "tenant_group_assignments", "tenant_group_roles", "tenant_groups",
			"tenant_history_owners", "tenant_legacy_tenants", "tenant_memberships", "tenant_migration_records", "tenant_organizations",
			"tenant_ownership_migration", "tenant_platform_grants", "tenant_principal_sources", "tenant_principals",
			"tenant_role_assignments", "tenant_role_permissions", "tenant_roles", "tenant_users", "tenants",
			// devices: bans, approvals, tokens, passwords, modes, blocks
			"agent_bundles", "agent_templates", "blocklist_entries", "device_connection_mode_commands", "device_connection_policies",
			"device_password_policies", "device_passwords", "device_response_actions", "device_response_addresses",
			"device_response_auto", "device_response_state", "device_sealed_signin", "device_signin", "device_tokens",
			"former_peer_ids", "headless_devices", "id_change_history", "peer", "peers", "pending_registrations", "relay_nodes", "relay_sessions",
			"remote_targets", "site_enrollment_tokens", "site_networks", "site_pins", "sites",
			// rules that protect, and who is told
			"alert_rule_fields", "alert_rule_wazuh", "alert_rules", "channel_rule_targets", "device_field_defs", "device_field_presets",
			"dlp_policies", "maintenance_windows", "recording_rules", "resource_policies", "security_detection_marks",
			// what decides whether something runs, is paid or is kept
			"billing_contracts", "billing_packages", "billing_period_totals", "billing_sessions", "fleet_compliance",
			"fleet_device_resources", "fleet_resources", "fleet_task_runs", "fleet_tasks", "fleet_workflow_runs", "fleet_workflows",
			"recording_pieces", "recording_recordings",
			// chats: who is in them and who may read them
			"chat_conversations", "chat_groups", "chat_members", "chat_settings", "chat_team_groups",
			// the chain that proves the audit log, and what its entries are about
			"audit_chain", "audit_refs",
			// connections to other systems: empty, they would start again and
			// make everything twice
			"integration_cursors", "integration_targets", "mailintake_mailboxes", "mailintake_messages", "ticketsync_attachments",
			"ticketsync_comments", "ticketsync_connections", "ticketsync_links", "wazuh_adoptions", "wazuh_agent_jobs",
			"wazuh_connections", "wazuh_cursors", "wazuh_enrolments", "wazuh_pack_lease", "wazuh_policy_files", "wazuh_registrations",
			"wazuh_removals", "wazuh_rollout_devices", "wazuh_rollouts", "wazuh_upgrades",
			// the server itself
			"server_config", "server_instances", "server_private", "settings",
		},
	} {
		for _, name := range names {
			out[name] = class
		}
	}
	return out
}()

// keyedByOthers are the tables a repair may empty whose whole-number key is
// the id of an account, an alert, a rule or a ticket. Every other one with
// such a key needs a counter (AUTOINCREMENT): it goes on after a repair, so
// that a new row never gets the number of a lost one, which rows of other
// tables still name.
var keyedByOthers = []string{
	"account_profile", "mailintake_tickets", "maintenance_alert_marks", "maintenance_quiet_hours", "user_avatars", "user_dashboards",
	"user_preferences",
}

// SortedForRepair says whether a table is in one of the lists of
// repairTables, and whether a repair empties it.
func SortedForRepair(table string) (sorted, emptied bool) {
	class, sorted := repairTables[table]
	return sorted, class != repairRefused
}

// RepairRefuses are the tables of names a repair doesn't empty.
func RepairRefuses(names []string) []string {
	var out []string
	for _, name := range names {
		if repairTables[name] == repairRefused {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, coreFirst)
	return out
}
