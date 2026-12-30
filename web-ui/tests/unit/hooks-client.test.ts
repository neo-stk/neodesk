import { beforeEach, describe, expect, test, vi } from 'vitest';
import type { HandleClientError } from '@sveltejs/kit/hooks';
import { LEAVING, NOT_FETCHED } from '#lib/public/page-retry.ts';

let handleError: HandleClientError;
let logged: unknown[][];

beforeEach(async () => {
	// A fresh module each time: whether the page is being left is its own
	vi.resetModules();
	({ handleError } = await import('../../src/hooks.client.ts'));
	logged = [];
	vi.spyOn(console, 'error').mockImplementation((...args) => {
		logged.push(args);
	});
});

const event = { params: {}, route: { id: '/(console)/users' }, url: new URL('http://localhost/users') };
const unknown = (error: unknown) =>
	handleError({ kind: 'unknown', error, event } as Parameters<HandleClientError>[0]);

const notLoaded = [
	new TypeError(
		'error loading dynamically imported module: http://localhost/_ui/immutable/nodes/50.mRu3I1nA.js'
	),
	new TypeError(
		'Failed to fetch dynamically imported module: http://localhost/_ui/immutable/chunks/DFyL9aUm.js'
	),
	new Error('Unable to preload CSS for http://localhost/_ui/immutable/assets/50.Bi9Zg_57.css')
];

/** The browser starts to leave; with keep, a listener keeps the page, as SvelteKit's does for a cancelled navigation */
function leave(keep = false) {
	const cancel = (e: Event) => e.preventDefault();
	if (keep) addEventListener('beforeunload', cancel);
	dispatchEvent(new Event('beforeunload', { cancelable: true }));
	removeEventListener('beforeunload', cancel);
}

describe('the client error hook', () => {
	test("logs what goes wrong on a page that stays, with the page's address", async () => {
		for (const error of [...notLoaded, new Error('boom')]) await unknown(error);
		expect(logged).toEqual([...notLoaded, new Error('boom')].map((e) => ['/users:', e]));
	});

	test('tells the error page of code that did not arrive, and of nothing else', async () => {
		for (const error of notLoaded) expect(await unknown(error)).toEqual({ message: NOT_FETCHED });
		expect(await unknown(new Error('boom'))).toBeUndefined();
		leave();
		for (const error of notLoaded) expect(await unknown(error)).toEqual({ message: LEAVING });
	});

	test('says nothing of code that did not arrive because the browser leaves the page', async () => {
		leave();
		for (const error of notLoaded) await unknown(error);
		expect(logged).toEqual([]);
	});

	test('still logs other errors while the page is left', async () => {
		leave();
		const boom = new Error('boom');
		await unknown(boom);
		expect(logged).toEqual([['/users:', boom]]);
	});

	test('logs again once the page stays after all', async () => {
		leave(true);
		await new Promise((r) => setTimeout(r));
		await unknown(notLoaded[0]);
		leave();
		dispatchEvent(new Event('pageshow'));
		await unknown(notLoaded[1]);
		expect(logged).toEqual([
			['/users:', notLoaded[0]],
			['/users:', notLoaded[1]]
		]);
	});

	test('leaves app and framework errors to SvelteKit, as before', async () => {
		await handleError({
			kind: 'app',
			error: { message: 'Not found' },
			event
		} as Parameters<HandleClientError>[0]);
		expect(logged).toEqual([]);
	});
});
