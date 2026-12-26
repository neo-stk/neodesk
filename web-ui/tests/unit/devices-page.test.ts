/**
 * The device list's page head: the list keeps itself current (status
 * pushes and a reload every 60 s), so the head offers no Sync status
 * button, and opening the page asks nothing of POST /api/sync-status.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageUrl = vi.hoisted(() => ({ url: new URL('http://localhost/app/devices') }));
vi.mock('$app/state', () => ({ page: pageUrl }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));

import Page from '../../src/routes/(console)/devices/+page.svelte';
import { deviceChanges } from '../../src/lib/devices/actions.svelte.ts';
import { session } from '../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';
import { setLivePaused } from '#lib/state/live-updates.svelte.ts';

let requests: string[] = [];
let devices: object[] = [];
/** GET /api/device-fields answers this (none: the route answers without data) */
let fieldList: object | null = null;
let bodies: Record<string, unknown> = {};

class QuietSocket extends EventTarget {
	static last: QuietSocket | null = null;
	readyState = 0;
	onmessage: ((e: { data: string }) => void) | null = null;
	constructor() {
		super();
		QuietSocket.last = this;
	}
	close() {}
	send() {}
}

beforeEach(() => {
	requests = [];
	devices = [];
	fieldList = null;
	bodies = {};
	vi.stubGlobal('WebSocket', QuietSocket);
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		requests.push(`${init.method ?? 'GET'} ${url.pathname}`);
		if (typeof init.body === 'string') bodies[`${init.method} ${url.pathname}`] = JSON.parse(init.body);
		let data: object =
			url.pathname === '/api/devices' ? { success: true, data: { devices } } : { success: true };
		if (url.pathname === '/api/device-fields' && fieldList) data = { success: true, data: fieldList };
		if (url.pathname === '/api/device-fields/bulk')
			data = { success: true, data: { key: 'customer', changed: 2, unchanged: 0, skipped: [] } };
		return new Response(JSON.stringify(data), {
			status: 200,
			headers: { 'Content-Type': 'application/json' }
		});
	});
	session.isSuperAdmin = false;
	session.permissions = ['device.view', 'device.edit'];
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.permissions = [];
	setLivePaused(false);
});

const early = () => ({
	data: {
		early: {
			devices: Promise.resolve(null),
			folders: Promise.resolve(null),
			groups: Promise.resolve(null),
			tags: Promise.resolve(null),
			fields: Promise.resolve(null)
		}
	}
});

describe('device list page head', () => {
	test('has no Sync status button and never asks to sync', async () => {
		render(Page, early());
		await vi.waitFor(() => expect(requests).toContain('GET /api/devices'));
		expect(screen.getByRole('heading', { level: 1, name: 'devices.title' })).toBeInTheDocument();
		expect(screen.queryByRole('button', { name: 'devices.sync_status' })).toBeNull();
		expect(requests).not.toContain('POST /api/sync-status');
	});
});

describe('Pause live updates', () => {
	const listLoads = () => requests.filter((r) => r === 'GET /api/devices').length;
	const push = (data: unknown) => QuietSocket.last?.onmessage?.({ data: JSON.stringify(data) });

	test('the list keeps what it shows until Refresh; the page head says so', async () => {
		setLivePaused(true);
		render(Page, early());
		await vi.waitFor(() => expect(listLoads()).toBe(1));
		expect(screen.getByText('live.paused')).toBeInTheDocument();
		push({ type: 'device_id_changed', old_id: 'a', new_id: 'z' });
		await new Promise((r) => setTimeout(r, 50));
		expect(listLoads()).toBe(1);
		await userEvent.click(screen.getByRole('button', { name: 'common.refresh' }));
		await vi.waitFor(() => expect(listLoads()).toBe(2));
	});

	test('a push while paused offers New entries, show them, which loads the list', async () => {
		setLivePaused(true);
		render(Page, early());
		await vi.waitFor(() => expect(listLoads()).toBe(1));
		expect(screen.queryByRole('button', { name: 'live.new_entries' })).toBeNull();
		push({ type: 'device_id_changed', old_id: 'a', new_id: 'z' });
		await userEvent.click(await screen.findByRole('button', { name: 'live.new_entries' }));
		await vi.waitFor(() => expect(listLoads()).toBe(2));
		await vi.waitFor(() => expect(document.activeElement?.classList.contains('devices-table')).toBe(true));
	});

	test('without the pause a push loads the list again and there is no Refresh', async () => {
		render(Page, early());
		await vi.waitFor(() => expect(listLoads()).toBe(1));
		expect(screen.queryByRole('button', { name: 'common.refresh' })).toBeNull();
		push({ type: 'device_id_changed', old_id: 'a', new_id: 'z' });
		await vi.waitFor(() => expect(listLoads()).toBe(2));
	});
});

describe('device row menu', () => {
	beforeEach(() => {
		// jsdom lays nothing out: the menu's box is where its style puts it,
		// so the correction for transformed ancestors finds nothing to correct
		const real = HTMLElement.prototype.getBoundingClientRect;
		vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
			if (!this.matches('[role="menu"]')) return real.call(this);
			const x = parseFloat(this.style.left) || 0;
			const y = parseFloat(this.style.top) || 0;
			return new DOMRect(x, y, 0, 0);
		});
	});
	afterEach(() => vi.restoreAllMocks());

	async function row() {
		devices = [{ id: '987654321', hostname: 'desk-1', online: true, tags: [] }];
		render(Page, early());
		const cell = await screen.findByText('987654321');
		const tr = cell.closest('tr');
		if (!tr) throw new Error('no row');
		return tr;
	}

	test('a right-click opens the menu where the pointer is', async () => {
		const tr = await row();
		await fireEvent.contextMenu(tr, { clientX: 300, clientY: 200 });
		const menu = await screen.findByRole('menu');
		expect(menu.style.left).toBe('300px');
		expect(menu.style.top).toBe('200px');
		// A right-click elsewhere in the row moves it
		await fireEvent.pointerDown(document.body);
		await fireEvent.contextMenu(tr, { clientX: 420, clientY: 260 });
		const moved = await screen.findByRole('menu');
		expect(moved.style.left).toBe('420px');
		expect(moved.style.top).toBe('260px');
	});

	test('the menu button still opens it below the button', async () => {
		const tr = await row();
		await fireEvent.contextMenu(tr, { clientX: 300, clientY: 200 });
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
		await userEvent.click(screen.getByRole('button', { name: /devices\.actions/ }));
		const menu = await screen.findByRole('menu');
		expect(menu.style.left).not.toBe('300px');
		expect(menu.style.top).not.toBe('200px');
	});
});

describe('Platform column', () => {
	test('shows the system and its main version until Full OS details is on', async () => {
		localStorage.removeItem('devices-os-details');
		const full = 'windows / Windows 11 Pro - 11 (26200)';
		devices = [{ id: '987654321', hostname: 'desk-1', online: true, tags: [], platform: full }];
		render(Page, early());
		const name = await screen.findByText('Windows 11');
		expect(name).toHaveAttribute('title', full);
		expect(screen.queryByText(full)).toBeNull();

		await userEvent.click(screen.getByRole('button', { name: 'devices.columns' }));
		await userEvent.click(screen.getByRole('checkbox', { name: 'Full OS details' }));
		expect(await screen.findByText(full)).toBeInTheDocument();
		expect(screen.queryByText('Windows 11')).toBeNull();
		expect(localStorage.getItem('devices-os-details')).toBe('1');
		localStorage.removeItem('devices-os-details');
	});
});

describe('device fields in the list', () => {
	const FIELDS = {
		fields: [
			{ id: 1, key: 'customer', label: 'Customer', type: 'text' },
			{ id: 2, key: 'seats', label: 'Seats', type: 'number' },
			{ id: 3, key: 'secret', label: 'Contract code', type: 'text', restricted: true }
		],
		can_edit: true,
		sees_restricted: false
	};
	const DEVICES = [
		{ id: 'PC1', hostname: 'desk-1', tags: [], fields: { customer: 'Acme Berlin', seats: 120 } },
		{ id: 'PC2', hostname: 'desk-2', tags: [], fields: { customer: 'Initech', seats: 9 } },
		{ id: 'PC3', hostname: 'desk-3', tags: [], fields: { customer: 'Globex', seats: 10 } }
	];

	afterEach(() => {
		pageUrl.url = new URL('http://localhost/app/devices');
		localStorage.removeItem('devices-field-columns');
	});

	test('a link with field columns, a field filter and a field sort shows that list', async () => {
		pageUrl.url = new URL(
			'http://localhost/app/devices?fc=customer&f=seats:min:10&sortBy=field.seats&sortOrder=desc'
		);
		fieldList = FIELDS;
		devices = DEVICES;
		render(Page, early());
		await screen.findByText('Acme Berlin');
		expect(screen.getByRole('columnheader', { name: /Customer/ })).toBeInTheDocument();
		expect(screen.queryByRole('columnheader', { name: /Seats/ })).toBeNull();
		expect(screen.getByText('Globex')).toBeInTheDocument();
		expect(screen.queryByText('Initech')).toBeNull();
		// Sorted by seats, descending: PC1 (120) before PC3 (10)
		const rows = screen.getAllByRole('row').map((r) => r.textContent ?? '');
		const first = rows.findIndex((t) => t.includes('PC1'));
		const second = rows.findIndex((t) => t.includes('PC3'));
		expect(first).toBeGreaterThan(-1);
		expect(first).toBeLessThan(second);
		// A restricted field the account doesn't see is no column to pick
		await userEvent.click(screen.getByRole('button', { name: 'devices.columns' }));
		expect(screen.getByRole('checkbox', { name: 'Seats' })).toBeInTheDocument();
		expect(screen.queryByRole('checkbox', { name: 'Contract code' })).toBeNull();
	});

	const LINK = 'http://localhost/app/devices?f=seats:min:10';
	const fieldLoads = () => requests.filter((r) => r === 'GET /api/device-fields').length;

	test('a field filter stays when loading the fields again fails', async () => {
		pageUrl.url = new URL(LINK);
		fieldList = FIELDS;
		devices = DEVICES;
		render(Page, early());
		await screen.findByText('desk-1');
		fieldList = null;
		devices = [...DEVICES, { id: 'PC4', hostname: 'desk-4', tags: [], fields: { seats: 30 } }];
		deviceChanges.revision++;
		await screen.findByText('desk-4');
		await vi.waitFor(() => expect(fieldLoads()).toBe(2));
		await new Promise((r) => setTimeout(r, 0));
		expect(screen.queryByText('desk-2')).toBeNull();
	});

	test('a filtered list shows no device while the fields could not be loaded, and Retry loads them', async () => {
		pageUrl.url = new URL(LINK);
		devices = DEVICES;
		render(Page, early());
		const retry = await screen.findByRole('button', { name: /retry/i });
		expect(screen.queryByText('desk-2')).toBeNull();
		fieldList = FIELDS;
		await userEvent.click(retry);
		await screen.findByText('desk-1');
		expect(screen.queryByText('desk-2')).toBeNull();
	});

	test('the search finds text field values', async () => {
		fieldList = FIELDS;
		devices = DEVICES;
		render(Page, early());
		await screen.findByText('desk-2');
		await userEvent.type(screen.getByRole('searchbox'), 'initech');
		await vi.waitFor(() => expect(screen.queryByText('desk-1')).toBeNull());
		expect(screen.getByText('desk-2')).toBeInTheDocument();
	});

	test('Set field sets the value on the selected devices', async () => {
		session.permissions = ['device.view', 'device.edit', 'device.fields_edit'];
		fieldList = FIELDS;
		devices = DEVICES;
		render(Page, early());
		await screen.findByText('desk-1');
		const boxes = screen.getAllByRole('checkbox', { name: /table\.select_row/ });
		await userEvent.click(boxes[0] as HTMLElement);
		await userEvent.click(boxes[1] as HTMLElement);
		await userEvent.click(await screen.findByRole('button', { name: 'customfields.bulk_set' }));
		const dialog = await screen.findByRole('dialog', {}, { timeout: 5000 });
		await userEvent.type(
			within(dialog).getByRole('textbox', { name: 'customfields.list_value' }),
			'Umbrella'
		);
		await userEvent.click(within(dialog).getByRole('button', { name: 'customfields.bulk_apply' }));
		await vi.waitFor(() => expect(bodies['POST /api/device-fields/bulk']).toBeDefined());
		const body = bodies['POST /api/device-fields/bulk'] as { devices: string[]; key: string; value: unknown };
		expect(body.key).toBe('customer');
		expect(body.value).toBe('Umbrella');
		expect([...body.devices].sort()).toEqual(['PC1', 'PC2']);
	});
});
