// @vitest-environment node
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mediaProblem } from '#lib/api/recordings.ts';

// The player asks the server why a recording doesn't play: a refusal of
// the media address (pieces gone, another server's key) gives its reason
// at once (#666).
describe('mediaProblem', () => {
	afterEach(() => vi.unstubAllGlobals());

	it('answers the reason of a refusal', async () => {
		const fetch = vi.fn(
			async () =>
				new Response(
					JSON.stringify({
						success: false,
						error: "This recording can't be opened on this server.",
						code: 'recording_unreadable'
					}),
					{
						status: 409,
						headers: { 'Content-Type': 'application/json' }
					}
				)
		);
		vi.stubGlobal('fetch', fetch);
		expect(await mediaProblem('r 1')).toBe("This recording can't be opened on this server.");
		expect(fetch).toHaveBeenCalledWith(
			'/api/recordings/r%201/media',
			expect.objectContaining({ headers: { Range: 'bytes=0-0' } })
		);
	});

	it('answers nothing for a file that plays or a refusal without a reason', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => new Response('x', { status: 206 }))
		);
		expect(await mediaProblem('r1')).toBe('');
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => new Response('<html>', { status: 502 }))
		);
		expect(await mediaProblem('r1')).toBe('');
	});
});
