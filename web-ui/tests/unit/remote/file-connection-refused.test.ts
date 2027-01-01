/**
 * A file or terminal connection the server doesn't let through says why, at
 * once: by the server's answer, or by the socket it closes without one
 * (lib/remote/client/file-connection.ts).
 */
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { RDFileConnection } from '#lib/remote/client/file-connection.ts';
import type { RDProtocol } from '#lib/remote/client/protocol.ts';
import { reasonOf } from '#lib/remote/failures.ts';

beforeEach(() => {
	setStrings('en', 'ltr', {});
	vi.useFakeTimers();
});
afterEach(() => vi.useRealTimers());

function waiting(answer: object = {}) {
	const proto = {
		createStreamDecoder: () => ({ feed: () => [new Uint8Array()] }),
		decodeRendezvous: () => answer
	} as unknown as RDProtocol;
	const conn = new RDFileConnection({ deviceId: '245884134', proto });
	conn._rendezvousDecoder = proto.createStreamDecoder();
	return conn;
}

const FILES = 'Your account opens the files of this computer only as its shell account';

test('a refusal in the answer to the request', async () => {
	const conn = waiting({ punchHoleResponse: { otherFailure: FILES } });
	const answer = conn._waitForRendezvousResponse();
	conn.conn._emit('rendezvous:message', new ArrayBuffer(1));
	const { reason } = await answer;
	expect(reason).toBe('files_not_allowed');
	expect(conn._failure(reason).message).toMatch(
		/^You can't open the files of 245884134\. Your role opens files only/
	);
});

test('a refusal of the relay', async () => {
	const conn = waiting({ relayResponse: { refuseReason: FILES } });
	const answer = conn._waitForSignalRelayResponse();
	conn.conn._emit('rendezvous:message', new ArrayBuffer(1));
	expect((await answer).reason).toBe('files_not_allowed');
});

test('a socket that closes without an answer ends the wait', async () => {
	for (const wait of ['_waitForRendezvousResponse', '_waitForSignalRelayResponse'] as const) {
		const conn = waiting();
		const failed = conn[wait]().catch((err: unknown) => reasonOf(err));
		conn.conn._emit('rendezvous:close');
		expect(await failed).toBe('relay_refused');
	}
});
