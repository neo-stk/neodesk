/**
 * The words of Settings › Integrations in the console language: the
 * events and their groups, the state of a webhook or channel, the states
 * of a delivery, and what is wrong with a value in the webhook sheet. An event or group the console doesn't know
 * yet (a newer server) shows as its name.
 */

import { tf } from '#lib/i18n/i18n.svelte.ts';
import type { HeaderProblem, TargetState, WebhookProblem } from './webhooks.ts';

const EVENTS: Readonly<Record<string, () => string>> = {
	'alert.raised': () => tf('webhooks.event_alert_raised', 'Alert raised'),
	'alert.acknowledged': () => tf('webhooks.event_alert_acknowledged', 'Alert acknowledged'),
	'alert.summary': () => tf('maintenance.event_alert_summary', 'Quiet hours summary'),
	'maintenance.started': () => tf('maintenance.event_maintenance_started', 'Maintenance window started'),
	'maintenance.ended': () => tf('maintenance.event_maintenance_ended', 'Maintenance window ended'),
	'device.online': () => tf('webhooks.event_device_online', 'Device online'),
	'device.offline': () => tf('webhooks.event_device_offline', 'Device offline'),
	'device.deleted': () => tf('webhooks.event_device_deleted', 'Device deleted'),
	'device.id_changed': () => tf('webhooks.event_device_id_changed', 'Device ID changed'),
	'device.join_requested': () => tf('webhooks.event_device_join_requested', 'Device asks to join'),
	'help_request.opened': () => tf('webhooks.event_help_request_opened', 'Help request opened'),
	'help_request.closed': () => tf('webhooks.event_help_request_closed', 'Help request closed'),
	'ticket.created': () => tf('webhooks.event_ticket_created', 'Ticket created'),
	'ticket.changed': () => tf('webhooks.event_ticket_changed', 'Ticket changed'),
	'ticket.commented': () => tf('webhooks.event_ticket_commented', 'Ticket commented'),
	'ticket.closed': () => tf('webhooks.event_ticket_closed', 'Ticket closed'),
	'session.started': () => tf('webhooks.event_session_started', 'Remote session started'),
	'session.ended': () => tf('webhooks.event_session_ended', 'Remote session ended'),
	'session.file_transfer': () => tf('webhooks.event_session_file_transfer', 'File transfer'),
	'session.alarm': () => tf('webhooks.event_session_alarm', 'Security alarm from a device'),
	'session.refused': () => tf('webhooks.event_session_refused', 'Remote session refused'),
	'fleet.task_started': () => tf('webhooks.event_fleet_task_started', 'Task started'),
	'fleet.run_finished': () => tf('webhooks.event_fleet_run_finished', 'Task finished on a device'),
	'quick_support.feedback': () => tf('webhooks.event_quick_support_feedback', 'Quick support feedback'),
	'chat.waiting': () => tf('webhooks.event_chat_waiting', 'Person waiting in chat'),
	'workflow.alert': () => tf('webhooks.event_workflow_alert', 'Workflow alert'),
	'workflow.message': () => tf('webhooks.event_workflow_message', 'Workflow message'),
	'webhook.test': () => tf('webhooks.event_webhook_test', 'Test'),
	'audit.entry': () => tf('auditforward.event_audit_entry', 'Audit entry'),
	'signin.succeeded': () => tf('auditforward.event_signin_succeeded', 'Signed in'),
	'signin.failed': () => tf('auditforward.event_signin_failed', 'Sign-in failed'),
	'signin.blocked': () => tf('auditforward.event_signin_blocked', 'Sign-in refused while locked out'),
	'signin.locked_out': () => tf('auditforward.event_signin_locked_out', 'Locked out after failed sign-ins'),
	'signin.second_factor_required': () =>
		tf('auditforward.event_signin_second_factor_required', 'Second factor asked for'),
	'signin.second_factor_failed': () =>
		tf('auditforward.event_signin_second_factor_failed', 'Second factor failed'),
	'security.address_blocked': () =>
		tf('webhooks.event_security_address_blocked', 'Blocked device or address'),
	'security.banned_device': () =>
		tf('webhooks.event_security_banned_device', 'Banned device tried to register'),
	'security.key_mismatch': () => tf('webhooks.event_security_key_mismatch', "Device key doesn't match"),
	'security.rate_limited': () => tf('webhooks.event_security_rate_limited', 'Registrations rate-limited'),
	'security.relay_refused': () => tf('webhooks.event_security_relay_refused', 'Relay refused a connection'),
	'security.new_device': () => tf('webhooks.event_security_new_device', 'New device'),
	'security.join_request_waiting': () =>
		tf('webhooks.event_security_join_request_waiting', 'Join request waiting'),
	'security.device_token_refused': () =>
		tf('webhooks.event_security_device_token_refused', 'Device tokens refused repeatedly'),
	'security.raised_role_used': () => tf('webhooks.event_security_raised_role_used', 'Newly raised role used'),
	'security.session_sweep': () =>
		tf('webhooks.event_security_session_sweep', 'Sessions to many devices in a short time'),
	'security.first_fleet_task': () =>
		tf('webhooks.event_security_first_fleet_task', 'First task on many devices'),
	'security.audit_chain_broken': () =>
		tf('webhooks.event_security_audit_chain_broken', "The audit log's hash chain is broken")
};

const GROUPS: Readonly<Record<string, () => string>> = {
	alert: () => tf('webhooks.group_alert', 'Alerts'),
	device: () => tf('webhooks.group_device', 'Devices'),
	help_request: () => tf('webhooks.group_help_request', 'Help requests'),
	ticket: () => tf('webhooks.group_ticket', 'Tickets'),
	session: () => tf('webhooks.group_session', 'Remote sessions'),
	quick_support: () => tf('webhooks.group_quick_support', 'Quick support'),
	chat: () => tf('webhooks.group_chat', 'Chat'),
	workflow: () => tf('webhooks.group_workflow', 'Workflows'),
	fleet: () => tf('nav.fleet', 'Fleet tasks'),
	maintenance: () => tf('maintenance.tab', 'Maintenance'),
	audit: () => tf('auditforward.group_audit', 'Audit log'),
	signin: () => tf('auditforward.group_signins', 'Sign-ins'),
	security: () => tf('webhooks.group_security', 'Security')
};

export function eventLabel(type: string): string {
	return EVENTS[type]?.() ?? type;
}

export function eventGroupLabel(id: string): string {
	return GROUPS[id]?.() ?? id;
}

/** A webhook's or channel's state in the list */
export function stateLabel(s: TargetState): string {
	switch (s) {
		case 'on':
			return tf('integrations.state_on', 'On');
		case 'off':
			return tf('integrations.state_off', 'Off');
		case 'failures':
			return tf('integrations.state_failures', 'Switched off: kept failing');
		case 'gone':
			return tf('integrations.state_gone', 'Switched off: address gone');
	}
}

/** Why the server switched it off, for the state's tooltip */
export function stateHelp(s: TargetState): string | undefined {
	if (s === 'failures')
		return tf(
			'integrations.state_failures_help',
			'The server switched it off after 20 failed attempts in a row over at least 6 hours.'
		);
	if (s === 'gone')
		return tf(
			'integrations.state_gone_help',
			'The server switched it off because the address answered 410 Gone.'
		);
	return undefined;
}

export function deliveryStatusLabel(status: string): string {
	switch (status) {
		case 'succeeded':
			return tf('webhooks.status_succeeded', 'Delivered');
		case 'pending':
			return tf('webhooks.status_pending', 'Waiting for the next attempt');
		case 'failed':
			return tf('webhooks.status_failed', 'Failed');
		case 'cancelled':
			return tf('webhooks.status_cancelled', 'Cancelled');
		default:
			return status;
	}
}

export function problemText(p: WebhookProblem | HeaderProblem): string {
	switch (p) {
		case 'name_missing':
			return tf('webhooks.problem_name_missing', 'Give the webhook a name.');
		case 'name_long':
			return tf('webhooks.problem_name_long', 'Use at most 80 characters.');
		case 'url_missing':
			return tf('webhooks.problem_url_missing', 'Enter the address the events are sent to.');
		case 'url_invalid':
			return tf('webhooks.problem_url_invalid', 'Enter an address that starts with https:// or http://.');
		case 'events_missing':
			return tf('webhooks.problem_events_missing', 'Pick at least one event.');
		case 'scope_missing':
			return tf('webhooks.problem_scope_missing', 'Pick one, or send the events of all devices.');
		case 'too_many':
			return tf('webhooks.problem_headers_too_many', 'At most 20 headers.');
		case 'header_name_missing':
		case 'header_name_invalid':
			return tf('webhooks.problem_header_name', 'A header name may hold only letters, digits and hyphens.');
		case 'header_reserved':
			return tf('webhooks.problem_header_reserved', 'NeoDesk sets this header itself.');
		case 'header_duplicate':
			return tf('webhooks.problem_header_duplicate', 'This header is in the list twice.');
		case 'header_value_missing':
			return tf('webhooks.problem_header_value', 'Enter a value for this header.');
		case 'header_value_invalid':
			return tf('webhooks.problem_header_value_invalid', 'A header value can’t hold line breaks.');
	}
}

/** The server's refusal of a field in the console language */
export function refusedText(field: string): string {
	switch (field) {
		case 'name':
			return tf('webhooks.problem_name_missing', 'Give the webhook a name.');
		case 'url':
			return tf(
				'webhooks.refused_url',
				'The server can’t send to this address. Loopback, link-local and cloud metadata addresses are refused.'
			);
		case 'events':
			return tf('webhooks.problem_events_missing', 'Pick at least one event.');
		case 'scope_id':
			return tf('webhooks.refused_scope', 'This organization or device group is gone. Pick another one.');
		default:
			return tf('webhooks.refused_headers', 'The server refused a header. Check the names and values.');
	}
}
