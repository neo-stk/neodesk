/**
 * Data loss prevention without a DOM: transfer types and actions, the rules
 * JSON in the policy sheet, searching and filtering the two lists, and the
 * numbers above them.
 */

import type { DlpDeviceReport, DlpEvent, DlpPolicy } from '#lib/api/dataguard.ts';

export const DLP_TYPES = ['usb', 'file_type', 'clipboard', 'screen_share', 'file_transfer'] as const;
/** What a policy can do. Older ones may have 'allow', which never had an effect. */
export const DLP_ACTIONS = ['block', 'log'] as const;

export const DG_TABS = ['policies', 'events', 'devices'] as const;
export type DataguardTab = (typeof DG_TABS)[number];
export function dgTabFrom(param: string | null): DataguardTab {
	return param === 'events' || param === 'devices' ? param : 'policies';
}

/** How far a device applies the rules it reported: all of them fully, only in
 *  part (something it knows but can't hold out of the person's reach, or a type
 *  it doesn't apply), or — reported nothing supported — not at all. */
export type AppliesState = 'all' | 'part' | 'none';

export function appliesState(types: DlpDeviceReport['types']): AppliesState {
	const supported = types.filter((t) => t.supported);
	if (supported.length === 0) return 'none';
	if (supported.length === types.length && supported.every((t) => !t.partial)) return 'all';
	return 'part';
}

/** The report's newest "since", so the row can say how long its state has held */
export function appliesSince(types: DlpDeviceReport['types']): string {
	return (
		types
			.map((t) => t.since)
			.filter(Boolean)
			.sort()
			.at(-1) ?? ''
	);
}

export function filterReports(list: readonly DlpDeviceReport[], query: string): DlpDeviceReport[] {
	const q = query.trim().toLowerCase();
	if (!q) return [...list];
	return list.filter(
		(d) =>
			d.hostname.toLowerCase().includes(q) ||
			String(d.device_id).toLowerCase().includes(q) ||
			d.types.some((t) => t.policy_type.toLowerCase().includes(q) || t.reason.toLowerCase().includes(q))
	);
}

/** Keeps only the devices in one state ('' = every state). */
export function filterByState(list: readonly DlpDeviceReport[], state: AppliesState | ''): DlpDeviceReport[] {
	if (!state) return [...list];
	return list.filter((d) => appliesState(d.types) === state);
}

/** The lowest NeoDesk app version that applies these rules. One place — the
 *  owner sets the real number at the release (versions are year.release.fix from
 *  2027, so this is a placeholder). */
export const DLP_MIN_APP_VERSION = '27.1';

/** The reason codes the app sends and the console says in the reader's language. */
const REASON_CODES = ['removable', 'unsupported_type', 'newer_server'] as const;

/** Says a reported reason in the reader's language from its code, or the app's
 *  English wording when the code is one the console doesn't know. */
export function reasonText(t: (key: string) => string, code: string, fallback: string): string {
	return (REASON_CODES as readonly string[]).includes(code)
		? t(`dataguard.reason_${code}`)
		: fallback || code;
}

function isMeshAgent(deviceType: string): boolean {
	return /mesh/i.test(deviceType || '');
}

/** Why a device that reported nothing doesn't apply the rules: a MeshAgent
 *  computer never does; a NeoDesk one has too old an app, or hasn't reported. */
export function deviceReason(t: (key: string) => string, d: DlpDeviceReport): string {
	if (d.types.length > 0) return '';
	return isMeshAgent(d.device_type)
		? t('dataguard.not_applied_meshagent')
		: t('dataguard.not_applied_old_app');
}

/** The policy's transfer type (newer rows: policy_type, older: type) */
export function typeOf(p: Pick<DlpPolicy, 'policy_type' | 'type'>): string {
	return p.policy_type || p.type || '';
}

export function typeLabel(t: (key: string) => string, type: string): string {
	return (DLP_TYPES as readonly string[]).includes(type) ? t(`dataguard.type_${type}`) : type;
}

/** The action of an event */
export function actionLabel(t: (key: string) => string, action: string): string {
	return [...DLP_ACTIONS, 'allow'].includes(action) ? t(`dataguard.action_${action}`) : action;
}

/** The action of a policy: a stored "allow" says that it does nothing */
export function policyActionLabel(t: (key: string) => string, action: string): string {
	return action === 'allow' ? t('dataguard.action_allow_none') : actionLabel(t, action);
}

/** The device IDs of a policy's scope (stored as one comma-separated text); none means all devices */
export function scopeList(scope: string | null | undefined): string[] {
	return (scope ?? '')
		.split(',')
		.map((x) => x.trim())
		.filter(Boolean);
}

/** The device IDs as the scope text the server stores; '' for all devices */
export function scopeText(ids: readonly string[]): string {
	return ids
		.map((x) => x.trim())
		.filter(Boolean)
		.join(',');
}

/** The rules as the sheet's text field shows them: empty for none */
export function rulesText(rules: unknown): string {
	if (rules === undefined || rules === null) return '';
	if (typeof rules === 'string') return rules;
	if (Array.isArray(rules) && rules.length === 0) return '';
	return JSON.stringify(rules, null, 2);
}

/** The field's text as the list the server wants; null when it is not a JSON list */
export function parseRules(text: string): unknown[] | null {
	const raw = text.trim();
	if (!raw) return [];
	try {
		const parsed: unknown = JSON.parse(raw);
		return Array.isArray(parsed) ? parsed : null;
	} catch {
		return null;
	}
}

export function filterPolicies(
	list: readonly DlpPolicy[],
	query: string,
	label: (type: string) => string
): DlpPolicy[] {
	const q = query.trim().toLowerCase();
	if (!q) return [...list];
	return list.filter((p) =>
		[p.name, p.description, p.scope, label(typeOf(p))].join(' ').toLowerCase().includes(q)
	);
}

/**
 * A file event's details, read safely: the direction of the transfer, how
 * many files it was, and the base names the device sent (only when its
 * policy had show_file_names on). A rename event may omit direction and
 * count. `details` may be an object or the JSON text of one. (#1464)
 */
export function fileEventDetails(e: Pick<DlpEvent, 'details'>): {
	direction?: 'incoming' | 'outgoing';
	count?: number;
	files: string[];
} {
	let d = e.details;
	if (typeof d === 'string') {
		try {
			d = JSON.parse(d);
		} catch {
			d = null;
		}
	}
	if (d === null || typeof d !== 'object') return { files: [] };
	const o = d as Record<string, unknown>;
	const direction = o.direction === 'incoming' || o.direction === 'outgoing' ? o.direction : undefined;
	const count = typeof o.count === 'number' && Number.isFinite(o.count) ? o.count : undefined;
	const files = Array.isArray(o.files) ? o.files.filter((f): f is string => typeof f === 'string') : [];
	return { direction, count, files };
}

/** An event's details as one line of text (objects as JSON, empty objects as nothing) */
export function detailText(e: Pick<DlpEvent, 'details'>): string {
	const d = e.details;
	if (d === null || d === undefined || d === '') return '';
	if (typeof d === 'object') return Object.keys(d).length ? JSON.stringify(d) : '';
	return String(d as string | number | boolean);
}

export function filterEvents(list: readonly DlpEvent[], query: string, action: string): DlpEvent[] {
	const q = query.trim().toLowerCase();
	return list.filter(
		(e) =>
			(!action || e.action === action) &&
			(!q || [e.device_id, e.policy_name, detailText(e)].join(' ').toLowerCase().includes(q))
	);
}

/**
 * The events shown with an older page appended. The older page starts at
 * the oldest time shown, so it repeats the events of that time: those are
 * dropped by id.
 */
export function mergeOlderEvents(shown: readonly DlpEvent[], older: readonly DlpEvent[]): DlpEvent[] {
	const ids = new Set(shown.map((e) => e.id));
	return [...shown, ...older.filter((e) => e.id === undefined || !ids.has(e.id))];
}
