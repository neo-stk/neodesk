/**
 * Audit log forwarding (Security audit › Forwarding): how long the audit
 * log and the server events are kept and the check of the audit log's
 * hash chain (routes/settings/auditchain.go; reading needs audit.view,
 * saving the retention server.config), when NeoDesk tells of something
 * unusual (routes/settings/detections.go), and the syslog targets that send
 * the audit log to a SIEM (routes/integrations, server.config).
 */

import * as v from 'valibot';
import { ApiError, api, request, TimeMsOr0, wrapped } from './client.ts';

const Str = v.pipe(
	v.optional(v.nullable(v.union([v.string(), v.number()])), ''),
	v.transform((s) => (s === null || s === undefined ? '' : String(s)))
);
const Int = v.pipe(
	v.optional(v.nullable(v.number()), 0),
	v.transform((n) => n ?? 0)
);

/* ── Retention ── */

export const Retention = v.looseObject({ days: Int, default_days: Int, max_days: Int });
export type Retention = v.InferOutput<typeof Retention>;

export function getRetention(signal?: AbortSignal): Promise<Retention> {
	return api(wrapped(Retention), '/api/settings/audit/retention', { signal });
}

/** 400 invalid_days for a number outside 0 to max_days */
export function setRetention(days: number): Promise<Retention> {
	return api(wrapped(Retention), '/api/settings/audit/retention', { method: 'PUT', body: { days } });
}

/* ── Detections ── */

const Thresholds = {
	raised_role_minutes: Int,
	sweep_device_count: Int,
	sweep_minutes: Int,
	first_fleet_task_device_count: Int,
	audit_chain: v.optional(v.boolean(), false)
};

export const Detections = v.looseObject({ ...Thresholds, max_minutes: Int, max_devices: Int });
export type Detections = v.InferOutput<typeof Detections>;

export function getDetections(signal?: AbortSignal): Promise<Detections> {
	return api(wrapped(Detections), '/api/settings/security/detections', { signal });
}

/** 400 invalid_threshold for a number outside its range */
export function setDetections(body: Pick<Detections, keyof typeof Thresholds>): Promise<Detections> {
	return api(wrapped(Detections), '/api/settings/security/detections', { method: 'PUT', body });
}

/* ── Hash chain ── */

const Link = v.looseObject({ seq: Int, hash: Str });

export const ChainProblem = v.looseObject({ id: Int, seq: Int, reason: Str, message: Str });
export type ChainProblem = v.InferOutput<typeof ChainProblem>;

export const ChainReport = v.looseObject({
	ok: v.optional(v.boolean(), false),
	checked: Int,
	sealed: Int,
	first_seq: Int,
	last_seq: Int,
	anchor: v.optional(Link, { seq: 0, hash: '' }),
	head: v.optional(Link, { seq: 0, hash: '' }),
	problem: v.optional(v.nullable(ChainProblem), null)
});
export type ChainReport = v.InferOutput<typeof ChainReport>;

/**
 * Seals what waits and walks the chain. A broken chain answers 409
 * audit_chain_broken with the report; it comes back here as a report with
 * ok false and the problem, not as an error.
 */
export async function verifyAudit(): Promise<ChainReport> {
	try {
		return await api(wrapped(ChainReport), '/api/settings/audit/verify', { method: 'POST', body: {} });
	} catch (err) {
		if (err instanceof ApiError && err.status === 409 && err.code === 'audit_chain_broken') {
			const body = err.data as { data?: unknown } | null;
			const report = v.safeParse(ChainReport, body?.data);
			if (report.success) return { ...report.output, ok: false };
		}
		throw err;
	}
}

/* ── Syslog targets ── */

export const SyslogTarget = v.looseObject({
	id: v.string(),
	kind: Str,
	name: Str,
	url: Str,
	events: v.pipe(
		v.optional(v.nullable(v.array(v.string())), []),
		v.transform((e) => e ?? [])
	),
	settings: v.pipe(
		v.optional(v.nullable(v.record(v.string(), v.unknown())), {}),
		v.transform((s) => s ?? {})
	),
	enabled: v.optional(v.boolean(), false),
	disabled_reason: Str,
	failures: Int,
	failing_since: TimeMsOr0,
	last_success_at: TimeMsOr0,
	last_failure_at: TimeMsOr0
});
export type SyslogTarget = v.InferOutput<typeof SyslogTarget>;

export async function listSyslogTargets(signal?: AbortSignal): Promise<SyslogTarget[]> {
	const out = await api(
		wrapped(v.looseObject({ targets: v.optional(v.nullable(v.array(SyslogTarget)), []) })),
		'/api/integrations/targets',
		{ query: { kind: 'syslog' }, signal }
	);
	return out.targets ?? [];
}

/** The event types a target can subscribe to, in the server's order */
export async function listEventTypes(signal?: AbortSignal): Promise<string[]> {
	const out = await api(
		wrapped(v.looseObject({ events: v.optional(v.nullable(v.array(v.string())), []) })),
		'/api/integrations/events',
		{ signal }
	);
	return out.events ?? [];
}

const path = (id: string) => `/api/integrations/targets/${encodeURIComponent(id)}`;

/** 400 with code invalid_<field> and the sentence for the person */
export function createSyslogTarget(body: object): Promise<SyslogTarget> {
	return api(wrapped(SyslogTarget), '/api/integrations/targets', { method: 'POST', body });
}

export function updateSyslogTarget(id: string, body: object): Promise<SyslogTarget> {
	return api(wrapped(SyslogTarget), path(id), { method: 'PATCH', body });
}

export async function deleteSyslogTarget(id: string): Promise<void> {
	await request(path(id), { method: 'DELETE' });
}

export const Delivery = v.looseObject({
	id: Str,
	event_type: Str,
	status: Str,
	attempts: Int,
	last_status: Int,
	last_error: Str,
	duration_ms: Int,
	created_at: TimeMsOr0,
	updated_at: TimeMsOr0
});
export type Delivery = v.InferOutput<typeof Delivery>;

/** One test message, sent now; answers its delivery */
export function testSyslogTarget(id: string): Promise<Delivery> {
	return api(wrapped(Delivery), `${path(id)}/test`, { method: 'POST', body: {} });
}

/** The last `limit` deliveries of a target, newest first */
export async function listDeliveries(id: string, limit = 50, signal?: AbortSignal): Promise<Delivery[]> {
	const out = await api(
		wrapped(v.looseObject({ deliveries: v.optional(v.nullable(v.array(Delivery)), []) })),
		`${path(id)}/deliveries`,
		{ query: { limit }, signal }
	);
	return out.deliveries ?? [];
}
