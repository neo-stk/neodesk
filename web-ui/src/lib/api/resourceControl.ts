/**
 * USB and drive access (routes/resource-control.routes.js): the device list,
 * the summary of how many devices follow their rules, and one device's rules
 * per category. All need server.config.
 *
 * A device's rules are the ones it follows: its own of each kind, else the
 * server's default. The answer is {"device_id", "policy", "sources"}, with
 * policy null while neither has a rule. The default rules are read and
 * replaced as a whole on org-policy.
 */

import * as v from 'valibot';
import { api, ApiError, request } from './client.ts';
import { listIn, Str } from './lists.ts';

const enc = encodeURIComponent;

export const RcDevice = v.looseObject({
	id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	hostname: Str,
	platform: Str,
	status: Str,
	online: v.optional(v.boolean()),
	device_type: Str,
	/** Per category: compliant, partial, noncompliant or na, once devices report it */
	resources: v.optional(v.nullable(v.record(v.string(), v.unknown())), null)
});
export type RcDevice = v.InferOutput<typeof RcDevice>;

export async function listRcDevices(signal?: AbortSignal): Promise<RcDevice[]> {
	return api(listIn(RcDevice, 'devices', 'data'), '/api/panel/resource-control/devices', { signal });
}

const Count = v.pipe(
	v.optional(v.nullable(v.union([v.number(), v.string()])), 0),
	v.transform((n) => (Number.isFinite(Number(n)) ? Number(n) : 0))
);

export const Compliance = v.looseObject({
	total_devices: Count,
	compliant: Count,
	non_compliant: v.optional(v.nullable(v.union([v.number(), v.string()]))),
	noncompliant: v.optional(v.nullable(v.union([v.number(), v.string()]))),
	no_policy: Count,
	/** Devices with rules that have not reported on the rules they follow now */
	unreported: v.optional(v.nullable(v.union([v.number(), v.string()]))),
	/** { usb: { enforced, total } }; older builds sent [{ key, pct }] */
	categories: v.optional(v.unknown()),
	/** Per device id: the reported state of each kind of rule that limits something */
	devices: v.optional(v.unknown())
});
export type Compliance = v.InferOutput<typeof Compliance>;

export async function getCompliance(signal?: AbortSignal): Promise<Compliance> {
	return api(Compliance, '/api/panel/resource-control/compliance', { signal });
}

/** A rules answer: the rules by kind (null when there are none) and, for a device, where each kind comes from */
export interface RulesRead {
	rules: Record<string, unknown> | null;
	/** Per kind: "device" for the device's own rule, "default" for the server's default */
	sources: Record<string, string>;
	/** Per kind: what the device last reported on the rules it follows now, and why */
	reports: Record<string, { state: string; detail: string }>;
}

/** The device's reports by kind; entries without a state are left out */
function reportsOf(raw: unknown): RulesRead['reports'] {
	if (!raw || typeof raw !== 'object') return {};
	const out: RulesRead['reports'] = {};
	for (const [kind, rep] of Object.entries(raw as Record<string, unknown>)) {
		if (!rep || typeof rep !== 'object') continue;
		const { state, detail } = rep as Record<string, unknown>;
		if (typeof state !== 'string' || !state) continue;
		out[kind] = { state, detail: typeof detail === 'string' ? detail : '' };
	}
	return out;
}

const RulesAnswer = v.pipe(
	v.unknown(),
	v.transform((o): RulesRead => {
		if (!o || typeof o !== 'object') return { rules: {}, sources: {}, reports: {} };
		const r = o as Record<string, unknown>;
		const src = r.sources && typeof r.sources === 'object' ? (r.sources as Record<string, unknown>) : {};
		const sources = Object.fromEntries(Object.entries(src).map(([k, x]) => [k, String(x)]));
		const reports = reportsOf(r.reports);
		// {"policy": null}: no rules
		if ('policy' in r && r.policy === null) return { rules: null, sources, reports };
		const inner = r.data ?? r.policy;
		return {
			rules: inner && typeof inner === 'object' ? (inner as Record<string, unknown>) : r,
			sources,
			reports
		};
	})
);

/** The rules a device follows by kind, null when it has none (policy null, or 404) */
export async function getDeviceRules(id: string, signal?: AbortSignal): Promise<RulesRead> {
	try {
		return await api(RulesAnswer, `/api/panel/resource-control/policies/${enc(id)}`, { signal });
	} catch (err) {
		if (err instanceof ApiError && err.status === 404) return { rules: null, sources: {}, reports: {} };
		throw err;
	}
}

export async function saveDeviceRules(
	id: string,
	category: string,
	body: Record<string, unknown>
): Promise<void> {
	await request(`/api/panel/resource-control/policies/${enc(id)}/${enc(category)}`, { method: 'POST', body });
}

/** Drops the device's own rule of one kind, so it follows the default's again; answers the rules it follows then */
export async function useDefaultRule(id: string, category: string): Promise<RulesRead> {
	return api(RulesAnswer, `/api/panel/resource-control/policies/${enc(id)}/${enc(category)}`, {
		method: 'DELETE'
	});
}

/** The server's default rules by kind, which every device follows for a kind it has no rule of its own */
export async function getDefaultRules(signal?: AbortSignal): Promise<RulesRead> {
	return api(RulesAnswer, '/api/panel/resource-control/org-policy', { signal });
}

/** Replaces the whole default: a kind left out has no default rule afterwards. Answers the stored rules. */
export async function saveDefaultRules(body: Record<string, unknown>): Promise<RulesRead> {
	return api(RulesAnswer, '/api/panel/resource-control/org-policy', { method: 'PUT', body });
}
