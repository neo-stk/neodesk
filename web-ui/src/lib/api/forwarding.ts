/**
 * Audit log forwarding (Security audit › Forwarding): how long the audit
 * log and the server events are kept and the check of the audit log's
 * hash chain (routes/settings/auditchain.go; reading needs audit.view,
 * saving the retention server.config), and when NeoDesk tells of something
 * unusual (routes/settings/detections.go). The syslog targets that send the
 * audit log to a SIEM are targets of integrations.ts.
 */

import * as v from 'valibot';
import { ApiError, api, wrapped } from './client.ts';
import { Str } from './lists.ts';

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
	return api(wrapped(Detections), '/api/settings/audit/detections', { signal });
}

/** 400 invalid_threshold for a number outside its range */
export function setDetections(body: Pick<Detections, keyof typeof Thresholds>): Promise<Detections> {
	return api(wrapped(Detections), '/api/settings/audit/detections', { method: 'PUT', body });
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
	/** Where a repair of the database emptied the log: the entries up to seq are lost, or back from a backup */
	gaps: v.optional(v.array(v.looseObject({ seq: Int, repaired_ms: Int })), []),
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
