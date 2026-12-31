/**
 * Alerts read from Wazuh without a DOM: what each state of a connection's
 * import says, the import form's checks, the counts by level band, what a
 * Read now run did, and the list of all imported alerts' filters in the
 * page's URL.
 */

import {
	importLimits,
	type AlertFilters,
	type AlertImport,
	type AlertImportInput,
	type AlertPollResult,
	type ImportedAlert,
	type ImportSetting,
	type ImportState,
	type LevelBands
} from '#lib/api/wazuh-alerts.ts';
import { wallClockInstant, wallClockText } from '#lib/i18n/format.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';

export type Tone = 'info' | 'ok' | 'warning' | 'danger';

export interface StateView {
	tone: Tone;
	/** The string key of the sentence that says what the state means and what an admin can do */
	key: string;
	/** Show the server's reason under it (English, from the server) */
	reason: boolean;
	/** Show since when the reader is stalled */
	since: boolean;
	/** Read now makes sense: the import is on and could read */
	poll: boolean;
}

const view = (tone: Tone, state: ImportState, extra: Partial<StateView> = {}): StateView => ({
	tone,
	key: `wazuh_alerts.state_${state}`,
	reason: false,
	since: false,
	poll: true,
	...extra
});

/** One view per state the server answers; the unit test fails for a state without one */
export const stateViews: Record<ImportState, StateView> = {
	off: view('info', 'off', { poll: false }),
	no_indexer: view('warning', 'no_indexer', { poll: false }),
	no_agents: view('warning', 'no_agents', { poll: false }),
	no_group: view('warning', 'no_group', { poll: false }),
	no_manager: view('warning', 'no_manager'),
	waiting_agents: view('warning', 'waiting_agents'),
	waiting: view('info', 'waiting'),
	ok: view('ok', 'ok'),
	behind: view('warning', 'behind'),
	rereading: view('warning', 'rereading'),
	raising: view('warning', 'raising'),
	stalled: view('danger', 'stalled', { reason: true, since: true }),
	failing: view('danger', 'failing', { reason: true })
};

export function stateView(state: ImportState): StateView {
	return stateViews[state] ?? stateViews.failing;
}

export const settingKeys = Object.keys(importLimits) as ImportSetting[];

export type ImportValues = Record<ImportSetting, number | null> & { enabled: boolean };

export function importValues(i: AlertImport): ImportValues {
	return {
		enabled: i.enabled,
		min_level: i.min_level,
		keep_days: i.keep_days,
		backfill_hours: i.backfill_hours,
		reach_minutes: i.reach_minutes
	};
}

/** The settings outside the server's limits, or not whole numbers */
export function invalidSettings(v: ImportValues): ImportSetting[] {
	return settingKeys.filter((key) => {
		const n = v[key];
		const [lo, hi] = importLimits[key];
		return typeof n !== 'number' || !Number.isInteger(n) || n < lo || n > hi;
	});
}

/** The body that changes what differs from the stored import; null when nothing does */
export function importChanges(stored: AlertImport, v: ImportValues): AlertImportInput | null {
	const body: AlertImportInput = {};
	if (v.enabled !== stored.enabled) body.enabled = v.enabled;
	for (const key of settingKeys) {
		const n = v[key];
		if (typeof n === 'number' && n !== stored[key]) body[key] = n;
	}
	return Object.keys(body).length ? body : null;
}

/**
 * What the reader's state depends on in the connection besides the import's
 * own settings. The block reads its state again when this text changes.
 */
export function importInputs(c: {
	enabled: boolean;
	sync: { agents: boolean };
	agent_group: string;
	indexer_url: string;
	indexer_user: string;
	setup_running: boolean;
}): string {
	return JSON.stringify([
		c.enabled,
		c.sync.agents,
		c.agent_group,
		c.indexer_url,
		c.indexer_user,
		c.setup_running
	]);
}

/** Whether saving switches the import on: it asks first */
export function switchesOn(stored: AlertImport, v: ImportValues): boolean {
	return v.enabled && !stored.enabled;
}

export const bands = ['critical', 'high', 'medium', 'low'] as const;
export type Band = (typeof bands)[number];

/**
 * The key of what the alert rules did with an imported alert. A row not
 * for the rules names the one reason that applies: an alert about this
 * server's own events, one read from before the switch-on, or one that
 * waited while the connection's address or agent group changed.
 */
export function raiseText(alert: Pick<ImportedAlert, 'raise_state' | 'own_event' | 'live'>): string {
	if (alert.raise_state !== 'none') return `wazuh_alerts.raise_${alert.raise_state}`;
	if (alert.own_event) return 'wazuh_alerts.raise_none_own';
	if (!alert.live) return 'wazuh_alerts.raise_none_backfill';
	return 'wazuh_alerts.raise_none_feed';
}

/** The band of a Wazuh level, as the server counts: 15 and up, 12 to 14, 7 to 11, 0 to 6 */
export function levelBand(level: number): Band {
	if (level >= 15) return 'critical';
	if (level >= 12) return 'high';
	if (level >= 7) return 'medium';
	return 'low';
}

export function bandCount(b: LevelBands, band: Band): number {
	return b[`${band}_count`];
}

/** What one Read now run did, as label keys with counts; zero counts are left out */
export function pollCounts(r: AlertPollResult): Array<[string, number]> {
	const rows: Array<[string, number]> = [
		['wazuh_alerts.run_new', r.new_count],
		['wazuh_alerts.run_collapsed', r.collapsed_count],
		['wazuh_alerts.run_duplicates', r.duplicate_count],
		['wazuh_alerts.run_late', r.late_count],
		['wazuh_alerts.run_neodesk', r.neodesk_count],
		['wazuh_alerts.run_unreadable', r.unreadable_count],
		['wazuh_alerts.run_foreign', r.skipped_foreign_count],
		['wazuh_alerts.run_raised', r.raised_count]
	];
	return rows.filter(([, n]) => n > 0);
}

/** The sentence key that sums up a run */
export function pollOutcome(r: AlertPollResult): string {
	if (r.error) return 'wazuh_alerts.poll_failed';
	if (r.stalled) return 'wazuh_alerts.poll_stalled';
	if (r.not_reading) return 'wazuh_alerts.poll_not_reading';
	if (r.raising) return 'wazuh_alerts.poll_raising';
	if (r.behind) return 'wazuh_alerts.poll_behind';
	return 'wazuh_alerts.poll_caught_up';
}

/** An alert's data as indented text; it is shown as text, never as markup */
export function dataText(data: unknown): string {
	if (data === null || data === undefined) return '';
	if (typeof data === 'object' && !Array.isArray(data) && Object.keys(data).length === 0) return '';
	try {
		return JSON.stringify(data, null, 2);
	} catch {
		return '';
	}
}

export const alertPageSize = 25;

/** The next or previous page's offset */
export function pageOffset(page: { offset: number; limit: number; total_count: number }, direction: -1 | 1) {
	if (direction === -1) return Math.max(0, page.offset - page.limit);
	return page.offset + page.limit < page.total_count ? page.offset + page.limit : page.offset;
}

const yesNo = (s: string | null) => (s === 'yes' || s === 'no' ? s : undefined);
const ruleIdPattern = /^[0-9]{1,9}$/;
const groupPattern = /^[A-Za-z0-9_.-]{1,128}$/;
const devicePattern = /^[A-Za-z0-9_.:-]{1,100}$/;

/** A datetime-local value (on the reader's clock) or an RFC 3339 time as RFC 3339; undefined when it isn't one */
export function rfc3339(value: string | null | undefined): string | undefined {
	if (!value) return undefined;
	const local = /T[\d:.]+$/.test(value);
	const d = new Date((local && wallClockInstant(value)) || value);
	return Number.isNaN(d.getTime()) ? undefined : d.toISOString().replace(/\.\d{3}Z$/, 'Z');
}

/**
 * The list's filters from the page's URL. What the server would refuse
 * is left out, so a hand-edited address never shows an error page.
 */
export function alertFilters(params: Pick<URLSearchParams, 'get'>): AlertFilters {
	const level = Number(params.get('min_level'));
	const rule = params.get('rule_id') ?? '';
	const group = params.get('group') ?? '';
	const device = params.get('device') ?? '';
	const connection = params.get('connection') ?? '';
	return {
		connection_id: connection && connection.length <= 100 ? connection : undefined,
		device_id: devicePattern.test(device) ? device : undefined,
		min_level: Number.isInteger(level) && level > 0 && level <= 16 ? level : undefined,
		rule_id: ruleIdPattern.test(rule) ? rule : undefined,
		group: groupPattern.test(group) ? group : undefined,
		from: rfc3339(params.get('from')),
		to: rfc3339(params.get('to')),
		about_neodesk: yesNo(params.get('about_neodesk')),
		linked: yesNo(params.get('linked'))
	};
}

/** The list page's address with these filters */
export function alertsHref(filters: AlertFilters = {}): string {
	const query = new URLSearchParams();
	const names: Record<keyof AlertFilters, string> = {
		connection_id: 'connection',
		device_id: 'device',
		min_level: 'min_level',
		rule_id: 'rule_id',
		group: 'group',
		from: 'from',
		to: 'to',
		about_neodesk: 'about_neodesk',
		linked: 'linked'
	};
	for (const [key, name] of Object.entries(names) as Array<[keyof AlertFilters, string]>) {
		const value = filters[key];
		if (value !== undefined && value !== '') query.set(name, String(value));
	}
	return `/settings/wazuh/alerts${query.size ? `?${query}` : ''}`;
}

/** An RFC 3339 time as a datetime-local value on the reader's clock */
export function localInput(value: string | undefined): string {
	if (!value) return '';
	const at = new Date(value).getTime();
	return Number.isNaN(at) ? '' : wallClockText(at);
}

/* ── The alert rule type "Wazuh alert" ── */

export const WAZUH_RULE_TYPE = 'wazuh_alert';

/**
 * The rule the server makes with the first import, as it names and
 * describes it (console/alerts DefaultWazuhRuleName and
 * DefaultWazuhRuleDescription). While the rule keeps them, they show in
 * the reader's language; a name or description an admin wrote stays.
 */
export const DEFAULT_WAZUH_RULE = {
	name: 'Wazuh alert of level 12 or higher',
	description: 'Made when the first Wazuh connection started reading alerts.'
} as const;

/** A rule's name in the reader's language when it is the server's default rule's name */
export function ruleNameText(name: string): string {
	return name === DEFAULT_WAZUH_RULE.name ? t('wazuh_alerts.default_rule_name') : name;
}

/** A rule's description in the reader's language when it is the server's default rule's */
export function ruleDescriptionText(description: string): string {
	return description === DEFAULT_WAZUH_RULE.description
		? t('wazuh_alerts.default_rule_description')
		: description;
}

/** The most imported alerts NeoDesk keeps per connection (console/wazuh MaxAlertRows) */
export const MAX_STORED_ALERTS = 200_000;

/** A rule's cooldown when it sets none (console/alerts DefaultCooldownSecs) */
export const DEFAULT_COOLDOWN_SECONDS = 300;
export const DEFAULT_BRAKE = 60;
export const MAX_BRAKE = 10_000;
export const MAX_LIST = 50;

/** The response actions a rule may take on the alert's device (console/alerts RuleActionNames) */
export const RULE_ACTIONS = ['end_sessions', 'block_sessions', 'lock_screen', 'isolate'] as const;
export type RuleActionName = (typeof RULE_ACTIONS)[number];

/** A rule's response action as the server keeps it */
export interface RuleAction {
	action: RuleActionName;
	dry_run?: boolean;
	until_hours?: number;
}

/** The permission each action needs (console/alerts RuleActionNames) */
export const RULE_ACTION_PERMISSION: Record<RuleActionName, string> = {
	end_sessions: 'device.respond',
	block_sessions: 'device.respond',
	lock_screen: 'device.respond',
	isolate: 'device.isolate'
};

/** An automatic isolation or block ends after 4 hours unless the rule says, after 24 at most */
export const ISOLATE_HOURS_DEFAULT = 4;
export const ISOLATE_HOURS_MAX = 24;

export interface WazuhRuleValues {
	min_level: number | null;
	/** As typed: separated by commas, spaces or line breaks */
	groups: string;
	rule_ids: string;
	mitre_ids: string;
	unlinked: boolean;
	neodesk_events: boolean;
	open_ticket: boolean;
	brake_per_hour_count: number | null;
	/** Which actions the rule takes, each with its dry run */
	actions: Record<RuleActionName, { on: boolean; dry_run: boolean }>;
	isolate_hours: number | null;
	block_hours: number | null;
}

export interface WazuhRulePart {
	min_level: number;
	groups: string[];
	rule_ids: string[];
	mitre_ids: string[];
	unlinked: boolean;
	neodesk_events: boolean;
	open_ticket: boolean;
	brake_per_hour_count: number;
	actions: RuleAction[];
	/** The account the actions run as, set by the server */
	actions_by?: string;
}

export function wazuhRuleValues(part: Partial<WazuhRulePart> | null | undefined): WazuhRuleValues {
	return {
		min_level: part?.min_level ?? 7,
		groups: (part?.groups ?? []).join(', '),
		rule_ids: (part?.rule_ids ?? []).join(', '),
		mitre_ids: (part?.mitre_ids ?? []).join(', '),
		unlinked: part?.unlinked ?? false,
		neodesk_events: part?.neodesk_events ?? false,
		open_ticket: part?.open_ticket ?? false,
		brake_per_hour_count: part?.brake_per_hour_count ?? DEFAULT_BRAKE,
		actions: Object.fromEntries(
			RULE_ACTIONS.map((name) => {
				const a = part?.actions?.find((x) => x.action === name);
				return [name, { on: !!a, dry_run: !!a?.dry_run }];
			})
		) as WazuhRuleValues['actions'],
		isolate_hours: part?.actions?.find((x) => x.action === 'isolate')?.until_hours ?? ISOLATE_HOURS_DEFAULT,
		block_hours:
			part?.actions?.find((x) => x.action === 'block_sessions')?.until_hours ?? ISOLATE_HOURS_DEFAULT
	};
}

export type WazuhRuleField =
	| 'min_level'
	| 'groups'
	| 'rule_ids'
	| 'mitre_ids'
	| 'brake_per_hour_count'
	| 'isolate_hours'
	| 'block_hours';
export type WazuhRuleCheck =
	{ ok: true; part: WazuhRulePart } | { ok: false; field: WazuhRuleField; value?: string };

const listPatterns: Record<'groups' | 'rule_ids' | 'mitre_ids', RegExp> = {
	groups: groupPattern,
	rule_ids: ruleIdPattern,
	mitre_ids: /^T[0-9]{4}(\.[0-9]{3})?$/
};

function splitList(raw: string): string[] {
	return [...new Set(raw.split(/[\s,]+/).filter(Boolean))];
}

/** The rule's Wazuh part, checked as the server checks it, or the field to fix */
export function wazuhRulePart(v: WazuhRuleValues): WazuhRuleCheck {
	const level = v.min_level;
	if (typeof level !== 'number' || !Number.isInteger(level) || level < 0 || level > 16)
		return { ok: false, field: 'min_level' };
	const lists = {} as Record<'groups' | 'rule_ids' | 'mitre_ids', string[]>;
	for (const key of ['groups', 'rule_ids', 'mitre_ids'] as const) {
		const items = splitList(key === 'mitre_ids' ? v[key].toUpperCase() : v[key]);
		if (items.length > MAX_LIST) return { ok: false, field: key };
		const bad = items.find((item) => !listPatterns[key].test(item));
		if (bad !== undefined) return { ok: false, field: key, value: bad };
		lists[key] = items;
	}
	const brake = v.brake_per_hour_count;
	if (typeof brake !== 'number' || !Number.isInteger(brake) || brake < 1 || brake > MAX_BRAKE)
		return { ok: false, field: 'brake_per_hour_count' };
	const actions: RuleAction[] = [];
	for (const name of RULE_ACTIONS) {
		const a = v.actions[name];
		if (!a.on) continue;
		const out: RuleAction = { action: name };
		if (a.dry_run) out.dry_run = true;
		if (name === 'isolate' || name === 'block_sessions') {
			const field = name === 'isolate' ? 'isolate_hours' : 'block_hours';
			const h = v[field];
			if (typeof h !== 'number' || !Number.isInteger(h) || h < 1 || h > ISOLATE_HOURS_MAX)
				return { ok: false, field };
			out.until_hours = h;
		}
		actions.push(out);
	}
	return {
		ok: true,
		part: {
			min_level: level,
			...lists,
			unlinked: v.unlinked,
			neodesk_events: v.neodesk_events,
			open_ticket: v.open_ticket,
			brake_per_hour_count: brake,
			actions
		}
	};
}

/** Whether the rule editor offers the type: when a connection imports alerts, or the rule already is one */
export function offerWazuhType(importing: boolean, currentType: string | undefined): boolean {
	return importing || currentType === WAZUH_RULE_TYPE;
}
