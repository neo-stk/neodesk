/**
 * Key exchange versions of the session stream, as RustDesk's hbb_common
 * numbers them (tcp.rs KX_VERSION_LATEST) and neodesk-server/crypto/kx.go
 * runs them.
 *
 * Version 0 is the original scheme and what an absent field means: one
 * secretbox key for both directions, each side counting its nonces from 1, so
 * the n-th frame each way is sealed under the same key and nonce. Version 1
 * splits the exchanged key into one key per direction, bound to the handshake
 * transcript, and keeps the nonce layout.
 *
 * The device offers its newest version in IdPk.kx_version, inside its signed
 * identity; the viewer, as controller, picks the highest both speak and says
 * so in PublicKey.kx_version.
 *
 * Version 2 is NeoDesk's hybrid exchange (docs/hybrid-encryption.md): the
 * device signs a key made for the connection (IdPk.nd_kem_pk), and the viewer
 * answers with the ciphertext (PublicKey.nd_kem_ct) and nothing else. It never
 * travels as a number, which RustDesk may give to something else; the number 2
 * stands for it in the server's minimum.
 */

import { blake2b } from '@noble/hashes/blake2.js';
import { HYBRID_PUBLIC_KEY_SIZE, hybridEncapsulate, hybridKey } from './hybrid.ts';

export const KX_VERSION_LATEST = 1;

/** The version to run against a device that advertised `advertised`: the highest both speak */
export function kxVersionFor(advertised: number): number {
	return Math.min(advertised >>> 0, KX_VERSION_LATEST);
}

/** The number of the hybrid exchange in the server's minimum */
export const KX_VERSION_HYBRID = 2;

/**
 * The version a device offers with what it signed: its version number and its
 * hybrid key. Throws on a hybrid key of another length, which ends the
 * connection.
 */
export function kxOffered(kxVersion: number, kemPk: Uint8Array): number {
	if (kemPk.length === 0) return kxVersionFor(kxVersion);
	if (kemPk.length === HYBRID_PUBLIC_KEY_SIZE) return KX_VERSION_HYBRID;
	throw new Error(`the device's hybrid key has ${kemPk.length} bytes`);
}

/**
 * The viewer's side of version 2: the nd_kem_ct to send for the key the device
 * signed, and the session's keys. `signedBytes` is what the device's signature
 * covers, as it was received.
 */
export function kx2Initiate(
	kemPk: Uint8Array,
	signedBytes: Uint8Array,
	random?: Uint8Array
): KxSessionKeys & { ciphertext: Uint8Array } {
	const { ciphertext, secret } = hybridEncapsulate(kemPk, random);
	const parts = [signedBytes, ciphertext, le32(KX_VERSION_HYBRID)];
	return {
		ciphertext,
		send: hybridKey(secret, 'neodesk kx2 initiator', parts),
		recv: hybridKey(secret, 'neodesk kx2 responder', parts)
	};
}

/**
 * Why a device that offers `offered` is refused under the server's minimum
 * key exchange version (Settings, Joining, Oldest key exchange), or '' when
 * it is not. The viewer checks it after the device proved its identity and
 * before it sends anything sealed.
 */
export function kxBelowMinimum(offered: number, minimum: number): string {
	const have = offered >>> 0;
	const min = minimum >>> 0;
	if (have >= min) return '';
	const needs =
		min >= KX_VERSION_HYBRID ? ", which needs a current NeoDesk app. RustDesk can't be used with it" : '';
	return `The device offers key exchange version ${have}; this server accepts version ${min} and newer${needs}`;
}

/** Starts the error of an exchange that broke on the device's key */
export const KX_FAILED = 'Handshake failed: the key exchange with the device did not work: ';

/** What both sides saw during the key exchange, each from its own side of the wire */
export interface KxTranscript {
	/** The ephemeral public key of the side that sent the sealed key (the viewer) */
	initiatorPk: Uint8Array;
	/** The ephemeral public key the sealed key was sealed to (the device's, from its SignedId) */
	responderPk: Uint8Array;
	/** The version the device advertised */
	advertised: number;
	/** The version the viewer picked */
	picked: number;
}

/** A side's sending and receiving key */
export interface KxSessionKeys {
	send: Uint8Array;
	recv: Uint8Array;
}

const SPLIT_CONTEXT = new TextEncoder().encode('rdkx-spl');
const SPLIT_INITIATOR = 1;
const SPLIT_RESPONDER = 2;

function le32(n: number): Uint8Array {
	const b = new Uint8Array(4);
	new DataView(b.buffer).setUint32(0, n >>> 0, true);
	return b;
}

/**
 * keyed BLAKE2b-256 over "rdkx-spl" || direction || advertised LE32 ||
 * picked LE32 || initiator pk || responder pk, keyed with the exchanged key:
 * hbb_common's Encrypt::derive_subkey byte for byte.
 */
function deriveSubkey(key: Uint8Array, direction: number, t: KxTranscript): Uint8Array {
	if (t.initiatorPk.length !== 32 || t.responderPk.length !== 32) {
		throw new Error('key exchange transcript has a public key of the wrong length');
	}
	const parts = [
		SPLIT_CONTEXT,
		Uint8Array.of(direction),
		le32(t.advertised),
		le32(t.picked),
		t.initiatorPk,
		t.responderPk
	];
	const data = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
	let at = 0;
	for (const p of parts) {
		data.set(p, at);
		at += p.length;
	}
	return blake2b(data, { key, dkLen: 32 });
}

/**
 * One side's sending and receiving key under the picked version: the
 * exchanged key both ways at 0, one derived key per direction at 1. Any other
 * version is refused rather than run as one of these.
 */
export function splitSessionKeys(key: Uint8Array, isInitiator: boolean, t: KxTranscript): KxSessionKeys {
	switch (t.picked) {
		case 0:
			return { send: key, recv: key };
		case 1: {
			const initiator = deriveSubkey(key, SPLIT_INITIATOR, t);
			const responder = deriveSubkey(key, SPLIT_RESPONDER, t);
			return isInitiator ? { send: initiator, recv: responder } : { send: responder, recv: initiator };
		}
		default:
			throw new Error(`unsupported key exchange version ${t.picked}`);
	}
}
