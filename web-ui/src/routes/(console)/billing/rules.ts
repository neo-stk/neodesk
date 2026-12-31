/**
 * The billing rules as Billing settings and the package sheet show them:
 * their names, their values in words for the save bar, the bounds the
 * server takes (billing/rules.go) and the reasons a value is refused.
 */

import type { BillingRules } from '#lib/api/billing.ts';
import { formatNumber } from '#lib/i18n/format.ts';
import { tf } from '#lib/i18n/i18n.svelte.ts';

export type RuleKey = keyof BillingRules;

const LABEL: Record<RuleKey, [string, string]> = {
	idle_exclude: ['commercialization.rules.idle_exclude', 'Leave out idle time'],
	idle_threshold_minutes: ['commercialization.rules.idle_threshold', 'Idle after'],
	idle_bill_threshold: ['commercialization.rules.idle_bill_threshold', 'Idle stretch'],
	free_seconds: ['commercialization.rules.free_seconds', 'Free short sessions'],
	minimum_minutes: ['commercialization.rules.minimum', 'Minimum charge'],
	cap_minutes: ['commercialization.rules.cap', 'Cap per session'],
	require_work_report: ['commercialization.rules.require_report', 'Work report required'],
	default_rounding_minutes: ['commercialization.rules.default_rounding', 'Rounding of new packages'],
	default_currency: ['commercialization.rules.default_currency', 'Currency of new packages']
};

export const ruleLabel = (k: RuleKey): string => tf(LABEL[k][0], LABEL[k][1]);

const off = () => tf('commercialization.rules.off', 'off');
const min = (n: number) => tf('commercialization.rules.n_min', '{count} min', { count: formatNumber(n) });

/** A rule's value in words ("15 min", "off", "the whole stretch") */
export function ruleFormat(k: RuleKey, v: unknown): string {
	switch (k) {
		case 'idle_bill_threshold':
			return v
				? tf('commercialization.rules.idle_past_threshold', 'only the part past the threshold')
				: tf('commercialization.rules.idle_whole', 'the whole stretch');
		case 'idle_exclude':
		case 'require_work_report':
			return v ? tf('settings_ui.on', 'on') : off();
		case 'free_seconds':
			return Number(v)
				? tf('commercialization.rules.n_s', '{count} s', { count: formatNumber(Number(v)) })
				: off();
		case 'idle_threshold_minutes':
		case 'default_rounding_minutes':
			return min(Number(v));
		case 'default_currency':
			return String(v ?? '');
		default:
			return Number(v) ? min(Number(v)) : off();
	}
}

/** The numbers the server takes for each rule */
export const RULE_RANGE = {
	idle_threshold_minutes: [1, 120],
	free_seconds: [0, 3600],
	minimum_minutes: [0, 1440],
	cap_minutes: [0, 10080],
	default_rounding_minutes: [1, 240]
} as const satisfies Partial<Record<RuleKey, readonly [number, number]>>;

export type NumberRule = keyof typeof RULE_RANGE;

/** What a number field holds: 0 when empty, NaN when it is no whole number of 0 or more */
export function wholeNumber(raw: string | number | null | undefined): number {
	if (raw === null || raw === undefined || String(raw).trim() === '') return 0;
	const n = Number(raw);
	return Number.isInteger(n) && n >= 0 ? n : Number.NaN;
}

/**
 * Why the numbers in `values` are refused, by rule; a rule `values`
 * leaves out is not checked. A cap below the minimum charge is refused
 * on the cap.
 */
export function ruleErrors(values: Partial<BillingRules>): Partial<Record<NumberRule, string>> {
	const out: Partial<Record<NumberRule, string>> = {};
	for (const [k, [lo, hi]] of Object.entries(RULE_RANGE) as [NumberRule, readonly [number, number]][]) {
		if (!(k in values) || values[k] === undefined) continue;
		const n = values[k];
		if (typeof n !== 'number' || !Number.isInteger(n) || n < lo || n > hi)
			out[k] = tf('commercialization.rules.range', 'A whole number from {min} to {max}.', {
				min: lo,
				max: hi
			});
	}
	const lo = values.minimum_minutes ?? 0;
	const cap = values.cap_minutes ?? 0;
	if (!out.cap_minutes && !out.minimum_minutes && cap > 0 && lo > cap)
		out.cap_minutes = tf('commercialization.rules.cap_below_minimum', 'The cap is below the minimum charge.');
	return out;
}

/* ── A package's own rules (the package sheet) ── */

/** The rules a package can set; the rounding of new packages is the server's only */
export const PACKAGE_RULES = [
	'idle_exclude',
	'idle_threshold_minutes',
	'idle_bill_threshold',
	'free_seconds',
	'minimum_minutes',
	'cap_minutes',
	'require_work_report'
] as const satisfies readonly RuleKey[];
export type PackageRule = (typeof PACKAGE_RULES)[number];

/**
 * One rule in the sheet: "server" takes the server's rule; otherwise the
 * package's own value, "on"/"off" for a switch, "whole"/"past" for the
 * idle stretch and the number as text for the others.
 */
export type PackageRuleForm = Record<PackageRule, string | number>;

const SWITCHES = new Set<PackageRule>(['idle_exclude', 'require_work_report']);

/** The form of a package's rules (null: it takes every server rule) */
export function packageRuleForm(
	rules: Partial<Record<PackageRule, unknown>> | null | undefined
): PackageRuleForm {
	const out = {} as PackageRuleForm;
	for (const k of PACKAGE_RULES) {
		const v = rules?.[k];
		if (v === undefined || v === null) out[k] = 'server';
		else if (SWITCHES.has(k)) out[k] = v ? 'on' : 'off';
		else if (k === 'idle_bill_threshold') out[k] = v ? 'past' : 'whole';
		else out[k] = String(v);
	}
	return out;
}

/** The rules the package sends, null when it takes every server rule */
export function packageRulesBody(form: PackageRuleForm): Partial<BillingRules> | null {
	const out: Partial<Record<PackageRule, number | boolean>> = {};
	for (const k of PACKAGE_RULES) {
		const v = form[k];
		if (v === 'server') continue;
		if (SWITCHES.has(k)) out[k] = v === 'on';
		else if (k === 'idle_bill_threshold') out[k] = v === 'past';
		else out[k] = wholeNumber(v);
	}
	return Object.keys(out).length ? (out as Partial<BillingRules>) : null;
}
