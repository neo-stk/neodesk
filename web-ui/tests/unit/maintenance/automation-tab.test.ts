/**
 * The Maintenance tab of the Automation page lists the windows the server
 * answers with their actions for an account that may change them, and the
 * alerts tab asks for held alerts only with "Show held alerts" on and
 * marks the rows a window held.
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/app/automation'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));

import Page from '../../../src/routes/(console)/automation/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

const NOW = Date.now();
let requests: URL[] = [];
/** The server's alerts: one open and one held (default), only the held one, or none */
let alertsHeld: 'some' | 'all' | 'none' = 'some';

const window1 = {
	id: 'w1',
	name: 'Patch night',
	note: '',
	scope: 'dev-1\ndev-2',
	schedule: 'once',
	starts_at: new Date(NOW - 3_600_000).toISOString(),
	ends_at: new Date(NOW + 3_600_000).toISOString(),
	days: [],
	grace_minutes: 15,
	source: 'devices',
	created_by: 'alice',
	zone: 'Europe/Berlin',
	state: 'running',
	run_starts_at: new Date(NOW - 3_600_000).toISOString(),
	run_ends_at: new Date(NOW + 3_600_000).toISOString(),
	devices: 2,
	held: 3,
	can_edit: true
};

function answer(url: URL): unknown {
	switch (url.pathname) {
		case '/api/maintenance/windows':
			return {
				success: true,
				data: {
					windows: [window1, { ...window1, id: 'w0', name: 'Old one', state: 'over' }],
					server_zone: 'Europe/Berlin'
				}
			};
		case '/api/automation/alerts':
			if (alertsHeld !== 'some') {
				const held = {
					id: 2,
					rule_name: 'Offline',
					device_id: 'dev-2',
					severity: 'warning',
					message: 'gone',
					held_by: 'Patch night',
					held_window_id: 'w1'
				};
				const asked = url.searchParams.get('held');
				return { alerts: alertsHeld === 'all' && (asked === 'include' || asked === 'only') ? [held] : [] };
			}
			return {
				alerts: [
					{ id: 1, rule_name: 'Offline', device_id: 'dev-1', severity: 'warning', message: 'gone' },
					...(url.searchParams.get('held') === 'include'
						? [
								{
									id: 2,
									rule_name: 'Offline',
									device_id: 'dev-2',
									severity: 'warning',
									message: 'gone',
									held_by: 'Patch night',
									held_window_id: 'w1'
								}
							]
						: [])
				]
			};
		default:
			return { rules: [] };
	}
}

beforeEach(() => {
	requests = [];
	vi.stubGlobal('fetch', async (input: string) => {
		const url = new URL(input, location.origin);
		requests.push(url);
		const data = answer(url);
		return Response.json(data);
	});
});

afterEach(() => {
	alertsHeld = 'some';
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.isSuperAdmin = false;
	session.permissions = [];
	session.user = null;
	pageState.url = new URL('http://localhost/app/automation');
});

function signIn(permissions: string[]) {
	session.isSuperAdmin = false;
	session.permissions = permissions;
	session.user = { id: 1, username: 'demo', role: 'x', preferred_language: null, avatar_version: null };
}

describe('maintenance tab', () => {
	test('?tab=maintenance lists the running window, not the over one, with its actions', async () => {
		signIn(['server.config', 'device.view', 'org.manage_devices']);
		pageState.url = new URL('http://localhost/app/automation?tab=maintenance');
		render(Page);
		expect(await screen.findByText('Patch night')).toBeVisible();
		expect(screen.queryByText('Old one')).toBeNull();
		expect(screen.getByText('maintenance.source_devices')).toBeVisible();
		expect(screen.getByText('maintenance.state_running')).toBeVisible();
		expect(screen.getByRole('button', { name: 'maintenance.new_window' })).toBeVisible();
		expect(screen.getByRole('button', { name: 'maintenance.window_actions' })).toBeVisible();
		expect(requests.some((u) => u.pathname === '/api/maintenance/windows')).toBe(true);
	});

	test('without org.manage_devices the list shows, the actions do not', async () => {
		signIn(['server.config', 'device.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=maintenance');
		render(Page);
		expect(await screen.findByText('Patch night')).toBeVisible();
		expect(screen.queryByRole('button', { name: 'maintenance.new_window' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'maintenance.window_actions' })).toBeNull();
	});
});

describe('held alerts', () => {
	test('held alerts are asked for only with the toggle on, and marked', async () => {
		signIn(['server.config', 'device.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=alerts');
		render(Page);
		await vi.waitFor(() => expect(requests.some((u) => u.pathname === '/api/automation/alerts')).toBe(true));
		const first = requests.find((u) => u.pathname === '/api/automation/alerts')!;
		expect(first.searchParams.has('held')).toBe(false);
		expect(screen.queryByText('maintenance.held_by')).toBeNull();

		await fireEvent.click(screen.getByRole('checkbox', { name: 'maintenance.show_held' }));
		await vi.waitFor(() =>
			expect(requests.filter((u) => u.searchParams.get('held') === 'include').length).toBe(1)
		);
		expect(await screen.findByText('maintenance.held_by')).toBeVisible();
	});

	test('an empty list says when the held alerts it leaves out are there', async () => {
		alertsHeld = 'all';
		signIn(['server.config', 'device.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=alerts');
		render(Page);
		expect(await screen.findByText('automation.no_alerts_held_hidden')).toBeVisible();
		expect(screen.queryByText('automation.no_alerts_hint')).toBeNull();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'maintenance.show_held' }));
		expect(await screen.findByText('maintenance.held_by')).toBeVisible();
	});

	test('without held alerts the empty list says there are none yet', async () => {
		alertsHeld = 'none';
		signIn(['server.config', 'device.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=alerts');
		render(Page);
		expect(await screen.findByText('automation.no_alerts_hint')).toBeVisible();
		expect(screen.queryByText('automation.no_alerts_held_hidden')).toBeNull();
	});
});
