/**
 * Alerts and automation without a DOM: the choices the forms offer, tones
 * for severities and command states, the rule body and its checks, and the
 * page's tab in the URL (?tab=alerts|commands|maintenance; rules is the
 * default and leaves the parameter out).
 */

import type { Alert, AlertRule, RuleBody } from '#lib/api/automation.ts';
import { checkAddresses } from '#lib/channels/model.ts';
import {
	DEFAULT_WAZUH_RULE,
	ruleDescriptionText,
	ruleNameText,
	WAZUH_RULE_TYPE,
	wazuhRulePart,
	wazuhRuleValues,
	type WazuhRuleField,
	type WazuhRuleValues
} from '#lib/integrations/wazuh/alerts.ts';
import type { Tone } from '#lib/util/display.ts';

export const TABS = ['rules', 'alerts', 'commands', 'maintenance', 'responses'] as const;
export type AutomationTab = (typeof TABS)[number];

/**
 * The tab of ?tab=; commands only when the account may send them
 * (device.connect besides server.config), maintenance only when it may
 * see devices (device.view)
 */
export function tabFrom(param: string | null, commands = true, maintenance = true): AutomationTab {
	if (param === 'commands' && !commands) return 'rules';
	if (param === 'maintenance' && !maintenance) return 'rules';
	return (TABS as readonly string[]).includes(param ?? '') ? (param as AutomationTab) : 'rules';
}

/** The URL for a tab, keeping other parameters */
export function urlForTab(url: URL, tab: AutomationTab): URL {
	const next = new URL(url);
	if (tab === 'rules') next.searchParams.delete('tab');
	else next.searchParams.set('tab', tab);
	return next;
}

export const CONDITION_TYPES = [
	'cpu_usage',
	'memory_usage',
	'disk_usage',
	'offline_duration',
	'idle_duration',
	'date_field_within',
	'custom'
] as const;

/** The condition type of the rules that watch a date field of the devices */
export const DATE_FIELD_TYPE = 'date_field_within';
/** The most days ahead a date field rule looks */
export const MAX_DATE_FIELD_DAYS = 3650;
/** The condition type of the rules on idle time, and the shortest time they take */
export const IDLE_TYPE = 'idle_duration';
export const MIN_IDLE_SECONDS = 600;

/**
 * Whether a rule is checked with what the apps report: one on idle time
 * only with "greater than" and ten minutes or more (alerts.IdleRuleRuns of
 * the server), so nobody can tell from it when somebody comes and goes
 */
export function runsForApps(r: {
	condition_type: string;
	condition_op: string;
	condition_value: number | null;
}): boolean {
	return (
		r.condition_type !== IDLE_TYPE ||
		(r.condition_op === 'gt' && (r.condition_value ?? 0) >= MIN_IDLE_SECONDS)
	);
}

export const OPERATORS = ['gt', 'gte', 'lt', 'lte', 'eq', 'neq'] as const;
export const SEVERITIES = ['info', 'warning', 'critical'] as const;
/** What a NeoDesk client runs as a fleet task: a script in its shell, and a restart of the computer */
export const COMMAND_TYPES = ['shell', 'reboot'] as const;

/** A translated label for a stored value, or the value itself when there is no string for it */
export function labelFor(t: (key: string) => string, prefix: string, value: string): string {
	const key =
		prefix === 'type' && value === WAZUH_RULE_TYPE
			? 'wazuh_alerts.rule_type'
			: `automation.${prefix}_${value}`;
	const word = t(key);
	return word === key ? value : word;
}

/** critical and high: danger; warning and medium: warning; info, low and anything else: neutral */
export function severityTone(sev: string): Tone {
	if (sev === 'critical' || sev === 'high') return 'danger';
	if (sev === 'warning' || sev === 'medium') return 'warning';
	return 'neutral';
}

/** A command's state, as its fleet run has it (not_delivered: sent before commands went through the fleet) */
export function commandTone(status: string): Tone {
	if (status === 'failed' || status === 'error' || status === 'timeout') return 'danger';
	if (status === 'unsupported') return 'warning';
	if (status === 'completed' || status === 'success' || status === 'running') return 'good';
	if (status === 'cancelled' || status === 'skipped' || status === 'not_delivered') return 'neutral';
	return 'waiting';
}

/** The unit next to the threshold: seconds for durations, percent for usage, days for date fields, none for custom */
export function unitKey(type: string): string | null {
	if (type === 'custom') return null;
	if (type === DATE_FIELD_TYPE) return 'customfields.alert_days_unit';
	return /_duration$/.test(type) ? 'automation.unit_seconds' : 'automation.unit_percent';
}

/**
 * When the server checks a condition, as a string key with its English
 * text; null for Custom, which the server never checks
 */
export function checkedWhenKey(type: string): { key: string; fallback: string } | null {
	switch (type) {
		case 'cpu_usage':
		case 'memory_usage':
			return {
				key: 'automation.checked_usage',
				fallback: 'Checked with each usage report from a device.'
			};
		case 'disk_usage':
			return { key: 'automation.checked_disk', fallback: 'Checked with each usage report from a device.' };
		case 'idle_duration':
			return {
				key: 'automation.checked_idle',
				fallback:
					"Checked with each usage report from a device that shares its idle time. A policy or the app's settings turn that on."
			};
		case 'offline_duration':
			return {
				key: 'automation.checked_offline',
				fallback:
					"Checked once a minute. A paused computer doesn't count as offline: it is on and only takes no connections."
			};
		case WAZUH_RULE_TYPE:
			return {
				key: 'wazuh_alerts.rule_checked',
				fallback: 'Checked each time NeoDesk reads alerts from Wazuh.'
			};
		case DATE_FIELD_TYPE:
			return {
				key: 'customfields.alert_checked',
				fallback: 'Checked once a day, and right after you save the rule. Each device alerts once per date.'
			};
		default:
			return null;
	}
}

export function isAcknowledged(a: Pick<Alert, 'acknowledged' | 'acknowledged_at'>): boolean {
	return a.acknowledged || !!a.acknowledged_at;
}

export interface RuleValues {
	name: string;
	description: string;
	condition_type: string;
	condition_op: string;
	/** The field's text: empty is "no threshold" */
	condition_value: number | null;
	severity: string;
	scope_device_id: string;
	enabled: boolean;
	/** The mail addresses as typed: separated by commas or line breaks */
	notify_emails: string;
	/** The date field's key, for date_field_within rules */
	condition_field: string;
	/** What a wazuh_alert rule matches */
	wazuh: WazuhRuleValues;
}

export function ruleValues(r: AlertRule | null): RuleValues {
	return {
		// The server's default Wazuh rule opens in the reader's language
		name: ruleNameText(r?.name ?? ''),
		description: ruleDescriptionText(r?.description ?? ''),
		condition_type: r?.condition_type || 'cpu_usage',
		condition_op: r?.condition_op || 'gt',
		condition_value: r ? r.condition_value : null,
		severity: r?.severity || 'warning',
		scope_device_id: r?.scope_device_id ?? '',
		// A new rule starts on
		enabled: r ? r.enabled : true,
		notify_emails: r?.notify_emails ?? '',
		condition_field: r?.condition_field ?? '',
		wazuh: wazuhRuleValues(r?.wazuh)
	};
}

export type RuleCheck =
	| { ok: true; body: RuleBody }
	| { ok: false; field: 'name' | 'condition_value' | 'condition_field' }
	| { ok: false; field: 'notify_emails'; address: string }
	| { ok: false; field: 'wazuh'; wazuh: WazuhRuleField; value?: string };

/**
 * The body to save, or the field to fix. A custom rule has no limit: its
 * stored value stays (or 0). A date field rule needs its field and a whole
 * number of days from 0 to MAX_DATE_FIELD_DAYS; it compares with lte. The
 * mail addresses go as notify_emails, joined with ", "; the first one the
 * server would refuse is named.
 */
export function ruleBody(
	v: RuleValues,
	stored?:
		| (Pick<AlertRule, 'name' | 'description'> &
				Partial<Pick<AlertRule, 'condition_type' | 'condition_op' | 'condition_value'>>)
		| null
): RuleCheck {
	// The server's default rule shows translated: saved while the fields
	// still hold the translation, it keeps the server's own words, so every
	// reader goes on seeing it in their language
	v = {
		...v,
		name: storedServerText(v.name, stored?.name, DEFAULT_WAZUH_RULE.name, ruleNameText),
		description: storedServerText(
			v.description,
			stored?.description,
			DEFAULT_WAZUH_RULE.description,
			ruleDescriptionText
		)
	};
	const name = v.name.trim();
	if (!name) return { ok: false, field: 'name' };
	if (v.condition_type === WAZUH_RULE_TYPE) {
		const part = wazuhRulePart(v.wazuh);
		if (!part.ok) return { ok: false, field: 'wazuh', wazuh: part.field, value: part.value };
		const mail = checkAddresses(v.notify_emails);
		if (!mail.ok) return { ok: false, field: 'notify_emails', address: mail.address };
		return {
			ok: true,
			body: {
				name,
				description: v.description.trim(),
				condition_type: WAZUH_RULE_TYPE,
				condition_op: 'gte',
				condition_value: part.part.min_level,
				severity: v.severity,
				scope_device_id: null,
				enabled: v.enabled,
				notify_emails: mail.value,
				wazuh: part.part
			}
		};
	}
	const n = v.condition_value;
	const has = typeof n === 'number' && Number.isFinite(n);
	if (v.condition_type !== 'custom' && !has) return { ok: false, field: 'condition_value' };
	// A stored rule that doesn't run keeps its condition while the rest is changed
	const sameCondition =
		stored?.condition_type === v.condition_type &&
		stored?.condition_op === v.condition_op &&
		stored?.condition_value === n;
	if (!runsForApps(v) && !sameCondition) return { ok: false, field: 'condition_value' };
	const date = v.condition_type === DATE_FIELD_TYPE;
	if (date && !v.condition_field) return { ok: false, field: 'condition_field' };
	if (date && !(Number.isInteger(n) && (n as number) >= 0 && (n as number) <= MAX_DATE_FIELD_DAYS))
		return { ok: false, field: 'condition_value' };
	const mail = checkAddresses(v.notify_emails);
	if (!mail.ok) return { ok: false, field: 'notify_emails', address: mail.address };
	return {
		ok: true,
		body: {
			name,
			description: v.description.trim(),
			condition_type: v.condition_type,
			condition_op: date ? 'lte' : v.condition_op,
			condition_value: has ? n : 0,
			severity: v.severity,
			scope_device_id: v.scope_device_id.trim() || null,
			enabled: v.enabled,
			notify_emails: mail.value,
			...(date ? { condition_field: v.condition_field } : {})
		}
	};
}

/** The server's text when the rule has it and the field still shows its translation, else what was typed */
function storedServerText(
	typed: string,
	stored: string | undefined,
	server: string,
	translate: (s: string) => string
): string {
	return stored === server && typed.trim() === translate(server).trim() ? server : typed;
}

/** Cut a long payload for the table; the full text is in the title and the details */
export function truncate(s: string, max = 40): string {
	return s.length > max ? s.slice(0, max) + '…' : s;
}
