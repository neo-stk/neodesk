/**
 * Device identity (#1465): whether each device proved its identity with a
 * security chip. The list and the actions need one of the four admin roles.
 *
 * Verified belongs to the chip, not to an administrator: the only hand
 * actions are accepting a device's new chip (after a chip change, carrying
 * the short hash the admin saw), revoking a device, and lifting a revoke.
 * "Check now" asks a device to prove its chip before its next daily proof.
 */

import * as v from 'valibot';
import { api, request } from './client.ts';
import { listIn, Str } from './lists.ts';

const enc = encodeURIComponent;

export const AttestationRecord = v.looseObject({
	device_id: Str,
	hostname: Str,
	fingerprint: Str,
	device_fingerprint: Str,
	status: Str,
	chip_kind: Str,
	chip_hash: Str,
	other_chip_hash: Str,
	known_since: Str,
	other_since: Str,
	no_chip_since: Str,
	last_verified: Str,
	last_check: Str,
	/** Without a proven chip while its organization requires one */
	chip_required: v.optional(v.boolean())
});
export type AttestationRecord = v.InferOutput<typeof AttestationRecord>;

export async function listAttestation(signal?: AbortSignal): Promise<AttestationRecord[]> {
	return api(listIn(AttestationRecord, 'records', 'data'), '/api/panel/attestation', { signal });
}

/**
 * Accept a device's new security chip (carries the short hash the admin
 * saw), revoke a device, or lift a revoke.
 */
export async function setAttestationAction(
	deviceId: string,
	action: 'accept' | 'revoke' | 'lift' | 'clear',
	chipHash?: string
): Promise<void> {
	await request(`/api/panel/attestation/${enc(deviceId)}`, {
		method: 'PUT',
		body: { action, chip_hash: chipHash ?? '' }
	});
}

/** Ask a device to prove its chip again ("Check now"). */
export async function recheckAttestation(deviceId: string): Promise<void> {
	await request(`/api/panel/attestation/${enc(deviceId)}/recheck`, { method: 'POST' });
}
