import { describe, expect, it } from 'vitest';
import { mayRetry, notFetched } from '#lib/public/page-retry.ts';

const store = () => {
	const kept = new Map<string, string>();
	return {
		getItem: (k: string) => kept.get(k) ?? null,
		setItem: (k: string, v: string) => void kept.set(k, v)
	};
};

describe('a page whose files did not arrive', () => {
	it('is told from an error of the page itself, in every browser', () => {
		for (const message of [
			'Failed to fetch dynamically imported module: https://desk.example/_ui/immutable/nodes/9.js',
			'error loading dynamically imported module: https://desk.example/_ui/immutable/nodes/9.js',
			'Importing a module script failed.',
			'Unable to preload CSS for /_ui/immutable/assets/9.css'
		])
			expect(notFetched(new TypeError(message)), message).toBe(true);
		expect(notFetched(new TypeError("Cannot read properties of undefined (reading 'x')"))).toBe(false);
	});

	it('loads again once, and again only for another address or later', () => {
		const s = store();
		expect(mayRetry('/devices', 1_000_000, s)).toBe(true);
		expect(mayRetry('/devices', 1_005_000, s)).toBe(false);
		expect(mayRetry('/users', 1_006_000, s)).toBe(true);
		expect(mayRetry('/users', 1_040_000, s)).toBe(true);
	});

	it('does not load again without storage, which would never end', () => {
		const none = {
			getItem: () => {
				throw new Error('denied');
			},
			setItem: () => {}
		};
		expect(mayRetry('/devices', 1, none)).toBe(false);
	});
});
