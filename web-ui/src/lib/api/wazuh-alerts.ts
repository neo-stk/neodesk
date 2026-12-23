/**
 * The alerts NeoDesk reads from a Wazuh connection's indexer
 * (console/routes/wazuh/alerts.go): the import's settings and the reader's
 * state per connection (server.config), one poll run now, the list of all
 * imported alerts (server.config), a device's alerts and the counts by
 * level band (device.security_view).
 */

import * as v from 'valibot';
import { api, TimeMsOr0, wrapped } from './client.ts';

const base = '/api/integrations/wazuh';
const text = v.string();
const flag = v.boolean();
const count = v.number();
const texts = v.pipe(
	v.nullable(v.array(text)),
	v.transform((items) => items ?? [])
);

/**
 * Every state AlertImport.State can take (console/wazuh/alerts_list.go);
 * tests/unit/integrations/wazuh-alerts.test.ts reads the Go source and
 * fails when a state is missing here.
 */
export const importStates = [
	'off',
	'no_indexer',
	'no_agents',
	'no_group',
	'no_manager',
	'waiting_agents',
	'waiting',
	'ok',
	'behind',
	'rereading',
	'raising',
	'stalled',
	'failing'
] as const;
export type ImportState = (typeof importStates)[number];

/** The limits UpdateAlertImport checks */
export const importLimits = {
	min_level: [0, 16],
	keep_days: [1, 365],
	backfill_hours: [0, 24],
	reach_minutes: [1, 1440]
} as const;
export type ImportSetting = keyof typeof importLimits;

const alertImport = v.object({
	connection_id: text,
	enabled: flag,
	min_level: count,
	keep_days: count,
	backfill_hours: count,
	reach_minutes: count,
	/** An unknown state from a newer server reads as failing, with its reason */
	state: v.pipe(
		text,
		v.transform((s): ImportState =>
			(importStates as readonly string[]).includes(s) ? (s as ImportState) : 'failing'
		)
	),
	reason: text,
	stalled_since_at: TimeMsOr0,
	last_run_at: TimeMsOr0,
	last_ok_at: TimeMsOr0,
	start_at: TimeMsOr0,
	live_at: TimeMsOr0,
	read_up_to_at: TimeMsOr0,
	lag_seconds: count,
	last_error: text,
	reread_lag_seconds: count,
	imported_count: v.optional(count, 0),
	collapsed_count: v.optional(count, 0),
	about_neodesk_count: v.optional(count, 0),
	unreadable_count: v.optional(count, 0),
	skipped_foreign_count: v.optional(count, 0),
	late_count: v.optional(count, 0),
	raised_count: v.optional(count, 0),
	work_waiting_count: v.optional(count, 0),
	work_failed_count: v.optional(count, 0),
	pending_count: count,
	row_count: count,
	capped_at: TimeMsOr0
});
export type AlertImport = v.InferOutput<typeof alertImport>;
export type AlertImportInput = Partial<Pick<AlertImport, 'enabled' | ImportSetting>>;

const pollResult = v.object({
	new_count: count,
	collapsed_count: count,
	duplicate_count: count,
	late_count: count,
	neodesk_count: count,
	unreadable_count: count,
	skipped_foreign_count: count,
	handed_count: count,
	raised_count: count,
	caught_up: flag,
	behind: flag,
	raising: flag,
	not_reading: text,
	stalled: text,
	duration_ms: count,
	error: text
});
export type AlertPollResult = v.InferOutput<typeof pollResult>;

/** raise_state of an imported alert */
export const raiseStates = ['none', 'pending', 'done', 'unfit', 'expired'] as const;
export type RaiseState = (typeof raiseStates)[number];

const alert = v.object({
	id: count,
	connection_id: text,
	connection_name: text,
	/** The connection's dashboard address, '' for none */
	dashboard_url: v.optional(text, ''),
	manager: text,
	alert_id: text,
	occurred_at: TimeMsOr0,
	first_at: TimeMsOr0,
	last_at: TimeMsOr0,
	alert_count: count,
	imported_at: TimeMsOr0,
	live: flag,
	late: flag,
	agent_id: text,
	agent_name: text,
	device_id: text,
	level: count,
	rule_id: text,
	description: text,
	groups: texts,
	mitre_ids: texts,
	data: v.optional(v.unknown(), {}),
	about_neodesk: flag,
	own_event: flag,
	raise_state: v.pipe(
		text,
		v.transform((s): RaiseState =>
			(raiseStates as readonly string[]).includes(s) ? (s as RaiseState) : 'none'
		)
	),
	/** The first rule that raised a NeoDesk alert from it; '' when none did */
	raised_by: v.optional(text, ''),
	/** The rule whose cooldown held the alert back, and how long after its last alert; null when a rule raised one */
	held_back: v.optional(v.nullable(v.object({ rule_name: text, after_ms: count })), null)
});
export type ImportedAlert = v.InferOutput<typeof alert>;

const alertList = v.object({
	alerts: v.array(alert),
	total_count: count,
	offset: count,
	limit: count
});
export type AlertList = v.InferOutput<typeof alertList>;

const bands = v.object({
	low_count: count,
	medium_count: count,
	high_count: count,
	critical_count: count
});
export type LevelBands = v.InferOutput<typeof bands>;
export const alertLevels = v.object({ last_day: bands, last_week: bands });
export type AlertLevels = v.InferOutput<typeof alertLevels>;
export const deviceAlerts = v.object({ ...alertLevels.entries, importing: flag, total_count: count });
export type DeviceAlerts = v.InferOutput<typeof deviceAlerts>;

/** The filters of the list of all imported alerts; empty members don't narrow */
export interface AlertFilters {
	connection_id?: string;
	device_id?: string;
	min_level?: number;
	rule_id?: string;
	group?: string;
	/** RFC 3339 */
	from?: string;
	to?: string;
	about_neodesk?: 'yes' | 'no';
	linked?: 'yes' | 'no';
}

export interface Paging {
	offset: number;
	limit: number;
}

const importPath = (id: string) => `${base}/connections/${encodeURIComponent(id)}/alert-import`;

export function getAlertImport(id: string, signal?: AbortSignal) {
	return api(wrapped(alertImport), importPath(id), { signal });
}

export function updateAlertImport(id: string, body: AlertImportInput) {
	return api(wrapped(alertImport), importPath(id), { method: 'PATCH', body });
}

export function pollAlertsNow(id: string, signal?: AbortSignal) {
	return api(wrapped(pollResult), `${importPath(id)}/poll`, { method: 'POST', signal });
}

export function listAlerts(filters: AlertFilters & Paging, signal?: AbortSignal) {
	return api(wrapped(alertList), `${base}/alerts`, { query: { ...filters }, signal });
}

export function listDeviceAlerts(
	device: string,
	query: { connection_id: string; min_level?: number } & Paging,
	signal?: AbortSignal
) {
	return api(wrapped(alertList), `/api/devices/${encodeURIComponent(device)}/wazuh/alerts`, {
		query: { ...query },
		signal
	});
}

export function getAlertLevels(signal?: AbortSignal) {
	return api(wrapped(alertLevels), `${base}/alert-levels`, { signal });
}
