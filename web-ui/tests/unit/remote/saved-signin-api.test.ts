import { afterEach, expect, test, vi } from 'vitest';
import { useSealedSignin, useSignin } from '../../../src/lib/api/savedSignin.ts';

afterEach(() => vi.unstubAllGlobals());

/** Answers every request with data and keeps the bodies sent */
function server(data: Record<string, unknown>): unknown[] {
	const sent: unknown[] = [];
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		if (init?.method === 'POST') sent.push(JSON.parse(String(init.body)));
		return {
			ok: true,
			status: 200,
			redirected: false,
			url: new URL(input, location.origin).href,
			headers: new Headers({ 'content-type': 'application/json' }),
			json: async () => data,
			text: async () => JSON.stringify(data)
		} as unknown as Response;
	});
	return sent;
}

test('the viewer names the packet formats it can hand on, and takes the one the server says', async () => {
	const packet = { path: 'sealed', sealed: btoa('x'.repeat(1300)), nonce: 'n', not_after: 5 };
	const sent = server({ ...packet, packet_format: 2 });
	expect(await useSealedSignin('123456789', 's-1')).toMatchObject({ format: 2, nonce: 'n' });
	expect(sent).toEqual([{ session: 's-1', mode: 'sealed', packet_formats: [1, 2] }]);
	// A server before format 2 names none
	server(packet);
	expect((await useSealedSignin('123456789', 's-1')).format).toBe(1);
});

test('the readable details have no format', async () => {
	const sent = server({ path: 'typed', username: 'a', password: 'b', form: 'password' });
	await useSignin('123456789', 's-1');
	expect(sent).toEqual([{ session: 's-1', mode: 'typed' }]);
});
