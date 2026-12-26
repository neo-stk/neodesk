/**
 * The Alerts and automation page follows the server: without server.config
 * it shows the 403 text and asks the server for nothing; with it, the rules
 * load and the actions show.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/app/automation'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));

import Page from '../../../src/routes/(console)/automation/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

let requests: string[] = [];

beforeEach(() => {
	requests = [];
	vi.stubGlobal('fetch', async (input: string) => {
		const url = new URL(input, location.origin);
		requests.push(url.pathname);
		const data =
			url.pathname === '/api/automation/rules'
				? { rules: [], total: 0 }
				: url.pathname === '/api/automation/commands'
					? {
							commands: [
								{ id: 1, device_id: 'd1', command_type: 'shell', status: 'completed', has_result: true },
								{ id: 2, device_id: 'd2', command_type: 'shell', status: 'pending', has_result: false }
							]
						}
					: {};
		return {
			ok: true,
			status: 200,
			redirected: false,
			url: url.href,
			headers: new Headers({ 'content-type': 'application/json' }),
			json: async () => data,
			text: async () => JSON.stringify(data)
		} as unknown as Response;
	});
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.isSuperAdmin = false;
	session.permissions = [];
	session.user = null;
	session.access = null;
	session.path = '';
});

function signIn(role: string, permissions: string[]) {
	session.isSuperAdmin = false;
	session.permissions = permissions;
	session.user = { id: 1, username: 'demo', role, preferred_language: null, avatar_version: null };
}

describe('alerts and automation page', () => {
	test.each([
		['viewer', ['device.view', 'audit.view']],
		['operator', ['device.view', 'device.edit', 'audit.view']],
		['global_admin', ['device.view', 'org.edit', 'audit.view']]
	])('%s gets the 403 text and no automation request', async (role, permissions) => {
		signIn(role, permissions);
		render(Page);
		expect(await screen.findByRole('heading', { level: 1, name: 'errors.forbidden_title' })).toBeVisible();
		await new Promise((r) => setTimeout(r, 50));
		expect(requests.filter((p) => p.startsWith('/api/automation'))).toEqual([]);
		expect(screen.queryByRole('tab')).toBeNull();
	});

	test('with server.config the rules load and Create rule shows', async () => {
		signIn('server_admin', ['server.config', 'device.view', 'audit.view']);
		render(Page);
		expect(await screen.findByRole('heading', { level: 1, name: 'nav.automation' })).toBeVisible();
		expect(screen.getByRole('button', { name: 'automation.create_rule' })).toBeVisible();
		await vi.waitFor(() => expect(requests).toContain('/api/automation/rules'));
	});

	test.each([
		['read', false],
		['write', true]
	])(
		'with Automation at %s in the panel access policy the page opens; Create rule only at write',
		async (level, shown) => {
			signIn('server_admin', ['server.config', 'device.view', 'audit.view']);
			session.access = {
				sections: { automation: level as 'read' | 'write' },
				pages: [{ prefix: '/automation', section: 'automation' }],
				catalog: [{ key: 'automation', read: 'server.config', write: 'server.config' }]
			};
			session.path = '/automation';
			render(Page);
			expect(await screen.findByRole('heading', { level: 1, name: 'nav.automation' })).toBeVisible();
			await vi.waitFor(() => expect(requests).toContain('/api/automation/rules'));
			expect(!!screen.queryByRole('button', { name: 'automation.create_rule' })).toBe(shown);
		}
	);

	test('a server admin (no device.connect) gets no commands tab, also with ?tab=commands', async () => {
		signIn('server_admin', ['server.config', 'device.view', 'audit.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=commands');
		render(Page);
		expect(await screen.findByRole('tab', { name: 'automation.rules' })).toBeVisible();
		expect(screen.queryByRole('tab', { name: 'automation.commands' })).toBeNull();
		await vi.waitFor(() => expect(requests).toContain('/api/automation/rules'));
		expect(requests).not.toContain('/api/automation/commands');
		pageState.url = new URL('http://localhost/app/automation');
	});

	// Commands are fleet tasks (#856): without org.manage_devices the tab
	// says why, offers Send command disabled and asks for no list; with the
	// fleet section at read the list loads and sending stays off
	test('without org.manage_devices the commands tab says why and sends nothing', async () => {
		signIn('server_admin', ['server.config', 'device.view', 'device.connect', 'audit.view']);
		pageState.url = new URL('http://localhost/app/automation?tab=commands');
		render(Page);
		const send = await screen.findByRole('button', { name: 'automation.send_command' });
		expect(send).toBeDisabled();
		expect(screen.getByText('automation.commands_need_fleet')).toBeVisible();
		expect(send.getAttribute('aria-describedby')).toBe('commands-need-fleet');
		await new Promise((r) => setTimeout(r, 50));
		expect(requests).not.toContain('/api/automation/commands');
		pageState.url = new URL('http://localhost/app/automation');
	});

	test('with the fleet section at read the commands list loads and Send command is off', async () => {
		signIn('server_admin', [
			'server.config',
			'device.view',
			'device.connect',
			'org.manage_devices',
			'audit.view'
		]);
		session.access = {
			sections: { automation: 'write', fleet: 'read' },
			pages: [{ prefix: '/automation', section: 'automation' }],
			catalog: [{ key: 'automation', read: 'server.config', write: 'server.config' }]
		};
		session.path = '/automation';
		pageState.url = new URL('http://localhost/app/automation?tab=commands');
		render(Page);
		expect(await screen.findByRole('button', { name: 'automation.view_result' })).toBeVisible();
		const send = screen.getByRole('button', { name: 'automation.send_command' });
		expect(send).toBeDisabled();
		// It may read: the note names only what sending needs
		expect(screen.getByText('automation.commands_need_fleet_write')).toBeVisible();
		expect(screen.queryByText('automation.commands_need_fleet')).toBeNull();
		expect(send.getAttribute('aria-describedby')).toBe('commands-need-fleet');
		pageState.url = new URL('http://localhost/app/automation');
	});

	test('the command list names a result by has_result (the list carries no result text)', async () => {
		signIn('super_admin', [
			'server.config',
			'device.view',
			'device.connect',
			'org.manage_devices',
			'audit.view'
		]);
		pageState.url = new URL('http://localhost/app/automation?tab=commands');
		render(Page);
		expect(await screen.findByRole('button', { name: 'automation.view_result' })).toBeVisible();
		expect(screen.getByRole('button', { name: 'automation.details' })).toBeVisible();
		// The command type is plain text in its cell, not a tag (no pills)
		expect(document.querySelector('.automation-page .tag')).toBeNull();
		expect(screen.getAllByText('shell').length).toBe(2);
		pageState.url = new URL('http://localhost/app/automation');
	});
});
