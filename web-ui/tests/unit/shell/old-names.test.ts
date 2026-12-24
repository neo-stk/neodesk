// @vitest-environment node
/**
 * Everyone who knew the console before the three areas finds each page by
 * its old name: every name of the 52 pages of the old menu, and of the
 * tabs of the pages the new menu splits, finds its tab in the search
 * (Ctrl K). The navigation is the one the server sends a super admin
 * (console/access TestWebNavFixturesAreTheServersNav keeps it equal).
 */
import { describe, expect, test } from 'vitest';
import type { NavArea } from '../../../src/lib/api/console.ts';
import { searchPages } from '#lib/shell/nav-model.ts';
import { kitNav } from '#lib/shell/nav-pages.ts';
import { searchGrouped, words } from '#lib/shell/search.ts';
import adminNav from '../../fixtures/nav-admin.json';

const nav = adminNav as NavArea[];
const pages = searchPages(kitNav(nav));
const hrefOf = new Map(
	nav.flatMap((a) => a.entries.flatMap((e) => e.tabs.map((t) => [t.page, t.href] as const)))
);

// Old name, then the page keys of the new menu it may lead to
const OLD_NAMES: [string, string[]][] = [
	['Overview', ['dashboard']],
	['All devices', ['devices']],
	['Join requests', ['registrations']],
	['Add computers', ['devices-add:invites']],
	['Remote sessions', ['remote']],
	['Inventory', ['inventory']],
	['Network monitoring', ['network']],
	['Sites', ['sites']],
	['Address books', ['address-books']],
	['Fleet tasks', ['fleet']],
	['IoT devices', ['cdap']],
	['Help requests', ['help-requests']],
	['Feedback', ['quick-support-feedback']],
	['Tickets', ['tickets']],
	['Chat', ['chat']],
	['Network tools', ['toolkit']],
	['Users', ['users']],
	['Organizations', ['organizations']],
	['Roles and permissions', ['permissions']],
	['Audit log', ['security-audit:audit']],
	['Security checks', ['security-checks']],
	['App usage', ['activity']],
	['Recordings', ['recordings', 'settings:recordings']],
	['Reports', ['reports', 'billing:reports']],
	['Billing', ['billing:packages']],
	['Policies', ['policies']],
	['Alerts and automation', ['automation']],
	['USB and drive access', ['resource-control']],
	['Data loss prevention', ['dataguard']],
	['Device identity', ['attestation']],
	['Server status', ['server-management:overview']],
	['Relay servers', ['scaling']],
	['Backups', ['server-backups']],
	['Updates', ['server-updates']],
	['Configuration files', ['server-config-files']],
	['Capacity test', ['server-attestation']],
	['General', ['settings:general']],
	['Sign-in', ['settings:auth']],
	['Directory (LDAP)', ['settings:ldap']],
	['Single sign-on', ['settings:sso']],
	['Joining', ['settings:joining']],
	['Appearance', ['settings:branding']],
	['Branding', ['settings:brand']],
	['Email', ['settings:email']],
	['Time', ['settings:time']],
	['MeshCentral', ['settings:meshcentral']],
	['Quick support', ['settings:quicksupport']],
	['Integrations', ['settings:integrations']],
	['Device fields', ['settings:device-fields']],
	['Translations', ['languages']],
	['Flow builder', ['cdap-studio']],
	// The tabs of the pages the new menu splits
	['Invites and install links', ['devices-add:invites']],
	['Device tokens', ['devices-add:tokens']],
	['Pairing codes', ['devices-add:tokens']],
	['NeoDesk Companion', ['devices-add:companion']],
	['Silent install', ['devices-add:invites']],
	['Server', ['devices-add:server', 'settings:general']],
	['Manual setup', ['devices-add:manual']],
	['Server events', ['security-audit:events']],
	['Forwarding', ['security-audit:forwarding']],
	['Packages', ['billing:packages']],
	['Sessions', ['billing:sessions', 'remote']]
];

describe('the old menu names', () => {
	test('the list holds the 52 pages of the old menu and the split pages tabs', () => {
		// 51 names for the 52 pages (two were called Recordings), 11 tabs
		expect(OLD_NAMES).toHaveLength(62);
	});

	test.each(OLD_NAMES)('"%s" finds its tab', (name, keys) => {
		const found = searchGrouped(name, { pages }).results.filter((r) => r.kind === 'page');
		const hrefs = keys.map((k) => hrefOf.get(k));
		expect(hrefs.every(Boolean), `${keys.join(', ')} in the menu`).toBe(true);
		expect(
			found.some((r) => hrefs.includes(r.href)),
			`${name}: ${found.map((r) => r.title).join(', ') || 'nothing'}`
		).toBe(true);
	});
});

test('typed words lose the punctuation around them, not inside them', () => {
	expect(words('Directory (LDAP)')).toEqual(['directory', 'ldap']);
	expect(words('"Sign-in", 900.100.001 lea@example.com')).toEqual([
		'sign-in',
		'900.100.001',
		'lea@example.com'
	]);
	expect(words(' -- ')).toEqual([]);
});
