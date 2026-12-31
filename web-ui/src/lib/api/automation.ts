/**
 * Alerts and automation (routes/automation.routes.js, mounted at
 * /api/automation): alert rules, the alerts they raised, and remote
 * commands for device agents. Reading and acknowledging need a session;
 * creating, changing and deleting rules and sending commands need
 * server.config.
 */

import * as v from 'valibot';
import { api, request, TimeMs, TimeMsOr0, wrapped } from './client.ts';
import { listIn, Str, Bool } from './lists.ts';
import type { WazuhRulePart } from '#lib/integrations/wazuh/alerts.ts';

const enc = encodeURIComponent;

const Id = v.pipe(v.union([v.number(), v.string()]), v.transform(String));
/** A number the database sends as a number, a numeric string or null */
const Num = v.pipe(
	v.optional(v.nullable(v.union([v.number(), v.string()])), null),
	v.transform((n) => {
		if (n === null || n === '') return null;
		const x = Number(n);
		return Number.isFinite(x) ? x : null;
	})
);
const NullableText = v.pipe(
	v.optional(v.nullable(v.union([v.string(), v.number()])), null),
	v.transform((s) => (s === null || s === '' ? null : String(s)))
);

/** A rule's quiet hours (routes/automation/quiet.go): alerts recorded, not sent, on those days and hours */
export const QuietHours = v.looseObject({
	/** mon, tue, ... sun: the days the quiet hours start on */
	days: v.optional(
		v.pipe(
			v.nullable(v.array(v.string())),
			v.transform((d) => d ?? [])
		),
		[]
	),
	/** HH:MM; an end at or before the start is on the next day */
	start_time: Str,
	end_time: Str,
	/** '' for the server's */
	time_zone: Str,
	/** send: one summary when they end; drop: none */
	summary: Str,
	/** The lowest severity sent at once all the same; '' for none */
	bypass_severity: Str
});
export type QuietHours = v.InferOutput<typeof QuietHours>;

export const AlertRule = v.looseObject({
	id: Id,
	name: Str,
	description: Str,
	enabled: Bool,
	condition_type: Str,
	condition_op: Str,
	condition_value: Num,
	severity: Str,
	scope_device_id: NullableText,
	cooldown_seconds: Num,
	/** Mail addresses separated by commas; '' for none */
	notify_emails: Str,
	/** The key of the date field a date_field_within rule watches; null for other rules */
	condition_field: NullableText,
	created_by: Str,
	created_at: Str,
	/** The rule's last change; a rule off longer than 30 days gets a hint */
	updated_at: v.optional(Str),
	/** Set while the rule is paused: when the pause ends, and who paused it */
	pause_ends_at: v.optional(TimeMs),
	paused_by: v.optional(Str),
	/** The Wazuh connections the brake paused the rule for; absent when the whole rule is paused */
	paused_for: v.optional(v.nullable(v.array(v.string()))),
	/** How many devices the rule is muted for; absent or null for none */
	muted_devices: v.optional(Num),
	/** The rule's quiet hours; absent when it has none */
	quiet_hours: v.optional(v.nullable(QuietHours)),
	/** What a wazuh_alert rule matches (routes/automation/wazuh.go); absent for other types */
	wazuh: v.optional(
		v.nullable(
			v.looseObject({
				min_level: v.optional(v.number()),
				groups: v.optional(v.array(v.string())),
				rule_ids: v.optional(v.array(v.string())),
				mitre_ids: v.optional(v.array(v.string())),
				unlinked: v.optional(v.boolean()),
				neodesk_events: v.optional(v.boolean()),
				open_ticket: v.optional(v.boolean()),
				brake_per_hour_count: v.optional(v.number()),
				/** The response actions it takes, and the account they run as */
				actions: v.optional(
					v.array(
						v.looseObject({
							action: v.picklist(['end_sessions', 'block_sessions', 'lock_screen', 'isolate']),
							dry_run: v.optional(v.boolean()),
							until_hours: v.optional(v.number())
						})
					)
				),
				actions_by: v.optional(v.string())
			})
		)
	)
});
export type AlertRule = v.InferOutput<typeof AlertRule>;

export async function listRules(signal?: AbortSignal): Promise<AlertRule[]> {
	return api(listIn(AlertRule, 'rules', 'data'), '/api/automation/rules', { signal });
}

export interface RuleBody {
	name: string;
	description: string;
	condition_type: string;
	condition_op: string;
	condition_value: number;
	severity: string;
	scope_device_id: string | null;
	enabled: boolean;
	/** Plain addresses joined with ", "; '' for none */
	notify_emails: string;
	/** The date field's key, for date_field_within rules only */
	condition_field?: string;
	/** What a wazuh_alert rule matches; the members left out (devices, connection) keep their stored values */
	wazuh?: WazuhRulePart;
}

const Created = v.looseObject({
	rule: v.optional(v.nullable(v.looseObject({ id: v.optional(v.nullable(Id)) })))
});

/** Creates the rule; answers its id, '' when the answer has none */
export async function createRule(body: RuleBody): Promise<string> {
	const out = await api(Created, '/api/automation/rules', { method: 'POST', body });
	return out.rule?.id ?? '';
}

export async function updateRule(id: string, body: Partial<RuleBody>): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}`, { method: 'PATCH', body });
}

export async function deleteRule(id: string): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}`, { method: 'DELETE' });
}

/* ── Pausing a rule, or muting it for one device (routes/automation/snooze.go) ── */

/** The end of a pause or mute, as the server takes it */
export interface SnoozeEnd {
	ends_at: string;
}

/** Pauses the rule until then; a paused rule gets the new end */
export async function pauseRule(id: string, end: SnoozeEnd): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/pause`, { method: 'POST', body: end });
}

/** Ends the pause now; 409 when the rule is not paused */
export async function resumeRule(id: string): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/pause`, { method: 'DELETE' });
}

/** Mutes the rule for one device until then */
export async function muteRule(id: string, deviceId: string, end: SnoozeEnd): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/mute`, {
		method: 'POST',
		body: { device_id: deviceId, ...end }
	});
}

/** Ends the mute for the device now */
export async function unmuteRule(id: string, deviceId: string): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/mute`, {
		method: 'DELETE',
		query: { device_id: deviceId }
	});
}

export const Snooze = v.looseObject({
	id: Id,
	rule_id: Id,
	/** '' when the whole rule is paused, else the device it is muted for */
	device_id: Str,
	ends_at: TimeMsOr0,
	created_by: Str,
	created_at: TimeMsOr0,
	rule_name: Str
});
export type Snooze = v.InferOutput<typeof Snooze>;

/** The pauses and mutes that last, the ones that end first first */
export async function listSnoozes(signal?: AbortSignal): Promise<Snooze[]> {
	return api(listIn(Snooze, 'snoozes'), '/api/automation/snoozes', { signal });
}

export interface QuietHoursBody {
	days: string[];
	start_time: string;
	end_time: string;
	time_zone: string;
	summary: 'send' | 'drop';
	bypass_severity: string;
}

/** Sets the rule's quiet hours in place of the ones it has */
export async function setQuietHours(id: string, body: QuietHoursBody): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/quiet-hours`, { method: 'PUT', body });
}

/** Removes the rule's quiet hours; 404 when it has none */
export async function clearQuietHours(id: string): Promise<void> {
	await request(`/api/automation/rules/${enc(id)}/quiet-hours`, { method: 'DELETE' });
}

const DeviceField = v.looseObject({
	id: Id,
	org_id: Str,
	key: Str,
	label: Str,
	type: Str,
	restricted: Bool
});
export type DateField = v.InferOutput<typeof DeviceField>;

const DeviceFieldList = wrapped(
	v.looseObject({
		fields: v.optional(v.nullable(v.array(DeviceField)), null),
		sees_restricted: Bool
	})
);

/**
 * The date fields a date field rule can watch (GET /api/device-fields):
 * the ones the account sees, without the restricted ones it only manages
 * and can't read
 */
export async function listDateFields(signal?: AbortSignal): Promise<DateField[]> {
	const out = await api(DeviceFieldList, '/api/device-fields', { signal });
	return (out.fields ?? []).filter((f) => f.type === 'date' && (!f.restricted || out.sees_restricted));
}

export const Alert = v.looseObject({
	id: Id,
	rule_id: NullableText,
	rule_name: Str,
	/** The rule's condition type; a built-in rule's names it in the reader's language */
	rule_type: Str,
	device_id: Str,
	/** The device's name now, '' for none */
	device_name: Str,
	severity: Str,
	message: Str,
	measured_value: Num,
	triggered_at: Str,
	acknowledged: Bool,
	acknowledged_by: Str,
	acknowledged_at: Str,
	/** The maintenance window that held the alert instead of sending it */
	held_by: Str,
	held_window_id: Str,
	/** Recorded in its rule's quiet hours, not sent */
	quiet: Bool,
	/** What the rule saw (#lib/automation/reading.ts); absent for older alerts */
	reading: v.optional(v.nullable(v.looseObject({})), null)
});
export type Alert = v.InferOutput<typeof Alert>;

/**
 * The query of the alert list. The server leaves out the alerts a
 * maintenance window held unless held=include.
 */
export function alertsQuery(severity: string, showHeld = false): Record<string, string> {
	const query: Record<string, string> = { severity };
	if (showHeld) query.held = 'include';
	return query;
}

export async function listAlerts(severity: string, showHeld = false, signal?: AbortSignal): Promise<Alert[]> {
	return api(listIn(Alert, 'alerts', 'data'), '/api/automation/alerts', {
		query: alertsQuery(severity, showHeld),
		signal
	});
}

/** Whether a maintenance window or quiet hours hold alerts of this severity (the list leaves them out) */
export async function heldAlertsExist(severity: string, signal?: AbortSignal): Promise<boolean> {
	const held = await api(listIn(Alert, 'alerts', 'data'), '/api/automation/alerts', {
		query: { severity, held: 'only', limit: '1' },
		signal
	});
	return held.length > 0;
}

export async function acknowledgeAlert(id: string): Promise<void> {
	await request(`/api/automation/alerts/${enc(id)}/ack`, { method: 'POST' });
}

export const Command = v.looseObject({
	id: Id,
	device_id: Str,
	command_type: Str,
	payload: Str,
	status: Str,
	/** Only GET /api/automation/commands/{id} carries the result; the list says whether there is one */
	result: NullableText,
	has_result: Bool,
	created_by: Str,
	created_at: Str,
	executed_at: Str,
	completed_at: Str,
	/** The fleet task the command went to its device as */
	fleet_task_id: v.optional(v.nullable(Id), null)
});
export type Command = v.InferOutput<typeof Command>;

export async function listCommands(signal?: AbortSignal): Promise<Command[]> {
	return api(listIn(Command, 'commands', 'data'), '/api/automation/commands', { signal });
}

export async function getCommand(id: string, signal?: AbortSignal): Promise<Command> {
	return api(Command, `/api/automation/commands/${enc(id)}`, { signal });
}

export interface CommandBody {
	device_id: string;
	command_type: string;
	/** The script of a shell command; a reboot takes none */
	payload?: string;
}

export async function sendCommand(body: CommandBody): Promise<void> {
	await request('/api/automation/commands', { method: 'POST', body });
}

/* ── Automatic responses (routes/automation/response.go) ── */

/** The fence of automatic isolation, and the rule on the server itself that bans an address */
export const ResponseFence = v.looseObject({
	auto_isolate: Bool,
	per_hour_count: v.number(),
	per_org_hour_count: v.number(),
	per_source_hour_count: v.number(),
	actions_per_hour_count: v.number(),
	actions_per_org_hour_count: v.number(),
	actions_per_source_hour_count: v.number(),
	ban_failed_signins: Bool,
	ban_minutes: v.number(),
	/** Whether a connection delivers NeoDesk's events in file mode, the only one the ban acts on */
	ban_file_mode: v.optional(Bool, false)
});
export type ResponseFence = v.InferOutput<typeof ResponseFence>;

/** A line of the log: what a rule or workflow did, would have done in a dry run, or was kept from doing */
export const AutoResponseEntry = v.looseObject({
	id: Id,
	created_at: Str,
	device_id: Str,
	action: Str,
	source: Str,
	source_name: Str,
	account: Str,
	alert: Str,
	/** issued, dry_run, refused, skipped, capped; lifted for a block or ban the server ended, proposed for a ban or token a person confirms */
	outcome: Str,
	reason: Str,
	action_id: Str,
	until: NullableText
});
export type AutoResponseEntry = v.InferOutput<typeof AutoResponseEntry>;

const ResponseAnswer = v.looseObject({ fence: ResponseFence, entries: v.array(AutoResponseEntry) });

export async function getAutoResponses(
	query: { source?: string; outcome?: string; limit?: number } = {},
	signal?: AbortSignal
): Promise<v.InferOutput<typeof ResponseAnswer>> {
	const q: Record<string, string> = {};
	if (query.source) q.source = query.source;
	if (query.outcome) q.outcome = query.outcome;
	if (query.limit) q.limit = String(query.limit);
	return api(ResponseAnswer, '/api/automation/response', { query: q, signal });
}

export interface FenceBody {
	auto_isolate?: boolean;
	per_hour_count?: number;
	per_org_hour_count?: number;
	per_source_hour_count?: number;
	actions_per_hour_count?: number;
	actions_per_org_hour_count?: number;
	actions_per_source_hour_count?: number;
	ban_failed_signins?: boolean;
	ban_minutes?: number;
	/** Needed to switch automatic isolation or the ban on */
	confirm?: boolean;
}

export async function setResponseFence(body: FenceBody): Promise<ResponseFence> {
	const out = await api(v.looseObject({ fence: ResponseFence }), '/api/automation/response/fence', {
		method: 'PUT',
		body
	});
	return out.fence;
}
