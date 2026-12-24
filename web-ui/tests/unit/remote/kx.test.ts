// @vitest-environment node
/**
 * Key exchange version 1 in the viewer (src/lib/remote/client/kx.ts and
 * crypto.ts) against the vectors hbb_common and neodesk-server/crypto share:
 * neodesk-server/crypto/testdata/kx_vectors.json.
 */
import { readFileSync } from 'node:fs';
import path from 'node:path';
import nacl from 'tweetnacl';
import { describe, expect, test } from 'vitest';
import { RDCrypto } from '../../../src/lib/remote/client/crypto.ts';
import {
	kx2Initiate,
	KX_VERSION_LATEST,
	kxOffered,
	kxVersionFor,
	splitSessionKeys
} from '../../../src/lib/remote/client/kx.ts';

type Frame = { seq: number; plain: string; sealed: string };
type Split = {
	key: string;
	initiator_pk: string;
	responder_pk: string;
	advertised: number;
	picked: number;
	initiator_key: string;
	responder_key: string;
	initiator_frames: Frame[];
	responder_frames: Frame[];
};
type Vectors = {
	v0: Split;
	v1: Split[];
	handshake: {
		server_sent_pk: string;
		client_ephemeral_sk: string;
		client_ephemeral_pk: string;
		symmetric_key: string;
		client_message: string;
		advertised: number;
		picked: number;
		initiator_key: string;
		responder_key: string;
		client_frames: Frame[];
		server_frames: Frame[];
	};
};

const vectors: Vectors = JSON.parse(
	readFileSync(path.resolve(__dirname, '../../../../neodesk-server/crypto/testdata/kx_vectors.json'), 'utf8')
);

const hex = (b: Uint8Array) => Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
const unhex = (s: string) => Uint8Array.from(s.match(/../g) ?? [], (h) => parseInt(h, 16));

/** An RDCrypto with the vector's keys in place, as createSymmetricKeyMsg leaves them */
function side(send: string, recv: string): RDCrypto {
	const c = new RDCrypto();
	c.sendKey = unhex(send);
	c.recvKey = unhex(recv);
	c.enable();
	return c;
}

describe('shared key exchange vectors', () => {
	test.each(vectors.v1.map((v, i) => [i, v] as const))('v1[%i]: the subkeys match', (_i, v) => {
		const t = {
			initiatorPk: unhex(v.initiator_pk),
			responderPk: unhex(v.responder_pk),
			advertised: v.advertised,
			picked: v.picked
		};
		const initiator = splitSessionKeys(unhex(v.key), true, t);
		const responder = splitSessionKeys(unhex(v.key), false, t);
		expect(hex(initiator.send)).toBe(v.initiator_key);
		expect(hex(initiator.recv)).toBe(v.responder_key);
		expect(hex(responder.send)).toBe(v.responder_key);
		expect(hex(responder.recv)).toBe(v.initiator_key);
	});

	test.each([['v0', vectors.v0] as const, ...vectors.v1.map((v, i) => [`v1[${i}]`, v] as const)])(
		'%s: the same frames come out both ways, and each side reads the other',
		(_name, v) => {
			const initiator = side(v.initiator_key, v.responder_key);
			const responder = side(v.responder_key, v.initiator_key);
			for (const f of v.initiator_frames) {
				const sealed = initiator.encrypt(unhex(f.plain));
				expect(hex(sealed)).toBe(f.sealed);
				expect(hex(responder.decrypt(sealed)!)).toBe(f.plain);
			}
			for (const f of v.responder_frames) {
				const sealed = responder.encrypt(unhex(f.plain));
				expect(hex(sealed)).toBe(f.sealed);
				expect(hex(initiator.decrypt(sealed)!)).toBe(f.plain);
			}
		}
	);

	test('the signal-server handshake: the box to the marked key and the session frames', () => {
		const h = vectors.handshake;
		// tweetnacl, like libsodium and Go, ignores the marker bit in the server's key
		const sealed = nacl.box(
			unhex(h.symmetric_key),
			new Uint8Array(24),
			unhex(h.server_sent_pk),
			unhex(h.client_ephemeral_sk)
		);
		expect(h.client_message).toContain(hex(sealed));
		const keys = splitSessionKeys(unhex(h.symmetric_key), true, {
			initiatorPk: unhex(h.client_ephemeral_pk),
			responderPk: unhex(h.server_sent_pk),
			advertised: h.advertised,
			picked: h.picked
		});
		expect(hex(keys.send)).toBe(h.initiator_key);
		expect(hex(keys.recv)).toBe(h.responder_key);
		const client = side(h.initiator_key, h.responder_key);
		for (const f of h.client_frames) expect(hex(client.encrypt(unhex(f.plain)))).toBe(f.sealed);
		for (const f of h.server_frames) expect(hex(client.decrypt(unhex(f.sealed))!)).toBe(f.plain);
	});
});

describe('one key per direction', () => {
	const pairs = (key: string) =>
		new Set(Array.from({ length: 1000 }, (_, i) => key + hex(new RDCrypto()._counterNonce(i + 1))));

	test('at version 1 no (key, nonce) pair seals a frame both ways', () => {
		for (const v of vectors.v1) {
			const up = pairs(v.initiator_key);
			for (const p of pairs(v.responder_key)) expect(up.has(p)).toBe(false);
		}
	});

	test('at version 0 every pair does, which is what version 1 fixes', () => {
		const up = pairs(vectors.v0.initiator_key);
		for (const p of pairs(vectors.v0.responder_key)) expect(up.has(p)).toBe(true);
	});

	test('the viewer picks version 1 from a device that offers it and seals under its own key', () => {
		const c = new RDCrypto();
		c.generateKeyPair();
		c.generateSymmetricKey();
		const device = nacl.box.keyPair();
		c.setPeerPublicKey(device.publicKey, 1);
		const msg = c.createSymmetricKeyMsg(device.publicKey);
		expect(msg.kxVersion).toBe(1);
		expect(hex(c.sendKey!)).not.toBe(hex(c.recvKey!));
		expect(hex(c.sendKey!)).not.toBe(hex(c.secretKey!));
	});

	test('a device from before versions gets version 0: the exchanged key both ways', () => {
		const c = new RDCrypto();
		c.generateKeyPair();
		c.generateSymmetricKey();
		const device = nacl.box.keyPair();
		c.setPeerPublicKey(device.publicKey);
		const msg = c.createSymmetricKeyMsg(device.publicKey);
		expect(msg.kxVersion).toBe(0);
		expect(hex(c.sendKey!)).toBe(hex(c.secretKey!));
		expect(hex(c.recvKey!)).toBe(hex(c.secretKey!));
	});
});

describe('version negotiation', () => {
	test('the highest version both speak', () => {
		expect(kxVersionFor(0)).toBe(0);
		expect(kxVersionFor(1)).toBe(1);
		expect(kxVersionFor(KX_VERSION_LATEST + 7)).toBe(KX_VERSION_LATEST);
	});

	test('a version nobody knows is refused, not run as another', () => {
		const t = { initiatorPk: new Uint8Array(32), responderPk: new Uint8Array(32), advertised: 2, picked: 2 };
		expect(() => splitSessionKeys(new Uint8Array(32), true, t)).toThrow(/unsupported key exchange version 2/);
	});

	test('a different transcript gives different keys, so a version changed on the way breaks the session', () => {
		const base = {
			initiatorPk: new Uint8Array(32).fill(2),
			responderPk: new Uint8Array(32).fill(3),
			picked: 1
		};
		const a = splitSessionKeys(new Uint8Array(32).fill(1), true, { ...base, advertised: 1 });
		const b = splitSessionKeys(new Uint8Array(32).fill(1), false, { ...base, advertised: 2 });
		expect(hex(a.send)).not.toBe(hex(b.recv));
	});
});

test('version 2 against the contract, and offered by the key and not by a number', () => {
	const v = JSON.parse(
		readFileSync(
			path.resolve(__dirname, '../../../../neodesk-server/crypto/hybrid/testdata/hybrid_vectors.json'),
			'utf8'
		)
	);
	const [device] = v.kem;
	const { signed_payload } = v.messages.session;
	const keys = kx2Initiate(
		unhex(device.public_key),
		unhex(signed_payload),
		unhex(device.encapsulation_random)
	);
	expect(hex(keys.ciphertext)).toBe(v.messages.session.nd_kem_ct);
	for (const frame of v.frames) {
		const nonce = new Uint8Array(24);
		nonce[0] = frame.count;
		const key = frame.side === 'initiator' ? keys.send : keys.recv;
		expect(hex(nacl.secretbox(unhex(frame.plain), nonce, key))).toBe(frame.sealed);
	}
	expect(v.frames.length).toBe(3);

	const none = new Uint8Array(0);
	expect([0, 1, 2, 7].map((n) => kxOffered(n, none))).toEqual([0, 1, 1, 1]);
	expect(kxOffered(1, unhex(device.public_key))).toBe(2);
	expect(() => kxOffered(1, new Uint8Array(32))).toThrow();
});
