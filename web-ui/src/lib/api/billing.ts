/**
 * Support packages and contracts (routes/commercialization.routes.js).
 * Only what the device list needs so far (a package for a device group);
 * the billing pages add the rest when they are ported. These routes answer
 * without the { success, data } envelope.
 */

import * as v from 'valibot';
import { api, Text } from './client.ts';
import { NumOrNull, Texts } from './lists.ts';

export const Package = v.looseObject({
	id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	name: Text,
	included_minutes: v.optional(v.nullable(v.number())),
	currency: Text
});
export type Package = v.InferOutput<typeof Package>;

const PackageList = v.pipe(
	v.looseObject({
		packages: v.optional(v.array(Package)),
		data: v.optional(v.looseObject({ packages: v.optional(v.array(Package)) }))
	}),
	v.transform((o) => o.data?.packages ?? o.packages ?? [])
);

const Any = v.unknown();

/** Needs billing.view */
export function listPackages(signal?: AbortSignal) {
	return api(PackageList, '/api/panel/billing/packages', { signal });
}

export interface PackageInput {
	name: string;
	description: string;
	included_minutes: number;
	/** per hour, in minor units of currency */
	overage_rate_minor: number;
	/** ISO 4217; left out: the server's default currency */
	currency?: string;
}

const IdText = v.pipe(v.union([v.string(), v.number()]), v.transform(String));

/** The id of a created package: the answer is the package, bare or under data */
const Created = v.pipe(
	v.looseObject({
		id: v.optional(IdText),
		data: v.optional(v.looseObject({ id: v.optional(IdText) }))
	}),
	v.transform((o) => o.id ?? o.data?.id ?? '')
);

/** Needs billing.manage; resolves the new package's id ('' when the answer has none) */
export function createPackage(p: PackageInput): Promise<string> {
	return api(Created, '/api/panel/billing/packages', { method: 'POST', body: p });
}

/** Attach a package to a device group (needs billing.manage) */
export function assignPackageToGroup(groupGuid: string, packageId: string) {
	return api(Any, '/api/panel/billing/contracts', {
		method: 'POST',
		body: { target_type: 'device_group', target_key: groupGuid, package_id: packageId }
	});
}

/* ── The billing pages (/commercialization) ──
   Everything below is used by the packages and sessions views. Read calls
   need billing.view; writes billing.manage; work reports billing.reports;
   the exports billing.export. */

/* Fields that are always there in the output, whatever the server leaves out */
const Str = v.pipe(
	v.optional(v.nullable(v.union([v.string(), v.number()])), ''),
	v.transform((s) => (s === null ? '' : String(s)))
);
const Bool = v.pipe(
	v.optional(v.nullable(v.union([v.boolean(), v.number(), v.string()])), false),
	v.transform((b) => b === true || b === 1 || b === '1' || b === 'true')
);
const Id = v.pipe(v.union([v.string(), v.number()]), v.transform(String));
const listOf = <S extends v.GenericSchema>(key: string, item: S) =>
	v.pipe(
		v.looseObject({ [key]: v.optional(v.nullable(v.array(item)), []) }),
		v.transform((o) => (o[key] ?? []) as v.InferOutput<S>[])
	);

/** The rules a package sets for itself; a rule left out takes the server's */
export const PackageRules = v.looseObject({
	require_work_report: v.optional(v.boolean()),
	free_seconds: v.optional(v.number()),
	minimum_minutes: v.optional(v.number()),
	cap_minutes: v.optional(v.number()),
	idle_exclude: v.optional(v.boolean()),
	idle_threshold_minutes: v.optional(v.number()),
	idle_bill_threshold: v.optional(v.boolean())
});
export type PackageRules = v.InferOutput<typeof PackageRules>;

export const BillingPackage = v.looseObject({
	id: Id,
	name: Str,
	description: Str,
	included_minutes: NumOrNull,
	rounding_minutes: NumOrNull,
	/** per hour, in minor units of currency */
	overage_rate_minor: NumOrNull,
	currency: Str,
	rules: v.optional(v.nullable(PackageRules), null)
});
export type BillingPackage = v.InferOutput<typeof BillingPackage>;

/** Every package with all its fields (listPackages above keeps only what the device list needs) */
export function listBillingPackages(signal?: AbortSignal) {
	return api(listOf('packages', BillingPackage), '/api/panel/billing/packages', { signal });
}

export interface PackageBody extends PackageInput {
	rounding_minutes: number;
	/** null: the package takes the server's rules */
	rules?: PackageRules | null;
}

export function savePackage(id: string | null, p: PackageBody) {
	return id
		? api(Any, `/api/panel/billing/packages/${encodeURIComponent(id)}`, { method: 'PUT', body: p })
		: api(Any, '/api/panel/billing/packages', { method: 'POST', body: p });
}

export function deletePackage(id: string) {
	return api(Any, `/api/panel/billing/packages/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export const Preview = v.looseObject({
	period_ym: Str,
	available_periods: Texts,
	companies: Texts,
	device_count: NumOrNull,
	included_limit: NumOrNull,
	included_minutes_used: NumOrNull,
	remaining_minutes: NumOrNull,
	overage_minutes: NumOrNull,
	/** The month's overage amount, one entry per currency: never added across currencies */
	overage_totals: v.optional(
		v.nullable(v.array(v.looseObject({ currency: Str, amount_minor: NumOrNull }))),
		[]
	),
	timezone: Str
});
export type Preview = v.InferOutput<typeof Preview>;

/** One package's use in a month (period "2026-11"; none: the current month) */
export function packagePreview(id: string, period?: string, signal?: AbortSignal) {
	return api(Preview, `/api/panel/billing/packages/${encodeURIComponent(id)}/preview`, {
		query: { period },
		signal
	});
}

export const Contract = v.looseObject({
	id: Id,
	target_type: Str,
	target_key: Str,
	target_name: Str,
	package_id: Str,
	package_name: Str,
	status: Str,
	remaining_minutes: NumOrNull,
	/** per hour, in minor units of currency (the package's) */
	hourly_rate_minor: NumOrNull,
	/** null: the package's overage rate */
	overage_rate_minor: NumOrNull,
	currency: Str,
	valid_from: Str,
	valid_until: Str,
	current_period_ym: Str
});
export type Contract = v.InferOutput<typeof Contract>;

export function listContracts(filter: { status?: string; target_type?: string } = {}, signal?: AbortSignal) {
	return api(listOf('contracts', Contract), '/api/panel/billing/contracts', { query: { ...filter }, signal });
}

export interface ContractBody {
	target_type?: string;
	target_key?: string;
	package_id?: string;
	status?: string;
	remaining_minutes?: number;
	hourly_rate_minor?: number;
	overage_rate_minor?: number | null;
	valid_from?: string | null;
	valid_until?: string | null;
}

export function createContract(body: ContractBody) {
	return api(Any, '/api/panel/billing/contracts', { method: 'POST', body });
}

export function updateContract(id: string, body: ContractBody) {
	return api(Any, `/api/panel/billing/contracts/${encodeURIComponent(id)}`, { method: 'PUT', body });
}

export function deleteContract(id: string) {
	return api(Any, `/api/panel/billing/contracts/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export const BillingSession = v.looseObject({
	id: Id,
	org_id: Str,
	contract_id: Str,
	operator_id: Str,
	operator_name: Str,
	device_id: Str,
	device_name: Str,
	relay_uuid: Str,
	transport: Str,
	status: Str,
	billing_phase: Str,
	started_at: Str,
	ended_at: Str,
	raw_seconds: NumOrNull,
	billed_minutes: NumOrNull,
	included_minutes_used: NumOrNull,
	overage_minutes: NumOrNull,
	/** minor units of currency */
	amount_included_minor: NumOrNull,
	amount_overage_minor: NumOrNull,
	currency: Str,
	clock_offset_ms_at_start: NumOrNull,
	clock_synced_at_start: Bool
});
export type BillingSession = v.InferOutput<typeof BillingSession>;

export interface SessionFilter {
	org_id?: string;
	status?: string;
	device_id?: string;
}

export function listSessions(filter: SessionFilter = {}, signal?: AbortSignal) {
	return api(listOf('sessions', BillingSession), '/api/panel/billing/sessions', {
		query: { ...filter },
		signal
	});
}

export const WorkReport = v.looseObject({
	session_id: Str,
	operator_id: Str,
	summary: Str,
	category: Str,
	ticket_ref: Str,
	created_at: Str
});
export type WorkReport = v.InferOutput<typeof WorkReport>;

export function listReports(filter: { org_id?: string } = {}, signal?: AbortSignal) {
	return api(listOf('reports', WorkReport), '/api/panel/billing/reports', { query: { ...filter }, signal });
}

export function writeReport(
	sessionId: string,
	body: { summary: string; category: string; ticket_ref: string }
) {
	return api(Any, `/api/panel/billing/sessions/${encodeURIComponent(sessionId)}/report`, {
		method: 'POST',
		body
	});
}

/** One session with what its ledger says about pauses and rules */
export const SessionPause = v.looseObject({
	from: Str,
	to: Str,
	seconds: NumOrNull,
	unbilled_seconds: NumOrNull
});
export type SessionPause = v.InferOutput<typeof SessionPause>;

export const Breakdown = v.looseObject({
	pauses: v.optional(v.nullable(v.array(SessionPause)), []),
	unbilled_seconds: NumOrNull,
	rules: Texts
});
export type Breakdown = v.InferOutput<typeof Breakdown>;

export async function sessionBreakdown(id: string, signal?: AbortSignal): Promise<Breakdown | null> {
	const out = await api(
		v.looseObject({ breakdown: v.optional(v.nullable(Breakdown), null) }),
		`/api/panel/billing/sessions/${encodeURIComponent(id)}`,
		{ signal }
	);
	return out.breakdown;
}

/** The server-wide billing rules (Billing settings) */
export const BillingRules = v.object({
	default_rounding_minutes: v.optional(v.number(), 1),
	/** ISO 4217 code a new package takes when it names none */
	default_currency: v.optional(v.string(), 'EUR'),
	require_work_report: v.optional(v.boolean(), false),
	free_seconds: v.optional(v.number(), 0),
	minimum_minutes: v.optional(v.number(), 0),
	cap_minutes: v.optional(v.number(), 0),
	idle_exclude: v.optional(v.boolean(), false),
	idle_threshold_minutes: v.optional(v.number(), 2),
	idle_bill_threshold: v.optional(v.boolean(), false)
});
export type BillingRules = v.InferOutput<typeof BillingRules>;

const RulesAnswer = v.looseObject({ rules: v.optional(v.looseObject(BillingRules.entries), {}) });

/** Needs billing.view */
export async function getBillingRules(signal?: AbortSignal): Promise<BillingRules> {
	const out = await api(RulesAnswer, '/api/panel/billing/rules', { signal });
	return v.parse(BillingRules, out.rules);
}

/** Needs billing.manage */
export async function saveBillingRules(rules: BillingRules): Promise<BillingRules> {
	const out = await api(RulesAnswer, '/api/panel/billing/rules', { method: 'PUT', body: rules });
	return v.parse(BillingRules, out.rules);
}

/** Whether the server clock is in sync (billing may refuse sessions otherwise) */
export function timesyncStatus(signal?: AbortSignal) {
	return api(v.looseObject({ synced: Bool }), '/api/panel/billing/timesync/status', { signal });
}

export const EmailConfig = v.object({
	help_requests_enabled: v.optional(v.boolean(), true),
	notify_assigned_operators: v.optional(v.boolean(), true),
	fallback_alert_email: v.optional(v.boolean(), true),
	include_folder_in_subject: v.optional(v.boolean(), true)
});
export type EmailConfig = v.InferOutput<typeof EmailConfig>;

const EmailAnswer = v.looseObject({
	config: v.optional(v.looseObject(EmailConfig.entries), {})
});

export async function getEmailConfig(signal?: AbortSignal): Promise<EmailConfig> {
	const out = await api(EmailAnswer, '/api/panel/commercialization/email-config', { signal });
	return v.parse(EmailConfig, out.config);
}

export async function saveEmailConfig(config: EmailConfig): Promise<EmailConfig> {
	const out = await api(EmailAnswer, '/api/panel/commercialization/email-config', {
		method: 'PUT',
		body: config
	});
	return v.parse(EmailConfig, out.config);
}

/** Whether email sending (SMTP) is set up */
export async function smtpConfigured(signal?: AbortSignal): Promise<boolean> {
	const out = await api(
		v.looseObject({ configured: Bool, data: v.optional(v.looseObject({ configured: Bool })) }),
		'/api/panel/commercialization/smtp-status',
		{ signal }
	);
	return out.configured || !!out.data?.configured;
}

export const Org = v.looseObject({ id: Id, name: Str });
export type Org = v.InferOutput<typeof Org>;

/** Organizations for the sessions filter (GET /api/panel/org; the people pages own the rest of it) */
export function listOrgs(signal?: AbortSignal) {
	return api(
		v.pipe(
			v.looseObject({
				organizations: v.optional(v.nullable(v.array(Org))),
				orgs: v.optional(v.nullable(v.array(Org))),
				data: v.optional(v.looseObject({ organizations: v.optional(v.nullable(v.array(Org))) }))
			}),
			v.transform((o) => o.organizations ?? o.orgs ?? o.data?.organizations ?? [])
		),
		'/api/panel/org',
		{ signal }
	);
}

/** Download URLs (the server answers a file; needs billing.export) */
export function sessionsExportUrl(filter: SessionFilter): string {
	const q = new URLSearchParams({ format: 'csv' });
	for (const [k, val] of Object.entries(filter)) if (val) q.set(k, String(val));
	return `/api/panel/billing/sessions/export?${q.toString()}`;
}

export function reportsExportUrl(format: 'csv' | 'pdf', orgId?: string): string {
	const q = new URLSearchParams({ format });
	if (orgId) q.set('org_id', orgId);
	return `/api/panel/billing/reports/export?${q.toString()}`;
}
