/**
 * The billing page (/billing, /commercialization before) without a DOM: which tab the URL
 * asks for, how minutes, money and months read, what the included-time
 * list shows, and the bodies the sheets send. Tests:
 * tests/unit/server/billing.test.ts.
 */

import type { BillingPackage, BillingSession, Contract, ContractBody } from '#lib/api/billing.ts';
import { dayKey, formatDuration, formatNumber, moneyInput, parseMoney } from '#lib/i18n/format.ts';

/* ── URL ── */

export const BILLING_TABS = ['packages', 'sessions', 'reports'] as const;
export type BillingTab = (typeof BILLING_TABS)[number];

/** ?tab= as a tab: packages, sessions and reports; anything else (the old overview and settings) is packages */
export function billingTab(raw: string | null | undefined): BillingTab {
	const v = String(raw ?? '');
	return (BILLING_TABS as readonly string[]).includes(v) ? (v as BillingTab) : 'packages';
}

/** ?tab=settings or ?settings=1 opens the billing settings (on the packages view) */
export function opensSettings(params: { get(name: string): string | null }): boolean {
	return params.get('tab') === 'settings' || params.get('settings') === '1';
}

/* ── Values ── */

/** Billing counts whole minutes, shown as a duration in hours and minutes ("26 hr 20 min"; "0 min" for none) */
export function formatMinutes(m: unknown): string {
	const n = Math.max(0, Math.round(Number(m) || 0));
	if (!n) return formatNumber(0, { style: 'unit', unit: 'minute', unitDisplay: 'short' });
	return formatDuration(n * 60, { largest: 'hour' });
}

/** The server's currency until the billing settings name another (money.DefaultCurrency) */
export const DEFAULT_CURRENCY = 'EUR';

/** The month on the server's clock (SERVER_TIMEZONE): "2026-12" */
export function thisMonth(now = new Date()): string {
	return dayKey(now, { zone: 'server' }).slice(0, 7);
}

/**
 * The billing month the server is in: it counts periods in the server time
 * zone, so around the turn of a month the reader's month can be another. A
 * package's preview names it; without a package, or when the preview fails,
 * the month on the server's clock.
 */
export async function serverMonth(
	packages: readonly Pick<BillingPackage, 'id'>[],
	preview: (id: string) => Promise<{ period_ym: string }>,
	now = new Date()
): Promise<string> {
	const first = packages[0];
	if (!first) return thisMonth(now);
	try {
		const ym = (await preview(first.id)).period_ym;
		return /^\d{4}-\d{2}$/.test(ym) ? ym : thisMonth(now);
	} catch {
		return thisMonth(now);
	}
}

/** Active: good. Pending report: waits for the operator. Closed and suspended: ended or paused, nothing wrong. */
export const STATUS_TONE: Record<string, string> = {
	active: 'good',
	pending_report: 'waiting',
	closed: 'neutral',
	suspended: 'neutral'
};

/** A session ended on the day it started, in the reader's time zone: its end shows only the time */
export function sameDay(a: unknown, b: unknown): boolean {
	const day = dayKey(a);
	return day !== '' && day === dayKey(b);
}

/* ── Packages ── */

export function filterPackages<T extends Pick<BillingPackage, 'name' | 'description'>>(
	list: readonly T[],
	q: string
): T[] {
	const s = q.trim().toLowerCase();
	if (!s) return [...list];
	return list.filter((p) => `${p.name} ${p.description}`.toLowerCase().includes(s));
}

/** Included time as a number and a unit for the package sheet: hours when it divides evenly */
export function amountFromMinutes(minutes: number): { amount: string; unit: 'hours' | 'minutes' } {
	const m = Math.max(0, Math.round(minutes || 0));
	return m % 60 === 0 ? { amount: String(m / 60), unit: 'hours' } : { amount: String(m), unit: 'minutes' };
}

export function minutesFromAmount(amount: string, unit: 'hours' | 'minutes'): number {
	const n = parseFloat(amount) || 0;
	return Math.max(0, unit === 'hours' ? Math.round(n * 60) : Math.round(n));
}

export const ROUNDING_STEPS = ['1', '5', '10', '15', '20', '30'] as const;

/** The rounding step of a package that names none (money.DefaultRoundingMinutes) */
export const DEFAULT_ROUNDING_MINUTES = 1;

/** A package's rounding as the select's choice, or "custom" with its value */
export function roundingChoice(value: number | null | undefined): { choice: string; custom: string } {
	const v = String(value || DEFAULT_ROUNDING_MINUTES);
	return (ROUNDING_STEPS as readonly string[]).includes(v)
		? { choice: v, custom: '15' }
		: { choice: 'custom', custom: v };
}

export function roundingMinutes(choice: string, custom: string): number {
	return parseInt(choice === 'custom' ? custom || '15' : choice, 10) || DEFAULT_ROUNDING_MINUTES;
}

/* ── Assignments ── */

export function filterContracts<T extends Pick<Contract, 'target_name' | 'target_key' | 'package_name'>>(
	list: readonly T[],
	q: string
): T[] {
	const s = q.trim().toLowerCase();
	if (!s) return [...list];
	return list.filter((c) => `${c.target_name} ${c.target_key} ${c.package_name}`.toLowerCase().includes(s));
}

export interface AssignValues {
	targetKey: string;
	packageId: string;
	remaining: string;
	hourlyRate: string;
	overageRate: string;
	validFrom: string;
	validUntil: string;
}

/** Dates come from <input type="date"> as YYYY-MM-DD; the end may not be before the start */
export function datesInOrder(from: string, until: string): boolean {
	return !(from && until && until < from);
}

/**
 * Whether a rate field holds an amount the currency can take: empty
 * passes (the package's value applies).
 */
export function rateValid(text: string, currency: string): boolean {
	return text.trim() === '' || parseMoney(text, currency) !== null;
}

/**
 * What a new assignment sends: empty optional fields are left out (the
 * package's values apply). The rates are minor units of the package's
 * currency, which the assignment takes.
 */
export function newContractBody(
	v: AssignValues,
	pkg: Pick<BillingPackage, 'currency'> | undefined
): ContractBody {
	const currency = pkg?.currency || DEFAULT_CURRENCY;
	const body: ContractBody = {
		target_type: 'device_group',
		target_key: v.targetKey,
		package_id: v.packageId
	};
	const hourly = parseMoney(v.hourlyRate, currency);
	const overage = parseMoney(v.overageRate, currency);
	if (v.remaining !== '') body.remaining_minutes = parseInt(v.remaining, 10);
	if (hourly !== null) body.hourly_rate_minor = hourly;
	if (overage !== null) body.overage_rate_minor = overage;
	if (v.validFrom) body.valid_from = `${v.validFrom}T00:00:00Z`;
	if (v.validUntil) body.valid_until = `${v.validUntil}T23:59:59Z`;
	return body;
}

/**
 * What an edit sends: the remaining minutes and the rates only when the
 * person changed them from `before` (the values the sheet loaded), so a
 * save does not write back minutes billed since the list was loaded; a
 * cleared overage rate is null (the package's rate). Empty dates clear
 * them. Rates are minor units of the assignment's currency.
 */
export function contractPatch(v: AssignValues, before: AssignValues, currency: string): ContractBody {
	const patch: ContractBody = {};
	const hourly = parseMoney(v.hourlyRate, currency);
	if (v.remaining !== '' && v.remaining !== before.remaining)
		patch.remaining_minutes = parseInt(v.remaining, 10);
	if (hourly !== null && v.hourlyRate !== before.hourlyRate) patch.hourly_rate_minor = hourly;
	if (v.overageRate !== before.overageRate)
		patch.overage_rate_minor = v.overageRate.trim() === '' ? null : parseMoney(v.overageRate, currency);
	patch.valid_from = v.validFrom ? `${v.validFrom}T00:00:00Z` : null;
	patch.valid_until = v.validUntil ? `${v.validUntil}T23:59:59Z` : null;
	return patch;
}

/** The sheet's values for an assignment being edited */
export function contractValues(c: Contract): AssignValues {
	return {
		targetKey: c.target_key,
		packageId: c.package_id,
		remaining: String(c.remaining_minutes ?? 0),
		hourlyRate: moneyInput(c.hourly_rate_minor ?? 0, c.currency),
		overageRate: moneyInput(c.overage_rate_minor, c.currency),
		validFrom: c.valid_from ? c.valid_from.slice(0, 10) : '',
		validUntil: c.valid_until ? c.valid_until.slice(0, 10) : ''
	};
}

/* ── Included time this month ── */

export interface UsageRow {
	contract: Contract;
	packageName: string;
	included: number;
	used: number;
	/** used / included; -1 without included time (sorted last) */
	share: number;
}

/**
 * Used time per assignment this month: the package's included minutes minus
 * the assignment's remaining minutes. A period from an earlier month is
 * reset by the server at the next session, so it counts as unused.
 */
export function usageRows(
	contracts: readonly Contract[],
	packages: readonly Pick<BillingPackage, 'id' | 'name' | 'included_minutes'>[],
	month: string
): UsageRow[] {
	const byId = new Map(packages.map((p) => [p.id, p]));
	return contracts
		.map((c) => {
			const pkg = byId.get(c.package_id);
			const included = Math.max(0, Number(pkg?.included_minutes) || 0);
			const stale = !!c.current_period_ym && c.current_period_ym !== month;
			const remaining = stale ? included : Math.max(0, Number(c.remaining_minutes) || 0);
			const used = Math.max(0, included - remaining);
			return {
				contract: c,
				packageName: c.package_name || pkg?.name || '',
				included,
				used,
				share: included ? used / included : -1
			};
		})
		.sort((a, b) => b.share - a.share);
}

/* ── Sessions ── */

/** The server ignores device_id, so the list is narrowed here as well */
export function filterByDevice<T extends Pick<BillingSession, 'device_id' | 'device_name'>>(
	list: readonly T[],
	q: string
): T[] {
	const s = q.trim().toLowerCase();
	if (!s) return [...list];
	return list.filter((x) => `${x.device_id} ${x.device_name}`.toLowerCase().includes(s));
}

/** Ended sessions read by status (when the full list fails), newest first */
export function mergeEnded<T extends Pick<BillingSession, 'started_at'>>(
	lists: readonly (readonly T[])[]
): T[] {
	return lists.flat().sort((a, b) => String(b.started_at || '').localeCompare(String(a.started_at || '')));
}

export const REPORT_CATEGORIES = ['software', 'hardware', 'network', 'account', 'other'] as const;
