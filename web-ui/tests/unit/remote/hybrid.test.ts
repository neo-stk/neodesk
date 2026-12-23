/**
 * The quantum-safe key exchange of the viewer (src/lib/remote/client/hybrid.ts)
 * against the vectors it shares with neodesk-server/crypto/hybrid and
 * hbb_common.
 */
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { expect, test } from 'vitest';
import { hybridEncapsulate, hybridKey } from '../../../src/lib/remote/client/hybrid.ts';

const vectors: {
	kem: {
		name: string;
		public_key: string;
		encapsulation_random: string;
		ciphertext: string;
		secret: string;
	}[];
	keys: { secret: string; label: string; parts: string[]; key: string }[];
} = JSON.parse(
	readFileSync(
		path.resolve(__dirname, '../../../../neodesk-server/crypto/hybrid/testdata/hybrid_kem.json'),
		'utf8'
	)
);

const hex = (b: Uint8Array) => Buffer.from(b).toString('hex');
const unhex = (s: string) => Uint8Array.from(Buffer.from(s, 'hex'));

test('X-Wing vectors', () => {
	expect(vectors.kem.length).toBeGreaterThan(2);
	for (const v of vectors.kem) {
		const { ciphertext, secret } = hybridEncapsulate(unhex(v.public_key), unhex(v.encapsulation_random));
		expect(hex(ciphertext), v.name).toBe(v.ciphertext);
		expect(hex(secret), v.name).toBe(v.secret);
	}
});

test('key vectors', () => {
	expect(vectors.keys.length).toBeGreaterThan(2);
	for (const v of vectors.keys) {
		expect(hex(hybridKey(unhex(v.secret), v.label, v.parts.map(unhex)))).toBe(v.key);
	}
});

test('each encapsulation has a secret of its own', () => {
	const key = unhex(vectors.kem[0]?.public_key ?? '');
	expect(hex(hybridEncapsulate(key).secret)).not.toBe(hex(hybridEncapsulate(key).secret));
});

test('a key that is none is refused', () => {
	const key = unhex(vectors.kem[0]?.public_key ?? '');
	expect(() => hybridEncapsulate(key.slice(1))).toThrow();
	// 0xfff is above the modulus, so these bytes encode no ML-KEM key
	expect(() => hybridEncapsulate(key.fill(0xff, 0, 1184))).toThrow();
});
