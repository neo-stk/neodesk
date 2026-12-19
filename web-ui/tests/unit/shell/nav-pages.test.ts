import { describe, expect, test } from 'vitest';
import adminNav from '../../fixtures/nav-admin.json';
import viewerNav from '../../fixtures/nav-viewer.json';
import type { NavArea } from '../../../src/lib/api/console.ts';
import { searchPages } from '#lib/shell/nav-model.ts';
import {
	allNavPages,
	documentTitle,
	isDetailPath,
	kitMatch,
	kitNav,
	pageHeadingOf,
	pageKey,
	showsEntryHead
} from '#lib/shell/nav-pages.ts';

const admin = adminNav as NavArea[];
const viewer = viewerNav as NavArea[];
/** An account that manages joining and approves nothing: Install with Quick setup, Tokens & codes and Manual setup */
const joinManager: NavArea[] = admin
	.filter((a) => a.id === 'manage')
	.map((a) => ({
		...a,
		entries: a.entries
			.filter((e) => e.id === 'install')
			.map((e) => ({
				...e,
				href: '/devices/add?tab=invites',
				tabs: e.tabs.filter((t) =>
					['devices-add:invites', 'devices-add:tokens', 'devices-add:manual'].includes(t.page)
				)
			}))
	}));

describe('pageKey (all current routes and redirecting old addresses)', () => {
	test.each([
		['/', '', 'dashboard'],
		['/', '?activateAgent=1', 'devices-add:tokens'],
		['/devices', '?open=900100001', 'devices'],
		['/devices/900100001', '', 'devices'],
		['/registrations', '', 'registrations'],
		['/address-books', '', 'address-books'],
		['/sites', '', 'sites'],
		['/help-requests', '', 'help-requests'],
		['/help-requests/feedback', '', 'quick-support-feedback'],
		['/tickets', '', 'tickets'],
		['/chat', '', 'chat'],
		['/remote/sessions', '', 'remote'],
		['/remote/session/900100001', '', 'remote'],
		['/recordings', '', 'recordings'],
		// Install tabs & old redirect addresses
		['/devices/add', '', 'devices-add'],
		['/devices/add', '?tab=invites', 'devices-add:invites'],
		['/devices/add', '?tab=tokens', 'devices-add:tokens'],
		['/devices/add', '?tab=pairing', 'devices-add:tokens'],
		['/devices/add', '?tab=companion', 'devices-add:companion'],
		['/devices/add', '?tab=agents', 'devices-add:companion'],
		['/devices/add', '?tab=silent-install', 'devices-add:invites'],
		['/devices/add', '?tab=receiver', 'devices-add:invites'],
		['/devices/add', '?tab=server', 'devices-add:server'],
		['/devices/add', '?tab=manual', 'devices-add:manual'],
		['/keys', '', 'devices-add:manual'],
		['/tokens', '', 'devices-add:tokens'],
		['/pairing', '', 'devices-add:tokens'],
		['/agents', '', 'devices-add:companion'],
		['/generator', '', 'devices-add:companion'],
		// People, rules, monitoring
		['/users', '', 'users'],
		['/users/7', '', 'users'],
		['/organizations', '', 'organizations'],
		['/organizations/2', '', 'organizations'],
		['/permissions', '', 'permissions'],
		['/policies', '', 'policies'],
		['/automation', '', 'automation'],
		['/resource-control', '', 'resource-control'],
		['/dataguard', '', 'dataguard'],
		['/attestation', '', 'attestation'],
		['/fleet', '', 'fleet'],
		['/inventory', '', 'inventory'],
		['/network', '', 'network'],
		['/toolkit', '', 'toolkit'],
		['/security-checks', '', 'security-checks'],
		['/security-checks', '?tab=hardening', 'security-checks'],
		['/activity', '', 'activity'],
		// Reports, audit log & old audit redirects
		['/reports', '', 'reports'],
		['/security-audit', '', 'security-audit:audit'],
		['/security-audit', '?tab=audit', 'security-audit:audit'],
		['/security-audit', '?tab=events', 'security-audit:events'],
		['/security-audit', '?tab=forwarding', 'security-audit:forwarding'],
		['/security-audit', '?tab=overview', 'security-checks'],
		['/security-audit', '?tab=hardening', 'security-checks'],
		['/security-audit', '?tab=vulnerabilities', 'security-checks'],
		['/security-audit', '?tab=sessions', 'account'],
		// Billing & old commercialization redirect
		['/billing', '', 'billing:packages'],
		['/billing', '?tab=packages', 'billing:packages'],
		['/billing', '?tab=sessions', 'billing:sessions'],
		['/billing', '?tab=reports', 'billing:reports'],
		['/commercialization', '', 'billing:packages'],
		['/commercialization', '?tab=sessions', 'billing:sessions'],
		['/commercialization', '?tab=reports', 'billing:reports'],
		// Settings, server pages & old redirects
		['/settings', '', 'settings:general'],
		['/settings', '?tab=auth', 'settings:auth'],
		['/settings', '?tab=ldap', 'settings:ldap'],
		['/settings', '?tab=sso', 'settings:sso'],
		['/settings', '?tab=joining', 'settings:joining'],
		['/settings', '?tab=brand', 'settings:brand'],
		['/settings', '?tab=branding', 'settings:branding'],
		['/settings', '?tab=email', 'settings:email'],
		['/settings', '?tab=time', 'settings:time'],
		['/settings', '?tab=meshcentral', 'settings:meshcentral'],
		['/settings', '?tab=quicksupport', 'settings:quicksupport'],
		['/settings', '?tab=recordings', 'settings:recordings'],
		['/settings', '?tab=integrations', 'settings:integrations'],
		['/settings', '?tab=device-fields', 'settings:device-fields'],
		['/settings', '?tab=backup', 'server-backups'],
		['/settings', '?tab=updates', 'server-updates'],
		['/settings', '?tab=advanced', 'server-config-files'],
		['/client-branding', '', 'settings:brand'],
		['/settings/wazuh', '', 'settings:wazuh'],
		['/settings/wazuh/alerts', '', 'settings:wazuh'],
		['/server-management', '', 'server-management:overview'],
		['/server-management', '?tab=files', 'server-management:overview'],
		['/server-management', '?tab=services', 'server-management:overview'],
		['/server/backups', '', 'server-backups'],
		['/server/updates', '', 'server-updates'],
		['/server/config-files', '?x=1', 'server-config-files'],
		['/server-attestation', '', 'server-attestation'],
		['/scaling', '', 'scaling'],
		['/languages', '', 'languages'],
		['/cdap', '', 'cdap'],
		['/cdap/devices/1', '', 'cdap'],
		['/cdap-studio', '', 'cdap-studio'],
		['/api-tokens', '', 'account']
	])('%s%s -> %s', (path, search, key) => {
		expect(pageKey(path, search)).toBe(key);
	});
});

describe('isDetailPath', () => {
	test('marks detail and sub-pages while leaving top-level tab routes alone', () => {
		expect(isDetailPath('/users/42')).toBe(true);
		expect(isDetailPath('/organizations/3')).toBe(true);
		expect(isDetailPath('/cdap/devices/dev-1')).toBe(true);
		expect(isDetailPath('/remote/session/900100001')).toBe(true);
		expect(isDetailPath('/authorize-device/abc')).toBe(true);
		expect(isDetailPath('/settings/wazuh/alerts')).toBe(true);
		// An organization's policies keep their own heading ("Policies: Fernhill IT")
		expect(isDetailPath('/policies/org-1')).toBe(true);

		expect(isDetailPath('/devices/add')).toBe(false);
		expect(isDetailPath('/help-requests/feedback')).toBe(false);
		expect(isDetailPath('/remote/sessions')).toBe(false);
		expect(isDetailPath('/server/backups')).toBe(false);
		expect(isDetailPath('/settings/wazuh')).toBe(false);
		expect(isDetailPath('/users')).toBe(false);
		expect(isDetailPath('/policies')).toBe(false);
		// The device list's other address is the list, not a device
		expect(isDetailPath('/cdap/devices')).toBe(false);
	});
});

/** The area, entry and tab of an address, as the frame finds them, and whether the entry head shows */
function at(nav: NavArea[], path: string, search = '') {
	const m = kitMatch(kitNav(nav), path, new URLSearchParams(search));
	return { ...m, head: showsEntryHead(m, isDetailPath(path)) };
}

describe('kitNav and kitMatch', () => {
	test('find area, entry and tab across Support, Manage and Settings', () => {
		const m = at(admin, '/settings', '?tab=ldap');
		expect(m.area?.id).toBe('settings');
		expect(m.entry?.id).toBe('signin');
		expect(m.tab?.href).toBe('/settings?tab=ldap');
		expect(m.head).toBe(true);
		expect(kitNav(admin).map((a) => a.id)).toEqual(['support', 'manage', 'settings']);
	});

	test('an area opens on its first entry, a tab is named by its page key', () => {
		const nav = kitNav(admin);
		const support = nav.find((a) => a.id === 'support')!;
		expect(support.href).toBe(support.entries[0]!.href);
		expect(support.icon).toBe('support_agent');
		const devices = support.entries.find((e) => e.id === 'devices')!;
		expect(devices.tabs.map((t) => t.id)).toContain('registrations');
		// The same navigation gives the same model, so the frame does not redraw
		expect(kitNav(admin)).toBe(nav);
	});

	test('bare /devices/add marks the first visible Install tab for each role', () => {
		const a = at(admin, '/devices/add');
		expect([a.area?.id, a.entry?.id, a.tab?.id]).toEqual(['manage', 'install', 'devices-add:invites']);
		const m = at(joinManager, '/devices/add');
		expect([m.area?.id, m.entry?.id, m.tab?.id]).toEqual(['manage', 'install', 'devices-add:invites']);
	});

	test('an Install tab the account lacks marks its first tab, as the page opens it', () => {
		const m = at(joinManager, '/devices/add', '?tab=server');
		expect(m.entry?.id).toBe('install');
		expect(m.tab?.id).toBe('devices-add:invites');
		expect(m.head).toBe(true);
		// An admin has the tab: it stays the open one
		expect(at(admin, '/devices/add', '?tab=server').tab?.id).toBe('devices-add:server');
	});

	test('an old address that redirects finds its new place at once', () => {
		const m = at(admin, '/devices/add', '?tab=agents');
		expect(m.tab?.id).toBe('devices-add:companion');
	});

	test('single-tab entries whose tab matches the entry name show no entry head', () => {
		for (const path of ['/', '/chat']) {
			const [p = '', q = ''] = path.split('?');
			const m = at(admin, p, q);
			expect(m.entry).not.toBeNull();
			expect(m.head).toBe(false);
		}
	});

	test('detail pages keep their parent marked but show no entry head', () => {
		const m = at(admin, '/users/7');
		expect([m.area?.id, m.entry?.id, m.tab?.id]).toEqual(['manage', 'people', 'users']);
		expect(m.head).toBe(false);
	});

	test('a page outside the navigation marks nothing', () => {
		const m = at(admin, '/account');
		expect([m.area, m.entry, m.tab]).toEqual([null, null, null]);
		expect(m.head).toBe(false);
	});
});

describe('documentTitle', () => {
	const title = (key: string, isDetail = false, own: string | null = null) => {
		const nav = kitNav(admin);
		const entry = nav.flatMap((a) => a.entries).find((e) => e.tabs.some((t) => t.id === key)) ?? null;
		const tab = entry?.tabs.find((t) => t.id === key) ?? null;
		return documentTitle({ entry, tab }, isDetail, own, 'NeoDesk');
	};
	test('names tab and entry, deduplicates identical names, and uses the page title for detail pages', () => {
		expect(title('devices')).toBe('All devices - Devices - NeoDesk');
		expect(title('dashboard')).toBe('Home - NeoDesk');
		expect(title('chat')).toBe('Chat - NeoDesk');
		expect(title('settings:ldap')).toBe('Directory - Sign-in - NeoDesk');
		expect(title('users', true, 'Clara Becker')).toBe('Clara Becker - NeoDesk');
		expect(title('account', false, 'Your account')).toBe('Your account - NeoDesk');
	});
});

describe('searchPages and allNavPages', () => {
	test('the search finds every tab with its area and entry as its place', () => {
		const pages = searchPages(kitNav(admin));
		expect(pages.find((p) => p.href === '/settings?tab=auth')).toMatchObject({
			text: 'Sign-in',
			section: 'Settings',
			keywords: expect.stringContaining('2fa')
		});
		expect(pages.find((p) => p.href === '/registrations')).toMatchObject({
			text: 'Waiting to join',
			section: 'Support',
			group: 'Devices',
			keywords: expect.stringContaining('join requests')
		});
		expect(allNavPages(admin).has('server-management:overview')).toBe(true);
		expect(allNavPages(viewer).has('server-management:overview')).toBe(false);
	});
});

describe('pageHeadingOf', () => {
	test("is the page's own first h1, not the shell's entry title", () => {
		const main = document.createElement('main');
		main.innerHTML = `<div class="shell-entry-head"><h1>Reports and log</h1></div>
			<div class="page"><div class="page-head"><h1>  Log
			forwarding </h1></div></div>`;
		expect(pageHeadingOf(main)).toBe('Log forwarding');
		main.innerHTML = '<div class="shell-entry-head"><h1>Server</h1></div>';
		expect(pageHeadingOf(main)).toBe('');
		expect(pageHeadingOf(null)).toBe('');
	});
});
