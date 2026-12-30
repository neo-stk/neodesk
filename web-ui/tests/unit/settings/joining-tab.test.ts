/**
 * Settings › Joining on the settings pattern. The join mode has one place,
 * Device tokens, under enrollment.manage (BUGS L100): here it shows with
 * where it comes from and links there. The approval form, the device
 * visibility and the availability history save with one bar, each part to
 * its own endpoint, with Undo in the toast; the approval save sends no mode.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { serve } from './serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

import JoiningTab from '../../../src/lib/settings/tabs/JoiningTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { toasts } from '#lib/ui/toasts.svelte.ts';

const ENROLLMENT = '/api/settings/enrollment';
const SCOPE = '/api/settings/device-scope';
const AVAILABILITY = '/api/settings/availability-history';

function routes(extra: Record<string, unknown> = {}) {
	return serve({
		[`GET ${ENROLLMENT}`]: { mode: 'managed', rich_approve: true, tag_picker: true, pending_count: 2 },
		[`GET ${SCOPE}`]: { mode: 'open' },
		[`GET ${AVAILABILITY}`]: { enabled: false, retention_days: 30 },
		'GET /api/panel/settings/sources': {
			'enrollment.mode': {
				value_source: 'stored',
				env_var: 'ENROLLMENT_MODE',
				locked: false,
				default: 'open'
			},
			'device_scope.mode': {
				value_source: 'default',
				env_var: 'DEVICE_SCOPE_DEFAULT',
				locked: false,
				default: 'open'
			}
		},
		...extra
	});
}

beforeEach(() => {
	session.permissions = ['server.config', 'enrollment.manage'];
	toasts.items = [];
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
});

describe('the join mode', () => {
	test('shows with its source and a link to Device tokens; there is no mode to pick here', async () => {
		routes();
		render(JoiningTab);
		const link = await screen.findByRole('link', { name: 'settings.enrollment_mode_link' });
		expect(link.getAttribute('href')).toBe('/devices/add?tab=tokens');
		expect(screen.queryByRole('radio', { name: /tokens\.mode_open/ })).toBeNull();
		const row = document.getElementById('enrollment-mode')!;
		expect(row).toHaveTextContent('tokens.mode_managed');
		expect(row).toHaveTextContent('Set here');
	});

	test('set in the environment: said so, and no link to change it', async () => {
		routes({
			'GET /api/panel/settings/sources': {
				'enrollment.mode': { value_source: 'environment', env_var: 'ENROLLMENT_MODE', locked: true }
			}
		});
		render(JoiningTab);
		expect(
			await screen.findByText('Set in the environment file (ENROLLMENT_MODE), change it there')
		).toBeInTheDocument();
		expect(screen.queryByRole('link', { name: 'settings.enrollment_mode_link' })).toBeNull();
	});

	test('without enrollment.manage: no link, and the permission it needs is named', async () => {
		session.permissions = ['server.config'];
		routes();
		render(JoiningTab);
		expect(await screen.findByText(/Changing it needs the permission/)).toBeInTheDocument();
		expect(screen.queryByRole('link', { name: 'settings.enrollment_mode_link' })).toBeNull();
	});
});

describe('one save for the rest', () => {
	test('approvals, visibility and history go to their endpoints, the approvals without a mode; Undo puts them back', async () => {
		const server = routes();
		const user = userEvent.setup();
		render(JoiningTab);
		await user.click(await screen.findByRole('checkbox', { name: /settings\.enrollment_rich_approve/ }));
		await user.click(screen.getByRole('radio', { name: /settings\.general\.scope_restricted/ }));
		await user.click(screen.getByRole('checkbox', { name: /settings\.availability_history_enable/ }));
		expect(screen.getByRole('region', { name: 'Unsaved changes' })).toHaveTextContent('3 unsaved changes');
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(server.sent('POST', AVAILABILITY)).toHaveLength(1));
		expect(server.sent('PUT', ENROLLMENT)).toEqual([{ rich_approve: false, tag_picker: true }]);
		expect(server.sent('POST', SCOPE)).toEqual([{ mode: 'restricted', tickets_without_device: 'all' }]);
		expect(server.sent('POST', AVAILABILITY)).toEqual([{ enabled: true, retention_days: 30 }]);
		expect(server.calls.some((c) => c.path === '/api/panel/enrollment/mode' && c.method !== 'GET')).toBe(
			false
		);

		const done = await vi.waitFor(() => {
			const item = toasts.items.find((i) => i.action);
			if (!item) throw new Error('no toast with Undo');
			return item;
		});
		done.action!.onclick();
		await vi.waitFor(() =>
			expect(server.sent('POST', SCOPE)).toEqual([
				{ mode: 'restricted', tickets_without_device: 'all' },
				{ mode: 'open', tickets_without_device: 'all' }
			])
		);
		expect(server.sent('PUT', ENROLLMENT)[1]).toEqual({ rich_approve: true, tag_picker: true });
	});

	test('the history days are refused at the field, and the tag list says it needs the full form', async () => {
		const server = routes();
		const user = userEvent.setup();
		render(JoiningTab);
		// How long to keep the history shows only while it is recorded
		const history = await screen.findByRole('checkbox', { name: /settings\.availability_history_enable/ });
		expect(screen.queryByRole('spinbutton', { name: 'settings.general.retention_label' })).toBeNull();
		expect(history).toHaveAttribute('aria-controls', 'availability-retention-group');
		await user.click(history);
		const days = screen.getByRole('spinbutton', { name: 'settings.general.retention_label' });
		await user.clear(days);
		await user.type(days, '0');
		expect(document.getElementById('availability-history-retention-error')).toHaveTextContent(
			'settings.general.retention_error'
		);
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		expect(server.sent('POST', AVAILABILITY)).toEqual([]);

		await user.click(screen.getByRole('checkbox', { name: /settings\.enrollment_rich_approve/ }));
		expect(document.getElementById('enrollment-tag-picker')).toHaveTextContent(/full approval form is off/);
	});
});

describe('the server key', () => {
	const KEY = '/api/settings/server-key-check';

	test('off on an upgraded install: a line with the count and a button that turns it on at once', async () => {
		let enforced = false;
		const server = routes({
			[`GET ${KEY}`]: () => ({ enforced, devices_without_key: 4, counting_since: '2026-11-22T10:00:00Z' }),
			[`PUT ${KEY}`]: (body: unknown) => {
				enforced = (body as { enforced: boolean }).enforced;
				return { enforced, devices_without_key: 4, counting_since: '2026-11-22T10:00:00Z' };
			}
		});
		const user = userEvent.setup();
		render(JoiningTab);
		const hint = await vi.waitFor(() => {
			const el = document.getElementById('server-key-check-hint');
			if (!el) throw new Error('no hint');
			return el;
		});
		expect(hint).toHaveTextContent(/Devices that connected without it since .*: 4\./);
		expect(screen.getByRole('checkbox', { name: /Require the server key/ })).not.toBeChecked();
		const history = screen.getByRole('checkbox', { name: /settings\.availability_history_enable/ });
		await user.click(history);
		await user.click(screen.getByRole('button', { name: 'Require the key' }));
		await vi.waitFor(() => expect(server.sent('PUT', KEY)).toEqual([{ enforced: true }]));
		await vi.waitFor(() => expect(document.getElementById('server-key-check-hint')).toBeNull());
		expect(screen.getByRole('checkbox', { name: /Require the server key/ })).toBeChecked();
		expect(history).toBeChecked();
		expect(screen.getByRole('region', { name: 'Unsaved changes' })).toHaveTextContent('1 unsaved change');
	});

	test('on: no line; turning it off goes through the save bar', async () => {
		const server = routes({
			[`GET ${KEY}`]: { enforced: true, devices_without_key: 0, counting_since: '2026-11-22T10:00:00Z' }
		});
		const user = userEvent.setup();
		render(JoiningTab);
		const box = await screen.findByRole('checkbox', { name: /Require the server key/ });
		await vi.waitFor(() => expect(box).toBeChecked());
		expect(document.getElementById('server-key-check-hint')).toBeNull();
		await user.click(box);
		expect(server.sent('PUT', KEY)).toEqual([]);
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(server.sent('PUT', KEY)).toEqual([{ enforced: false }]));
	});
});

describe('the oldest key exchange', () => {
	const KX = '/api/settings/key-exchange';
	const device = (id: string, kx: number, name = '') => ({
		id,
		name,
		platform: 'Windows',
		app_version: kx ? '' : '1.6.0-rc.3',
		kx_version: kx,
		source: 'signal',
		seen_at: '2026-12-04T10:00:00Z',
		last_online_at: null
	});

	test('every app allowed: the devices the newest version would shut out are listed, and how many the server has not seen', async () => {
		routes({
			[`GET ${KX}`]: {
				min_version: 0,
				newest_version: 1,
				old_devices: [device('OLDPC0001', 0, 'Reception'), device('OLDPC0002', 0)],
				unseen_devices_count: 3
			}
		});
		render(JoiningTab);
		const line = await vi.waitFor(() => {
			const el = document.getElementById('key-exchange-shut-out');
			if (!el) throw new Error('no line');
			return el;
		});
		expect(line).toHaveTextContent('Devices that last connected with a version older than 1: 2.');
		const rows = document.querySelectorAll('#key-exchange-devices tbody tr');
		expect(rows).toHaveLength(2);
		expect(rows[0]).toHaveTextContent('Reception');
		expect(rows[0]).toHaveTextContent('OLDPC0001');
		expect(rows[0]).toHaveTextContent('1.6.0-rc.3');
		expect(rows[0]!.querySelector('a')!.getAttribute('href')).toBe('/devices?open=OLDPC0001');
		expect(document.getElementById('key-exchange-unseen')).toHaveTextContent(
			/hasn't seen connect with a version yet: 3\./
		);
		expect(screen.getByRole('radio', { name: /Version 0, every app/ })).toBeChecked();
	});

	test('version 2 names the apps that have it, and what to do before going back', async () => {
		routes({
			[`GET ${KX}`]: {
				min_version: 0,
				newest_version: 2,
				version_2_apps: { desktop: '9.1.0', companion: '9.2.0' },
				old_devices: [device('OLDPC0001', 0), device('NOWPC0001', 1)],
				unseen_devices_count: 0
			}
		});
		const user = userEvent.setup();
		render(JoiningTab);
		const v2 = await screen.findByRole('radio', { name: /^Version 2/ });
		expect(screen.getByText(/NeoDesk Desktop 9\.1\.0 or NeoDesk Companion 9\.2\.0/)).toBeInTheDocument();
		// While every app is allowed, a device on version 1 is no old one
		const line = document.getElementById('key-exchange-shut-out')!;
		expect(line).toHaveTextContent('older than 1: 1.');
		expect(document.getElementById('key-exchange-back')).toBeNull();
		await user.click(v2);
		expect(line).toHaveTextContent('older than 2: 2.');
		expect(document.getElementById('key-exchange-back')).toHaveTextContent(/set this to version 1/);
	});

	test('raising the minimum goes through the save bar as a number; nothing older listed says so', async () => {
		const server = routes({
			[`GET ${KX}`]: { min_version: 0, newest_version: 1, old_devices: [], unseen_devices_count: 0 },
			[`PUT ${KX}`]: (body: unknown) => ({
				min_version: (body as { min_version: number }).min_version,
				newest_version: 1,
				old_devices: [],
				unseen_devices_count: 0
			})
		});
		const user = userEvent.setup();
		render(JoiningTab);
		const v1 = await screen.findByRole('radio', { name: /^Version 1/ });
		expect(document.getElementById('key-exchange-shut-out')).toHaveTextContent(': 0.');
		expect(document.querySelector('#key-exchange-devices table')).toBeNull();
		expect(document.getElementById('key-exchange-unseen')).toBeNull();
		await user.click(v1);
		expect(server.sent('PUT', KX)).toEqual([]);
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(server.sent('PUT', KX)).toEqual([{ min_version: 1 }]));
	});
});
