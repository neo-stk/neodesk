/**
 * The player of terminal recordings (src/lib/recordings/CastPlayer.svelte):
 * a change of size waits for the output before it, and a jump back starts
 * from the recorded size.
 */
import { afterEach, expect, test, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';

const drawn = vi.hoisted(() => [] as string[]);

// xterm takes a size at once and output later
vi.mock('@xterm/xterm', () => ({
	Terminal: class {
		open() {}
		dispose() {}
		reset() {
			drawn.push('reset');
		}
		resize(cols: number, rows: number) {
			drawn.push(`${cols}x${rows}`);
		}
		write(out: string, done?: () => void) {
			setTimeout(() => {
				drawn.push(out);
				done?.();
			}, 5);
		}
	}
}));

const CastPlayer = (await import('../../../src/lib/recordings/CastPlayer.svelte')).default;

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

test('output is drawn at the size it was recorded at, also after a jump back', async () => {
	const lines = [{ version: 2, width: 80, height: 24 }, [1, 'o', 'a'], [2, 'r', '120x40'], [3, 'o', 'b']];
	vi.stubGlobal('fetch', async () => new Response(lines.map((l) => JSON.stringify(l)).join('\n')));
	render(CastPlayer, { src: '/x', label: 'x' });
	const seek = screen.getByRole('slider');
	await vi.waitFor(() => expect(seek).toBeEnabled());
	await vi.waitFor(() => expect(drawn).toEqual(['reset', '80x24']));
	drawn.length = 0;
	await fireEvent.input(seek, { target: { value: '3' } });
	await vi.waitFor(() => expect(drawn).toEqual(['reset', '80x24', 'a', '120x40', 'b']));
	drawn.length = 0;
	await fireEvent.input(seek, { target: { value: '1' } });
	await vi.waitFor(() => expect(drawn).toEqual(['reset', '80x24', 'a']));
});
