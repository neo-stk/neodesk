/**
 * What NeoDesk's search finds through the kit's search dialog
 * (shell/frame-sources.ts): the pages of the server's navigation by their
 * names, keywords and earlier names; devices and people from the lists
 * this account may read; settings of the Settings index this account may
 * see; things to do, run by NeoDesk. The dialog itself (keys, focus,
 * recent searches) is the kit's and tested there.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import enStrings from '../../../../neodesk-server/console/static/files/lang/en.json';
import adminNav from '../../fixtures/nav-admin.json';
import type { NavArea } from '../../../src/lib/api/console.ts';
import { searchPages } from '#lib/shell/nav-model.ts';
import { searchAll } from '#lib/shell/search.ts';
import { kitNav } from '#lib/shell/nav-pages.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
const goto = vi.fn().mockResolvedValue(undefined);
vi.mock('$app/navigation', () => ({ goto: (...a: unknown[]) => goto(...a) }));
const DEVICES = [
	{
		id: '900100001',
		hostname: 'demo-reception-01',
		platform: 'Windows 11 Pro',
		online: true,
		tags: ['office']
	},
	{ id: '900100002', hostname: 'büro-pc', note: 'Printer on floor 2', online: false },
	{ id: '900100003', display_name: 'Lager', hostname: 'lager-01', banned: true, tags: 'warehouse, scanner' }
];
const listDevices = vi.fn().mockResolvedValue(DEVICES);
vi.mock('#lib/api/devices.ts', () => ({ listDevices: () => listDevices() }));
const runAction = vi.fn();
vi.mock('#lib/shell/run-action.ts', () => ({ runAction: (...a: unknown[]) => runAction(...a) }));
const listUsersForSearch = vi
	.fn()
	.mockResolvedValue([{ username: 'demo_viewer', email: 'viewer@example.com', role: 'viewer' }]);
vi.mock('#lib/shell/api.ts', () => ({ listUsersForSearch: () => listUsersForSearch() }));

const pages = searchPages(kitNav(adminNav as NavArea[]));

describe('pages', () => {
	test('found by their new names, keywords and earlier names, with area and entry as place', () => {
		const titles = (q: string) => searchAll(q, { pages }).map((r) => r.title);
		expect(titles('2fa')).toEqual(['Sign-in']);
		expect(titles('dlp')).toEqual(['Data protection']);
		expect(titles('systemd')).toEqual(['Status']);
		expect(titles('join requests')).toEqual(['Waiting to join']);
		expect(titles('fleet')).toEqual(['Scheduled tasks']);
		expect(searchAll('join requests', { pages })[0]?.sub).toBe('Support › Devices');
		expect(searchAll('fleet', { pages })[0]?.sub).toBe('Manage › Automation');
		expect(searchAll('systemd', { pages })[0]?.sub).toBe('Settings › Server');
		expect(searchAll('backup schedule', { pages }).map((r) => r.title)).toEqual(['Backups']);
	});
});

describe('devices, people, settings and things to do', () => {
	beforeEach(async () => {
		const { session } = await import('#lib/state/session.svelte.ts');
		const { i18n } = await import('#lib/i18n/i18n.svelte.ts');
		const { resetSearchLists } = await import('#lib/shell/frame-sources.ts');
		resetSearchLists();
		session.nav = adminNav as NavArea[];
		session.permissions = ['device.view', 'user.view', 'server.config'];
		session.user = { id: 7, username: 'e2e_admin', role: 'admin' } as typeof session.user;
		i18n.strings = enStrings;
		goto.mockClear();
		runAction.mockClear();
		listDevices.mockClear();
		localStorage.clear();
		Element.prototype.scrollIntoView = vi.fn();
	});
	afterEach(async () => {
		cleanup();
		const { session } = await import('#lib/state/session.svelte.ts');
		const { i18n } = await import('#lib/i18n/i18n.svelte.ts');
		session.user = null;
		session.permissions = [];
		i18n.strings = {};
	});

	test('devices match ID, names, tags and note, with their state, and link to the device', async () => {
		const { findRecords } = await import('#lib/shell/frame-sources.ts');
		const floor = await findRecords('floor', 8);
		expect(floor.items).toEqual([
			expect.objectContaining({
				title: 'büro-pc',
				code: '900100002',
				sub: 'Offline',
				href: '/devices?search=900100002&open=900100002'
			})
		]);
		expect((await findRecords('BURO', 8)).items.map((r) => r.code)).toEqual(['900100002']);
		expect((await findRecords('scanner', 8)).items[0]).toMatchObject({ title: 'Lager', sub: 'Banned' });
		expect((await findRecords('office', 8)).items[0]).toMatchObject({ sub: 'Windows 11 Pro, Online' });
		// The list is read once for a minute of searches
		expect(listDevices).toHaveBeenCalledTimes(1);
	});

	test('a list that failed to load is asked for again at the next search, the other one is kept', async () => {
		const { findRecords } = await import('#lib/shell/frame-sources.ts');
		listUsersForSearch.mockClear();
		listDevices.mockRejectedValueOnce(new Error('offline'));
		expect((await findRecords('office', 8)).items).toEqual([]);
		expect((await findRecords('office', 8)).items.map((r) => r.code)).toEqual(['900100001']);
		expect(listUsersForSearch).toHaveBeenCalledTimes(1);
	});

	test('people match name, email and role', async () => {
		const { findRecords } = await import('#lib/shell/frame-sources.ts');
		expect((await findRecords('example viewer', 8)).items).toEqual([
			expect.objectContaining({ title: 'demo_viewer', href: '/users?search=demo_viewer' })
		]);
	});

	test('devices and people are sorted alphabetically by title', async () => {
		const { findRecords, resetSearchLists } = await import('#lib/shell/frame-sources.ts');
		listDevices.mockResolvedValueOnce([
			{ id: '200', hostname: 'zeta-pc', online: true },
			{ id: '100', hostname: 'Alpha-PC', online: true },
			{ id: '050', hostname: 'alpha-pc', online: false }
		]);
		listUsersForSearch.mockResolvedValueOnce([
			{ username: 'zoe', email: 'z@example.com', role: 'viewer' },
			{ username: 'alice', email: 'a@example.com', role: 'viewer' }
		]);
		resetSearchLists();
		const res = await findRecords('', 8);
		expect(res.items.map((r) => r.title + (r.code ? `:${r.code}` : ''))).toEqual([
			'alpha-pc:050',
			'Alpha-PC:100',
			'zeta-pc:200',
			'alice',
			'zoe'
		]);
	});

	test('no lists without the permission to read them', async () => {
		const { session } = await import('#lib/state/session.svelte.ts');
		const { findRecords } = await import('#lib/shell/frame-sources.ts');
		session.permissions = [];
		expect((await findRecords('office', 8)).items).toEqual([]);
		expect(listDevices).not.toHaveBeenCalled();
	});

	async function dialog() {
		const SearchDialog = (await import('#lib/shell/SearchDialog.svelte')).default;
		const { searchSources } = await import('#lib/shell/frame-sources.ts');
		render(SearchDialog, { open: true, ...searchSources() });
		const user = userEvent.setup();
		await screen.findByRole('combobox');
		return user;
	}

	test('finds a setting by another word and opens it on its tab', async () => {
		const user = await dialog();
		await user.keyboard('zeitzone');
		const group = screen.getByRole('group', { name: /^Settings/ });
		const option = within(group).getByRole('option', { name: /Time zone/ });
		expect(option).toHaveTextContent('Settings › Server › Time');
		await user.click(option);
		expect(goto).toHaveBeenCalledWith('/app/settings?tab=time#time-server-timezone');
	});

	test('no setting the account cannot see', async () => {
		const { session } = await import('#lib/state/session.svelte.ts');
		session.permissions = ['device.view'];
		const user = await dialog();
		await user.keyboard('ldap');
		expect(screen.queryByRole('group', { name: /^Settings/ })).toBeNull();
	});

	test('things to do run from the list', async () => {
		const user = await dialog();
		await user.keyboard('abmelden');
		await user.keyboard('{Enter}');
		expect(runAction).toHaveBeenCalledWith('sign-out');
		expect(screen.queryByRole('dialog')).toBeNull();
	});
});
