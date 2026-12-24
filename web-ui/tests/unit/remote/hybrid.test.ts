// @vitest-environment node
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
	refused: { public_keys: { why: string; value: string }[] };
	uses: { use: string; label: string; kem?: string; parts: { value: string }[]; key?: string }[];
} = JSON.parse(
	readFileSync(
		path.resolve(__dirname, '../../../../neodesk-server/crypto/hybrid/testdata/hybrid_vectors.json'),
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

test('every key of the contract', () => {
	const uses = vectors.uses.filter((u) => u.key);
	expect(uses.length).toBeGreaterThan(7);
	for (const u of uses) {
		const secret = vectors.kem.find((k) => k.name === u.kem)?.secret ?? '';
		const parts = u.parts.map((p) => unhex(p.value));
		expect(hex(hybridKey(unhex(secret), u.label, parts)), `${u.use}, ${u.label}`).toBe(u.key);
	}
});

test('each encapsulation has a secret of its own', () => {
	const key = unhex(vectors.kem[0]?.public_key ?? '');
	expect(hex(hybridEncapsulate(key).secret)).not.toBe(hex(hybridEncapsulate(key).secret));
});

test('a key that is none is refused', () => {
	expect(vectors.refused.public_keys.length).toBeGreaterThan(2);
	for (const { why, value } of vectors.refused.public_keys) {
		expect(() => hybridEncapsulate(unhex(value)), why).toThrow();
	}
});
