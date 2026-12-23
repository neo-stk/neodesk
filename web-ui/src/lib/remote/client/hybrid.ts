/**
 * The viewer's side of the quantum-safe key exchange: ML-KEM-768 (FIPS 203)
 * together with X25519, combined as in X-Wing
 * (draft-connolly-cfrg-xwing-kem). The shared secret stays unknown to an
 * attacker who can break one of the two.
 *
 * docs/hybrid-encryption.md is the contract. neodesk-server/crypto/hybrid does
 * the same in Go and hbb_common in Rust; the three share the vectors in
 * neodesk-server/crypto/hybrid/testdata. The viewer only ever sends to a
 * device's key, so there is no private key here.
 */
import { blake2b } from '@noble/hashes/blake2.js';
import { sha3_256 } from '@noble/hashes/sha3.js';
import { ml_kem768 } from '@noble/post-quantum/ml-kem.js';
import nacl from 'tweetnacl';

const KEM_KEY_SIZE = 1184;
const X25519_SIZE = 32;

/** Bytes of a public key: ML-KEM-768, then X25519 */
export const HYBRID_PUBLIC_KEY_SIZE = KEM_KEY_SIZE + X25519_SIZE;
/** Bytes of a ciphertext: ML-KEM-768, then X25519 */
export const HYBRID_CIPHERTEXT_SIZE = 1088 + X25519_SIZE;

/** X-Wing's label, a picture of the plane: \./ over /^\ */
const XWING_LABEL = Uint8Array.of(0x5c, 0x2e, 0x2f, 0x2f, 0x5e, 0x5c);

export interface HybridEncapsulation {
	/** What carries the secret to the owner of the public key */
	ciphertext: Uint8Array;
	/** The shared secret; hybridKey makes a key for a use from it */
	secret: Uint8Array;
}

/**
 * A new secret and its ciphertext for `publicKey`. Throws on a key of the
 * wrong size and on one that is no ML-KEM key. `random` (32 bytes for ML-KEM,
 * then the X25519 key) is for the test vectors only.
 */
export function hybridEncapsulate(
	publicKey: Uint8Array,
	random: Uint8Array = nacl.randomBytes(32 + X25519_SIZE)
): HybridEncapsulation {
	if (publicKey.length !== HYBRID_PUBLIC_KEY_SIZE) {
		throw new Error(`the hybrid key has ${publicKey.length} bytes, want ${HYBRID_PUBLIC_KEY_SIZE}`);
	}
	const kem = ml_kem768.encapsulate(publicKey.slice(0, KEM_KEY_SIZE), random.slice(0, 32));
	const theirs = publicKey.slice(KEM_KEY_SIZE);
	const ephemeral = random.slice(32);
	const sent = nacl.scalarMult.base(ephemeral);
	const agreed = nacl.scalarMult(ephemeral, theirs);
	if (agreed.every((b) => b === 0)) throw new Error('the hybrid key is none');
	const secret = sha3_256(concat([kem.sharedSecret, agreed, sent, theirs, XWING_LABEL]));
	return { ciphertext: concat([kem.cipherText, sent]), secret };
}

/**
 * The key for one use of the secret: BLAKE2b-256 keyed with it over the label
 * and the parts, each with its length in front as 32 bits little-endian.
 */
export function hybridKey(secret: Uint8Array, label: string, parts: Uint8Array[]): Uint8Array {
	const framed = [new TextEncoder().encode(label), ...parts].flatMap((part) => {
		const length = new Uint8Array(4);
		new DataView(length.buffer).setUint32(0, part.length, true);
		return [length, part];
	});
	return blake2b(concat(framed), { key: secret, dkLen: 32 });
}

function concat(parts: Uint8Array[]): Uint8Array {
	const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
	let at = 0;
	for (const p of parts) {
		out.set(p, at);
		at += p.length;
	}
	return out;
}
