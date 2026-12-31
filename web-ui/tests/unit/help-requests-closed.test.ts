/**
 * Accept on a help request that someone resolved after the page loaded
 * answers 409. The page says the request was closed in the meantime,
 * loads the list again and shows the row as resolved, instead of the
 * generic "Could not accept" (#395).
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { stubMatchMedia } from './match-media.ts';

const pageUrl = vi.hoisted(() => ({ url: new URL('http://localhost/app/help-requests') }));
vi.mock('$app/state', () => ({ page: pageUrl }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));
vi.mock('#lib/shell/live-events.svelte.ts', () => ({
	onPanelEvents: () => () => {},
	loadRegistrationCount: vi.fn(async () => {}),
	startLiveEvents: vi.fn(),
	stopLiveEvents: vi.fn()
}));

import HelpRequests from '../../src/routes/(console)/help-requests/+page.svelte';
import { session } from '../../src/lib/state/session.svelte.ts';
import { dismissAll, toasts } from '#lib/ui/toasts.svelte.ts';

const request = (status: string, by = '') => ({
	id: 7,
	device_id: '900100017',
	hostname: 'front-desk',
	message: 'The printer is gone',
	status,
	accepted_by: '',
	resolved_by: by,
	created_at: Date.now() - 60_000
});

let lists = 0;
let accepts = 0;

beforeEach(() => {
	lists = 0;
	accepts = 0;
	stubMatchMedia();
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		const json = (status: number, data: unknown) =>
			new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });
		if (url.pathname === '/api/help/requests') {
			lists++;
			// Someone else resolved it after the first load
			return json(200, {
				success: true,
				requests: [lists === 1 ? request('pending') : request('resolved', 'alice')]
			});
		}
		if (init.method === 'POST' && url.pathname === '/api/help/requests/7/accept') {
			accepts++;
			return json(409, { success: false, error: 'closed' });
		}
		return json(200, { success: true, data: [] });
	});
	session.isSuperAdmin = false;
	session.permissions = ['chat.support'];
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.permissions = [];
});

test('Accept on a request closed in the meantime says so and shows it resolved', async () => {
	render(HelpRequests, {});
	const row = () => document.querySelector<HTMLElement>('.hr-table tr[data-key="7"]');
	await vi.waitFor(() => expect(row()).not.toBeNull());
	await userEvent.click(within(row()!).getByRole('button', { name: 'help_request.accept' }));

	await vi.waitFor(() => expect(accepts).toBe(1));
	await vi.waitFor(() =>
		expect(toasts.items.map((x) => [x.type, x.message])).toEqual([['error', 'help_request.closed_meanwhile']])
	);
	await vi.waitFor(() => expect(lists).toBe(2));
	// The row stays in view under Open with its real status, and Accept is gone
	await vi.waitFor(() => expect(within(row()!).getByText('help_request.resolved')).toBeTruthy());
	expect(within(row()!).queryByRole('button', { name: 'help_request.accept' })).toBeNull();
	expect(screen.queryByText('help_request.accepted_live')).toBeNull();
});
