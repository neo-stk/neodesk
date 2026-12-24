// @vitest-environment node
/**
 * The caller secret (UNATTENDED-CONTRACT.md): signal hands the web viewer
 * a one-time secret in the RelayResponse of its relay session
 * (nd_caller_secret = 1001), and the viewer puts it into its LoginRequest
 * (nd_caller_secret = 1001), so the device can show the server that the
 * connection is the session's real caller. Without a secret the login
 * carries none and its bytes stay as they were.
 */
import { describe, expect, test } from 'vitest';
import { RDProtocol } from '../../../src/lib/remote/client/protocol.ts';

/** Field 1001 with wire type 2 (length-delimited) as a varint tag */
const TAG_1001 = [0xca, 0x3e];

function hasTag(bytes: Uint8Array, value: string): boolean {
	const v = new TextEncoder().encode(value);
	for (let i = 0; i + 2 + 1 + v.length <= bytes.length; i++) {
		if (bytes[i] === TAG_1001[0] && bytes[i + 1] === TAG_1001[1] && bytes[i + 2] === v.length) {
			if (v.every((b, k) => bytes[i + 3 + k] === b)) return true;
		}
	}
	return false;
}

describe('the caller secret', () => {
	test('a RelayResponse from signal hands the secret over', () => {
		const p = new RDProtocol();
		const raw = p.serializeRendezvous({
			relayResponse: { uuid: 'u-1', relayServer: 'relay:21117', ndCallerSecret: 's3cret' }
		});
		expect(hasTag(raw, 's3cret')).toBe(true);
		expect(p.decodeRendezvous(raw).relayResponse?.ndCallerSecret).toBe('s3cret');
	});

	test('the login carries it as field 1001, and nothing without one', () => {
		const p = new RDProtocol();
		const hash = new Uint8Array([1, 2, 3]);
		const opts = { username: '900100012', myId: 'web-client', sessionId: 7 };
		const withSecret = p.serializeMessage(p.buildLoginRequest(hash, { ...opts, callerSecret: 's3cret' }));
		const without = p.serializeMessage(p.buildLoginRequest(hash, opts));
		expect(hasTag(withSecret, 's3cret')).toBe(true);
		expect(Array.from(without).some((b, i) => b === TAG_1001[0] && without[i + 1] === TAG_1001[1])).toBe(
			false
		);
	});
});
