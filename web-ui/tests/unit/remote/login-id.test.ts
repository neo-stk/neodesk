/**
 * The logins of the browser's file and terminal connections.
 *
 * A browser connection logs in with one caller ID. The device latches the
 * first login's ID and kind and refuses a second one that differs, and a
 * login without a password goes out twice (after the signed ID and again
 * when the device sends its Hash): with a new ID each time the device
 * answered "Connection not allowed" to every vouched terminal.
 */
import { afterEach, describe, expect, test, vi } from 'vitest';
import { RDFileConnection } from '../../../src/lib/remote/client/file-connection.ts';
import type { RDProtocol } from '../../../src/lib/remote/client/protocol.ts';
import { RDTerminalConnection } from '../../../src/lib/remote/terminal/terminal-connection.ts';

type Login = { myId: string };

function fakeProto(logins: Login[]): RDProtocol {
	const keep = (_hash: Uint8Array, o: Login) => {
		logins.push(o);
		return {};
	};
	return { buildTerminalLoginRequest: keep, buildFileTransferLoginRequest: keep } as unknown as RDProtocol;
}

const CONNECTIONS = [
	['terminal', (proto: RDProtocol) => new RDTerminalConnection({ deviceId: '245884134', proto })],
	['file', (proto: RDProtocol) => new RDFileConnection({ deviceId: '245884134', proto })]
] as const;

afterEach(() => vi.useRealTimers());

describe('the caller ID of a browser connection', () => {
	test.each(CONNECTIONS)('stays the same in every login of one %s connection', (_kind, make) => {
		vi.useFakeTimers();
		vi.setSystemTime(new Date('2026-11-29T09:30:00Z'));
		const logins: Login[] = [];
		const conn = make(fakeProto(logins));
		conn._loginRequest(new Uint8Array());
		vi.setSystemTime(new Date('2026-11-29T09:30:01Z'));
		conn._loginRequest(new Uint8Array());
		expect(logins).toHaveLength(2);
		expect(logins[1]!.myId).toBe(logins[0]!.myId);

		// Another connection is another caller
		vi.setSystemTime(new Date('2026-11-29T09:31:00Z'));
		const other: Login[] = [];
		make(fakeProto(other))._loginRequest(new Uint8Array());
		expect(other[0]!.myId).not.toBe(logins[0]!.myId);
	});
});

describe('a login without a password', () => {
	test.each(CONNECTIONS)(
		'sends no password bytes on a %s connection, and a typed one as its hash',
		async (_kind, make) => {
			const hashes: Uint8Array[] = [];
			const proto = {
				buildTerminalLoginRequest: (hash: Uint8Array) => (hashes.push(hash), {}),
				buildFileTransferLoginRequest: (hash: Uint8Array) => (hashes.push(hash), {})
			} as unknown as RDProtocol;
			const conn = make(proto);
			conn._keyExchangeDone = true;
			conn._sendPeerMessageRaw = () => {};
			conn._loginSalt = 'salt';
			conn._loginChallenge = 'challenge';
			// The device asks the server to vouch for an empty login; the hash of '' is a wrong password to it
			await conn._authenticate('');
			expect(hashes[0]).toEqual(new Uint8Array(0));
			await conn._authenticate('secret');
			expect(hashes[1]).toHaveLength(32);
		}
	);
});

describe('an idle connection', () => {
	test.each(CONNECTIONS)("answers the device's TestDelay on a %s connection, as it came", (_kind, make) => {
		const conn = make({} as RDProtocol);
		const sent: unknown[] = [];
		conn._sendPeerMessageRaw = (m) => void sent.push(m);
		conn._dispatchMessage({
			testDelay: { time: 1234, fromClient: false, lastDelay: 7, targetBitrate: 9 }
		} as never);
		expect(sent).toEqual([{ testDelay: { time: 1234, fromClient: false, lastDelay: 7, targetBitrate: 9 } }]);
		// Its own ping coming back is not answered again
		conn._dispatchMessage({ testDelay: { time: 1, fromClient: true } } as never);
		expect(sent).toHaveLength(1);
	});
});
