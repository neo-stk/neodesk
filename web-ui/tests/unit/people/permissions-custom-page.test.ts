/**
 * Custom roles on Roles and permissions: listed by label after the
 * built-in roles, with their description, stable name and the sign-out
 * note; ticks without defaults (no changed marks, no reset, a count line
 * without "changed from the default"); New role, Rename and Delete, which
 * says what still uses a role instead of deleting it.
 */
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/permissions'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	pushState: vi.fn(),
	replaceState: vi.fn(),
	beforeNavigate: vi.fn()
}));

import Page from '../../../src/routes/(console)/permissions/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { customRoles } from '../../../src/lib/state/custom-roles.svelte.ts';
import { dialogRequests } from '#lib/ui/dialogs.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import fs from 'node:fs';
import path from 'node:path';

const en = JSON.parse(
	fs.readFileSync(
		path.resolve(__dirname, '../../../../neodesk-server/console/static/files/lang/en.json'),
		'utf8'
	)
);

const ALL = ['device.view', 'device.connect', 'user.create', 'user.view'];
let customList: Record<string, unknown>[];
let effective: Record<string, string[]>;
let calls: { method: string; path: string; body: unknown }[];
let uses: Record<string, unknown>;

beforeEach(() => {
	setStrings('en', 'ltr', en);
	session.isSuperAdmin = true;
	pageState.url = new URL('http://localhost/permissions?role=custom_helpdesk');
	calls = [];
	uses = { accounts: 0, api_keys: 0, settings: [], in_use: false };
	customList = [
		{
			name: 'custom_helpdesk',
			level: 1,
			custom: true,
			label: 'Helpdesk',
			description: 'First line support',
			permissions: ['device.view'],
			fixed: { 'user.create': 'assigns_no_role' }
		}
	];
	effective = { operator: ['device.view'], custom_helpdesk: ['device.view'] };
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		const url = new URL(input, location.origin);
		const method = init?.method ?? 'GET';
		const body = init?.body ? JSON.parse(String(init.body)) : undefined;
		calls.push({ method, path: url.pathname, body });
		const status = 200;
		let data: unknown = { success: false };
		if (url.pathname === '/api/panel/roles' && method === 'GET')
			data = {
				success: true,
				data: {
					roles: [{ name: 'operator', level: 1, permissions: ['device.view'] }, ...customList],
					all_permissions: ALL,
					requires: {}
				}
			};
		if (url.pathname === '/api/panel/roles' && method === 'POST') {
			const made = {
				name: 'custom_auditor',
				label: body.label,
				description: body.description ?? '',
				permissions: [],
				custom: true
			};
			customList = [...customList, { ...made, level: 1, fixed: { 'user.create': 'assigns_no_role' } }];
			effective.custom_auditor = [];
			data = { success: true, data: made };
		}
		const m = url.pathname.match(/^\/api\/panel\/roles\/([^/]+)\/permissions$/);
		if (m) data = { success: true, data: { role: m[1], permissions: effective[m[1] ?? ''] ?? [] } };
		if (url.pathname === '/api/panel/roles/custom_helpdesk/uses') data = { success: true, data: uses };
		if (url.pathname === '/api/panel/roles/custom_helpdesk' && method === 'PATCH')
			data = {
				success: true,
				data: {
					name: 'custom_helpdesk',
					label: body.label,
					description: body.description,
					permissions: ['device.view'],
					custom: true,
					signed_out: 0
				}
			};
		if (url.pathname === '/api/panel/roles/custom_helpdesk' && method === 'DELETE') data = { success: true };
		if (url.pathname === '/api/panel/role-permissions')
			data = {
				success: true,
				data: { overrides: [{ role: 'custom_helpdesk', permission: 'device.view', granted: true }] }
			};
		if (url.pathname === '/api/panel/role-permissions/batch')
			data = {
				success: true,
				data: {
					previous: body.changes.map((c: { permission: string }) => ({
						permission: c.permission,
						granted: c.permission === 'device.view' ? true : null
					})),
					permissions: ['device.connect']
				}
			};
		return Response.json(data, { status });
	});
});

afterEach(() => {
	cleanup();
	setStrings('en', 'ltr', {});
	dismissAll();
	for (const d of dialogRequests.items) d.settle(undefined as never);
	customRoles.list = [];
	customRoles.loaded = false;
	vi.unstubAllGlobals();
});

const row = (perm: string) => document.getElementById(`perm-${perm.replace(/\./g, '-')}`) as HTMLElement;
const box = (perm: string) => within(row(perm)).getByRole('checkbox');
const sent = (method: string, p: string) => calls.filter((c) => c.method === method && c.path === p);

describe('a custom role on the page', () => {
	test('is in the picker by its label after the built-in roles, with what it is', async () => {
		render(Page);
		const picker = await screen.findByRole('radiogroup', { name: 'Role to change' });
		const names = within(picker)
			.getAllByRole('radio')
			.map((r) => r.closest('label')?.textContent?.trim());
		expect(names).toEqual(['Remote operator', 'Helpdesk']);
		expect(within(picker).getByRole('radio', { name: 'Helpdesk' })).toBeChecked();
		expect(screen.getByRole('heading', { level: 2, name: 'What Helpdesk can do' })).toBeTruthy();
		expect(screen.getByText('First line support')).toBeTruthy();
		expect(screen.getByText('Name in role maps and the API: custom_helpdesk')).toBeTruthy();
		expect(screen.getByText('Saving changes signs out the accounts with this role.')).toBeTruthy();
		// The count line has no defaults to compare with
		await waitFor(() => expect(box('device.view')).toBeChecked());
		expect(document.querySelector('.perm-summary')?.textContent).toContain('Allowed: 1 of 4 permissions.');
		expect(document.querySelector('.perm-summary')?.textContent).not.toContain('Changed from the default');
	});

	test('has no default: no changed marks, no reset, no "differs from the default" view', async () => {
		render(Page);
		await waitFor(() => expect(box('device.view')).toBeChecked());
		expect(within(row('device.view')).queryByText(/Changed for this role/)).toBeNull();
		expect(within(row('device.view')).queryByRole('button', { name: /Back to the default/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /Reset all/ })).toBeNull();
		expect(screen.queryByRole('checkbox', { name: 'Only show what differs from the default' })).toBeNull();
		// The code fixes user.create for a role that gives no role
		expect(box('user.create')).toBeDisabled();
	});

	test('Save gives and takes away; nothing goes back to a default', async () => {
		render(Page);
		await waitFor(() => expect(box('device.view')).toBeChecked());
		await fireEvent.click(box('device.view'));
		await fireEvent.click(box('device.connect'));
		const bar = screen.getByRole('region', { name: 'Unsaved changes' });
		await fireEvent.click(within(bar).getByRole('button', { name: 'Save changes' }));
		await waitFor(() => expect(sent('POST', '/api/panel/role-permissions/batch')).toHaveLength(1));
		expect(sent('POST', '/api/panel/role-permissions/batch')[0]?.body).toEqual({
			role: 'custom_helpdesk',
			changes: [
				{ permission: 'device.view', granted: false },
				{ permission: 'device.connect', granted: true }
			]
		});
	});
});

describe('making and changing roles', () => {
	test('New role makes an empty role and opens it', async () => {
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'New role…' }));
		const dialog = await screen.findByRole('dialog', { name: 'New role' });
		await fireEvent.input(within(dialog).getByRole('textbox', { name: /^Name/ }), {
			target: { value: 'Auditor' }
		});
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Create role' }));
		await waitFor(() => expect(sent('POST', '/api/panel/roles')).toHaveLength(1));
		expect(sent('POST', '/api/panel/roles')[0]?.body).toEqual({
			label: 'Auditor',
			description: '',
			permissions: []
		});
		await waitFor(() =>
			expect(screen.getByRole('heading', { level: 2, name: 'What Auditor can do' })).toBeTruthy()
		);
		expect(screen.getByRole('radio', { name: 'Auditor' })).toBeChecked();
	});

	test('Copy starts from the shown role with copy_from', async () => {
		pageState.url = new URL('http://localhost/permissions?role=operator');
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Copy…' }));
		const dialog = await screen.findByRole('dialog', { name: 'Copy Remote operator' });
		expect(within(dialog).getByRole('textbox', { name: /^Name/ })).toHaveValue('Remote operator copy');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Create role' }));
		await waitFor(() => expect(sent('POST', '/api/panel/roles')).toHaveLength(1));
		expect(sent('POST', '/api/panel/roles')[0]?.body).toEqual({
			label: 'Remote operator copy',
			description: '',
			copy_from: 'operator'
		});
		// A built-in role can't be renamed or deleted
		expect(screen.queryByRole('button', { name: 'Rename…' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Delete role…' })).toBeNull();
	});

	test('Rename sends the new name and the picker follows', async () => {
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Rename…' }));
		const dialog = await screen.findByRole('dialog', { name: 'Rename Helpdesk' });
		await fireEvent.input(within(dialog).getByRole('textbox', { name: /^Name/ }), {
			target: { value: 'Service desk' }
		});
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(sent('PATCH', '/api/panel/roles/custom_helpdesk')).toHaveLength(1));
		expect(sent('PATCH', '/api/panel/roles/custom_helpdesk')[0]?.body).toEqual({
			label: 'Service desk',
			description: 'First line support'
		});
		await waitFor(() => expect(screen.getByRole('radio', { name: 'Service desk' })).toBeChecked());
	});

	test('Delete says what still uses the role and deletes nothing', async () => {
		uses = { accounts: 2, api_keys: 1, settings: ['ldap'], in_use: true };
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete role…' }));
		await waitFor(() => expect(dialogRequests.items.some((d) => d.kind === 'alert')).toBe(true));
		const shown = dialogRequests.items.find((d) => d.kind === 'alert');
		expect(shown?.options.title).toBe('Helpdesk is still in use');
		expect(shown?.options.message).toBe(
			'It can be deleted once nothing uses it. Still using it: 2 accounts, 1 API key, and the LDAP settings.'
		);
		expect(dialogRequests.items.some((d) => d.kind === 'confirm')).toBe(false);
		expect(sent('DELETE', '/api/panel/roles/custom_helpdesk')).toHaveLength(0);
	});

	test('Delete of an unused role asks, then removes it from the picker', async () => {
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete role…' }));
		await waitFor(() => expect(dialogRequests.items.some((d) => d.kind === 'confirm')).toBe(true));
		const ask = dialogRequests.items.find((d) => d.kind === 'confirm');
		expect(ask?.options.title).toBe('Delete Helpdesk?');
		ask?.settle(true as never);
		await waitFor(() => expect(sent('DELETE', '/api/panel/roles/custom_helpdesk')).toHaveLength(1));
		await waitFor(() => expect(screen.queryByRole('radio', { name: 'Helpdesk' })).toBeNull());
		expect(screen.getByRole('radio', { name: 'Remote operator' })).toBeChecked();
	});
});
