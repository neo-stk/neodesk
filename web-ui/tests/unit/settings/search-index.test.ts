// @vitest-environment node
/**
 * The settings in the search of the top bar (Ctrl K): every setting of the
 * one settings list (search-index.ts) is found, the account's permissions
 * filter it, and German and English find the same setting.
 */
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, test } from 'vitest';
import { SEARCH_INDEX } from '../../../src/lib/settings/search-index.ts';
import { TAB_TERMS, TERMS } from '../../../src/lib/settings/search-terms.ts';
import { BADGE_ROWS, searchSettings, settingEntries } from '../../../src/lib/settings/search.ts';
import { TABS, tabAllowed, isPlace, placeAllowed } from '../../../src/lib/settings/tabs.ts';
import { searchGrouped, MAX_SETTINGS, type SearchSetting } from '#lib/shell/search.ts';
import { menuPlaces } from '#lib/shell/nav-pages.ts';
import type { NavArea } from '../../../src/lib/api/console.ts';
import navAdmin from '../../fixtures/nav-admin.json';

const langDir = path.resolve(__dirname, '../../../../neodesk-server/console/static/files/lang');
type Strings = { [k: string]: string | Strings };
const load = (code: string): Strings =>
	JSON.parse(fs.readFileSync(path.join(langDir, `${code}.json`), 'utf8'));
const lookup = (s: Strings, key: string): string | undefined => {
	let cur: string | Strings | undefined = s;
	for (const p of key.split('.')) cur = typeof cur === 'object' ? cur[p] : undefined;
	return typeof cur === 'string' ? cur : undefined;
};
const en = load('en');
const de = load('de');
const tOf = (s: Strings) => (key: string) => lookup(s, key) ?? lookup(en, key) ?? key;

const everyone = () => true;
const viewer = (p: string) => p === 'device.view';

const find = (query: string, settings: SearchSetting[]) =>
	searchGrouped(query, { pages: [], settings }).results.filter((r) => r.kind === 'setting');

describe('the settings list', () => {
	test('every label, section and hint key has an English and a German text', () => {
		const keys = new Set(SEARCH_INDEX.flatMap(([, , label, section, hints]) => [label, section, ...hints]));
		keys.delete('');
		const missing = [...keys].filter((k) => !lookup(en, k) || !lookup(de, k));
		expect(missing).toEqual([]);
	});

	test('other words belong to a tab or a setting of the list', () => {
		const ids = new Set(SEARCH_INDEX.map((r) => r[1]));
		expect(Object.keys(TERMS).filter((id) => !ids.has(id))).toEqual([]);
		expect(Object.keys(TAB_TERMS).filter((tab) => !isPlace(tab))).toEqual([]);
	});
});

describe('the switches of the "Powered by NeoDesk" badge', () => {
	test('are found only on a server that may hide the badge', () => {
		const t = tOf(en);
		const ids = (canHidePoweredBy: boolean) =>
			settingEntries({ t, can: everyone, admin: true, superAdmin: true, canHidePoweredBy }).map((e) => e.id);
		for (const id of BADGE_ROWS) {
			expect(ids(false)).not.toContain(id);
			expect(ids(true)).toContain(id);
		}
		expect(ids(false)).toContain('branding-mode-choice');
		const ctx = { t, can: everyone, admin: true, superAdmin: true, current: 'brand' as const };
		expect(searchSettings('attribution', ctx).map((h) => h.id)).not.toContain('show-powered');
		expect(searchSettings('attribution', { ...ctx, canHidePoweredBy: true }).map((h) => h.id)).toContain(
			'show-powered'
		);
	});
});

describe('settingEntries', () => {
	test('NeoPBX finds its section under Integrations, for whoever may change the server', () => {
		const ctx = {
			t: tOf(en),
			can: everyone,
			admin: true,
			superAdmin: true,
			current: 'integrations' as const
		};
		expect(searchSettings('NeoPBX', ctx).map((h) => h.id)).toContain('neopbx-section');
		expect(settingEntries(ctx).find((e) => e.id === 'neopbx-section')?.href).toBe(
			'/settings?tab=integrations#neopbx-section'
		);
		expect(settingEntries({ t: tOf(en), can: viewer }).map((e) => e.id)).not.toContain('neopbx-section');
	});

	test('a super admin gets every setting of the list, once', () => {
		const t = tOf(en);
		const entries = settingEntries({
			t,
			can: everyone,
			admin: true,
			superAdmin: true,
			canHidePoweredBy: true
		});
		const expected = new Set(
			SEARCH_INDEX.filter((r) => isPlace(r[0])).map(
				(r) => `${r[0]}#${r[1]}#${t(r[2]).replace(/:$/, '').trim()}`
			)
		);
		expect(entries.length).toBe(expected.size);
		for (const e of entries) expect(expected.has(`${e.place}#${e.id}#${e.label}`)).toBe(true);
	});

	test('each setting says where it lives and links to its element on its tab', () => {
		const entries = settingEntries({ t: tOf(en), can: everyone });
		const host = entries.find((e) => e.id === 'ldap-host');
		expect(host).toMatchObject({
			label: 'Host',
			where: 'Settings, Directory',
			href: '/settings?tab=ldap#ldap-host'
		});
		const name = entries.find((e) => e.id === 'brand-name');
		expect(name?.where).toBe('Settings, Branding, Name and logo');
		expect(name?.href).toBe('/settings?tab=brand#brand-name');
		// General has no ?tab= in its address
		expect(entries.find((e) => e.id === 'public-server-id')?.href).toBe('/settings#public-server-id');
		// Backups live under Backups & updates
		const scheduled = entries.find((e) => e.id === 'scheduled-backup-enabled');
		expect(scheduled?.where).toBe('Backups & updates, Backups, Scheduled backups');
		expect(scheduled?.href).toBe('/server/backups#scheduled-backup-enabled');
		expect(entries.find((e) => e.id === 'backup-retention-input')).toMatchObject({
			label: 'Keep update backups',
			href: '/server/backups#backup-retention-input'
		});
		expect(entries.find((e) => e.id === 'update-channel-panel')?.href).toBe(
			'/server/updates#update-channel-panel'
		);
	});

	test('with the menu, a setting says area, entry and tab where the menu has its page', () => {
		const menuPlace = menuPlaces(navAdmin as NavArea[]);
		const entries = settingEntries({ t: tOf(en), can: everyone, admin: true, superAdmin: true, menuPlace });
		// Joining rules sit under Manage, Install, not under Settings
		expect(entries.find((e) => e.place === 'joining')?.where).toBe(
			'Settings › Device defaults › Joining rules'
		);
		expect(entries.find((e) => e.id === 'ldap-host')?.where).toBe('Settings › Sign-in › Directory');
		expect(entries.find((e) => e.id === 'scheduled-backup-enabled')?.where).toBe(
			'Settings › Backups & updates › Backups › Scheduled backups'
		);
		// An entry with one tab of the same name is said once
		expect(entries.find((e) => e.place === 'recordings')?.where).toMatch(
			/^Settings › Device defaults › Recording(?: › |$)/
		);
		// Your account is not in the menu: its old place stays
		expect(entries.find((e) => e.id === 'new-password')?.where).not.toContain('›');
	});

	test('Log forwarding is found only with server.config and audit.view, as its page needs both', () => {
		const forwarding = (perms: string[]) =>
			settingEntries({ t: tOf(en), can: (p: string) => perms.includes(p) }).filter(
				(e) => e.place === 'audit-forwarding'
			).length;
		expect(forwarding(['server.config'])).toBe(0);
		expect(forwarding(['audit.view'])).toBe(0);
		expect(forwarding(['server.config', 'audit.view'])).toBeGreaterThan(0);
		expect(placeAllowed('audit-forwarding', { can: (p) => p === 'server.config' })).toBe(false);
		expect(
			placeAllowed('audit-forwarding', { can: (p) => p === 'server.config' || p === 'audit.view' })
		).toBe(true);
	});

	test('your password and two-factor sign-in are on Your account, for every account', () => {
		for (const can of [everyone, viewer]) {
			const entries = settingEntries({ t: tOf(en), can });
			expect(entries.find((e) => e.id === 'new-password')).toMatchObject({
				place: 'account',
				where: 'Your account, Password',
				href: '/account#new-password'
			});
			expect(entries.find((e) => e.id === 'two-factor')).toMatchObject({
				place: 'account',
				label: 'Two-factor sign-in',
				where: 'Your account',
				href: '/account#two-factor'
			});
		}
		// Settings › Sign-in keeps what applies to everyone
		expect(
			settingEntries({ t: tOf(en), can: everyone }).find((e) => e.id === 'require-two-factor')?.href
		).toBe('/settings?tab=auth#require-two-factor');
		expect(SEARCH_INDEX.filter((r) => r[0] === 'auth' && /password|totp/.test(r[1]))).toEqual([]);
	});

	test('no setting the account cannot see: tabs it may not open and rows that need a permission', () => {
		const entries = settingEntries({ t: tOf(en), can: viewer });
		expect(entries.length).toBeGreaterThan(0);
		for (const e of entries) {
			expect(placeAllowed(e.place, { can: viewer })).toBe(true);
			const row = SEARCH_INDEX.find((r) => r[0] === e.place && r[1] === e.id);
			expect(row?.[5]).toBe('');
		}
		const ids = entries.map((e) => e.id);
		expect(ids).toContain('new-password');
		expect(ids).not.toContain('ldap-host');
		expect(ids).not.toContain('email-smtp-host');
		expect(ids).not.toContain('branding-profiles');
		// The client app's branding needs branding.edit
		expect(ids).not.toContain('client-app-support');
		// A viewer opens no tab of Settings: every entry it finds is on a page
		// of its own (Your account), none on a Settings tab
		expect(TABS.filter((x) => tabAllowed(x, { can: viewer }))).toEqual([]);
		expect(entries.filter((e) => (TABS as readonly string[]).includes(e.place))).toEqual([]);
		expect(new Set(entries.map((e) => e.place))).toEqual(new Set(['account']));
		// An admin role without server.config finds General's server information there
		const admin = settingEntries({ t: tOf(en), can: viewer, admin: true });
		expect(admin.some((e) => e.place === 'general')).toBe(true);
	});

	test('policy settings are found by the admin roles only, on the Policies page (task 5: "sound")', () => {
		const t = tOf(en);
		const admin = settingEntries({ t, can: viewer, admin: true });
		const sound = find('sound', admin);
		expect(sound.map((r) => r.href)).toContain('/policies#pol-features-allow-audio');
		const audio = admin.find((e) => e.id === 'pol-features-allow-audio');
		expect(audio).toMatchObject({
			label: 'Allow sound from the device',
			where: 'Policies & security, Policies, Features'
		});
		expect(find('audio', admin).length).toBeGreaterThan(0);
		expect(find('ton', settingEntries({ t: tOf(de), can: viewer, admin: true })).length).toBeGreaterThan(0);
		// Not for an operator, even with every permission
		expect(settingEntries({ t, can: everyone }).some((e) => e.place === 'policies')).toBe(false);
		expect(placeAllowed('policies', { can: everyone })).toBe(false);
		expect(placeAllowed('policies', { can: viewer, admin: true })).toBe(true);
		expect(placeAllowed('permissions', { can: viewer, admin: true })).toBe(false);
		expect(placeAllowed('permissions', { can: viewer, superAdmin: true })).toBe(true);
	});

	test('a search for a setting it may not see finds nothing', () => {
		expect(find('ldap', settingEntries({ t: tOf(en), can: viewer }))).toEqual([]);
		expect(find('ldap', settingEntries({ t: tOf(en), can: everyone })).length).toBeGreaterThan(0);
	});
});

describe('English and German find the same setting', () => {
	const inEn = settingEntries({ t: tOf(en), can: everyone });
	const inDe = settingEntries({ t: tOf(de), can: everyone });
	const first = (q: string, list: SearchSetting[]) => find(q, list)[0]?.id;

	test.each([
		['time zone', 'zeitzone', 'time-server-timezone'],
		['new password', 'neues passwort', 'new-password'],
		['require two-factor', 'zwei-faktor verlangen', 'require-two-factor'],
		['smtp', 'mailserver', 'email-smtp-host'],
		['application name', 'anwendungsname', 'brand-name'],
		['update channel', 'update-kanal', 'update-channel-panel'],
		['scheduled backups', 'geplante sicherungen', 'scheduled-backup-panel'],
		['relay server', 'relay-server', 'public-relay-server'],
		['backup every night', 'sicherung nachts', 'scheduled-backup-time']
	])('"%s" in English and "%s" in German', (qEn, qDe, id) => {
		expect(first(qEn, inEn)).toBe(id);
		expect(first(qDe, inDe)).toBe(id);
	});

	test('the other language works too, whatever the console shows', () => {
		expect(find('zeitzone', inEn).map((r) => r.id)).toContain('time-server-timezone');
		expect(find('timezone', inDe).map((r) => r.id)).toContain('time-server-timezone');
		expect(find('2fa', inDe).map((r) => r.id)).toContain('two-factor');
		expect(find('dunkel', inEn).map((r) => r.id)).toContain('theme-mode-selector');
	});

	test('accents do not matter: "andern" finds "ändern"', () => {
		expect(find('passwort andern', inDe).map((r) => r.id)).toContain('new-password');
	});

	test('the list shows at most eight settings and counts them all', () => {
		const { results, totals } = searchGrouped('ldap', { pages: [], settings: inEn });
		expect(results.filter((r) => r.kind === 'setting')).toHaveLength(MAX_SETTINGS);
		expect(totals.setting).toBeGreaterThan(MAX_SETTINGS);
	});
});

describe('permissions on Roles and permissions', () => {
	const supers = settingEntries({ t: tOf(en), can: everyone, superAdmin: true });

	test('"delete devices" finds the permission and opens its row, for super admins only', () => {
		expect(find('delete devices', supers).map((r) => r.id)).toContain('perm-device-delete');
		expect(supers.find((e) => e.id === 'perm-device-delete')).toMatchObject({
			place: 'permissions',
			label: 'Delete devices',
			where: 'People, Roles, See and manage devices',
			href: '/permissions#perm-device-delete'
		});
		// Every other account: the page is for super admins
		expect(settingEntries({ t: tOf(en), can: everyone }).some((e) => e.place === 'permissions')).toBe(false);
	});

	test('found by its sentence, its key and in German', () => {
		expect(find('api keys', supers).map((r) => r.id)).toContain('perm-server-keys');
		expect(find('device.delete', supers).map((r) => r.id)).toContain('perm-device-delete');
		const inDe = settingEntries({ t: tOf(de), can: everyone, superAdmin: true });
		expect(find('geräte löschen', inDe).map((r) => r.id)).toContain('perm-device-delete');
	});
});
