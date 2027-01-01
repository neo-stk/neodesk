/**
 * The keys of Macs' background services: a Mac runs tasks with
 * administrator rights in that service, which takes them once somebody
 * approved its key. What was shown is what is approved: every call names
 * the fingerprint.
 */

import * as v from 'valibot';
import { api } from './client.ts';

const Str = v.optional(v.string(), '');

const Key = {
	fingerprint: Str,
	name: Str,
	model: Str,
	serial: Str,
	system: Str,
	ip: Str,
	requested_at: Str
};

export const DeviceServiceKey = v.object({
	approved: v.optional(
		v.nullable(
			v.object({
				...Key,
				approved_at: Str,
				approved_by: Str,
				/** The service opens terminal and file sessions while nobody is signed in */
				signed_out_shell: v.optional(v.boolean(), false),
				/** It said a moment ago that nobody is */
				nobody_signed_in: v.optional(v.boolean(), false)
			})
		),
		null
	),
	request: v.optional(
		v.nullable(
			v.object({
				...Key,
				changed: v.optional(v.boolean(), false),
				replaces: v.optional(v.boolean(), false),
				refused: v.optional(v.boolean(), false)
			})
		),
		null
	)
});
export type DeviceServiceKey = v.InferOutput<typeof DeviceServiceKey>;

export const WaitingServiceKey = v.object({
	...Key,
	device_id: v.string(),
	/** It took the place of another key that waited */
	changed: v.optional(v.boolean(), false),
	/** Another key of the device is approved */
	replaces: v.optional(v.boolean(), false)
});
export type WaitingServiceKey = v.InferOutput<typeof WaitingServiceKey>;

const Ok = v.looseObject({ success: v.optional(v.boolean()) });

export async function waitingServiceKeys(signal?: AbortSignal): Promise<WaitingServiceKey[]> {
	const out = await api(
		v.looseObject({ keys: v.optional(v.nullable(v.array(WaitingServiceKey)), []) }),
		'/api/onboard/service-keys',
		{ signal }
	);
	return out.keys ?? [];
}

/** Approves the keys that were shown; resolves the devices whose key wasn't approved */
export async function approveServiceKeys(
	keys: readonly { device_id: string; fingerprint: string }[]
): Promise<string[]> {
	const out = await api(
		v.looseObject({
			results: v.optional(v.array(v.object({ device_id: v.string(), error: v.optional(v.string(), '') })), [])
		}),
		'/api/onboard/service-keys/approve',
		{ method: 'POST', body: { keys: keys.map((k) => `${k.device_id}=${k.fingerprint}`) } }
	);
	return out.results.filter((r) => r.error).map((r) => r.device_id);
}

export function decideServiceKey(id: string, verb: 'refuse' | 'withdraw', fingerprint: string) {
	return api(Ok, `/api/onboard/devices/${encodeURIComponent(id)}/service-key/${verb}`, {
		method: 'POST',
		body: { fingerprint }
	});
}
