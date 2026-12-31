/** Asking which picked channels exist: in parts the server and an address take */
import { afterEach, expect, test, vi } from 'vitest';
import { channelsOutside } from '../../../src/lib/api/channels.ts';

afterEach(() => vi.unstubAllGlobals());

test('many ids are asked for in parts, and every part counts', async () => {
	const asked: string[][] = [];
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: RequestInfo | URL) => {
			const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
			const ids = (url.searchParams.get('picked') ?? '').split(',');
			asked.push(ids);
			return new Response(
				JSON.stringify({
					success: true,
					data: { channels: [], outside: ids.filter((id) => id.endsWith('7')) }
				}),
				{ headers: { 'Content-Type': 'application/json' } }
			);
		})
	);
	const ids = Array.from({ length: 250 }, (_, i) => `c${i}`);
	expect(await channelsOutside(ids)).toEqual(ids.filter((id) => id.endsWith('7')));
	expect(asked.flat()).toEqual(ids);
	expect(Math.max(...asked.map((a) => a.length))).toBeLessThanOrEqual(200);
});
