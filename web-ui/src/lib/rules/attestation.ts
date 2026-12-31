/**
 * Device identity without a DOM: each record's status group, tone and
 * label, the order of the list (problems first, then devices waiting, then
 * verified ones) and the counts for the share bar. Red is for a device
 * that may be an impostor or was cut off (two computers, a failed proof,
 * revoked); what has an everyday cause, such as a new mainboard, is amber.
 */

import type { AttestationRecord } from '#lib/api/attestation.ts';
import type { Tone } from '#lib/util/display.ts';

export type AttGroup = 'verified' | 'pending' | 'failed' | 'none';

export interface AttStatus {
	group: AttGroup;
	tone: Tone;
	/** Key under attestation.* */
	labelKey: string;
}

const norm = (raw: string) => (raw || 'pending').toLowerCase().replace(/-/g, '_');

export function attStatus(raw: string, chipRequired = false, needsHttps = false): AttStatus {
	const s = norm(raw);
	if (needsHttps)
		return {
			group: 'pending',
			tone: chipRequired ? 'warning' : 'neutral',
			labelKey: 'attestation.needs_https'
		};
	if (s === 'verified' || s === 'trusted')
		return { group: 'verified', tone: 'good', labelKey: 'attestation.verified' };
	if (s === 'two_computers')
		return { group: 'failed', tone: 'danger', labelKey: 'attestation.status_two_computers' };
	if (s === 'reported_no_chip')
		return { group: 'failed', tone: 'warning', labelKey: 'attestation.status_reported_no_chip' };
	if (s === 'stale') return { group: 'failed', tone: 'warning', labelKey: 'attestation.status_stale' };
	if (s === 'chip_changed')
		return { group: 'failed', tone: 'warning', labelKey: 'attestation.status_chip_changed' };
	if (s === 'mismatch') return { group: 'failed', tone: 'warning', labelKey: 'attestation.status_mismatch' };
	if (s === 'revoked') return { group: 'failed', tone: 'danger', labelKey: 'attestation.status_revoked' };
	if (s === 'failed') return { group: 'failed', tone: 'danger', labelKey: 'attestation.failed' };
	if ((s === 'none' || s === 'no_chip') && chipRequired)
		return { group: 'none', tone: 'warning', labelKey: 'attestation.status_chip_required' };
	if (s === 'none' || s === 'no_chip')
		return { group: 'none', tone: 'neutral', labelKey: 'attestation.status_no_chip' };
	return { group: 'pending', tone: 'waiting', labelKey: 'attestation.pending' };
}

/**
 * "Accept the new chip" is offered while a chip changed; nobody can hand a
 * device verified. It carries the new chip's short hash. While two computers
 * answer, the administrator chooses between them instead (twoChips).
 */
export const canAccept = (r: AttestationRecord) => !!r.device_id && norm(r.status) === 'chip_changed';

/** One of the two chips that answer as a device */
export interface ReportedChip {
	hash: string;
	firstSeen: string;
	lastAnswered: string;
	lastAddress: string;
	seenFirst: boolean;
}

/** The two chips of a device two computers answer as, the one seen first in front; null for any other */
export function twoChips(r: AttestationRecord): [ReportedChip, ReportedChip] | null {
	if (!r.device_id || norm(r.status) !== 'two_computers' || !r.chip_hash || !r.other_chip_hash) return null;
	const known: ReportedChip = {
		hash: r.chip_hash,
		firstSeen: r.known_since,
		lastAnswered: r.chip_answered,
		lastAddress: r.chip_address,
		seenFirst: r.first_chip_hash === r.chip_hash
	};
	const other: ReportedChip = {
		hash: r.other_chip_hash,
		firstSeen: r.other_since,
		lastAnswered: r.other_answered,
		lastAddress: r.other_address,
		seenFirst: r.first_chip_hash === r.other_chip_hash
	};
	return other.seenFirst ? [other, known] : [known, other];
}

/** The chip the accept action names: the new (other) chip the device reports. */
export const acceptChipHash = (r: AttestationRecord) => r.other_chip_hash || '';

/** A revoked device can have its revoke lifted. */
export const canLift = (r: AttestationRecord) => !!r.device_id && norm(r.status) === 'revoked';

/** A "reported without its security chip" finding can be cleared once confirmed. */
export const canClear = (r: AttestationRecord) => !!r.device_id && norm(r.status) === 'reported_no_chip';

/** "Check now" needs a chip to prove; a no-chip device has none. */
export const canRecheck = (r: AttestationRecord) =>
	!!r.device_id && !r.needs_https && attStatus(r.status).group !== 'none' && norm(r.status) !== 'revoked';

const ORDER: Record<AttGroup, number> = { failed: 0, pending: 1, none: 2, verified: 3 };

/** Problems first, then devices still waiting, then verified ones (stable within a group) */
export function sortRecords(list: readonly AttestationRecord[]): AttestationRecord[] {
	return list
		.map((r, i) => ({ r, i }))
		.sort((a, b) => ORDER[attStatus(a.r.status).group] - ORDER[attStatus(b.r.status).group] || a.i - b.i)
		.map((x) => x.r);
}

export type AttPart = 'danger' | 'warning' | 'pending' | 'none' | 'verified';

/** The parts of the share bar: a red or amber row counts by its colour, the others by their group */
export function countParts(list: readonly AttestationRecord[]): Record<AttPart, number> {
	const n = { danger: 0, warning: 0, pending: 0, none: 0, verified: 0 };
	for (const r of list) {
		const { group, tone } = attStatus(r.status, r.chip_required, r.needs_https);
		if (tone === 'danger' || tone === 'warning') n[tone]++;
		else if (group !== 'failed') n[group]++;
	}
	return n;
}

/** What the list shows in the chip column: the bound chip's short hash. */
export const fingerprintOf = (r: AttestationRecord) => r.chip_hash || r.fingerprint || r.device_fingerprint;
export const canRevoke = (r: AttestationRecord) => !!r.device_id && norm(r.status) !== 'revoked';
