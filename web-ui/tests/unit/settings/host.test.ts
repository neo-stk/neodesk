// @vitest-environment node
/**
 * The settings page host without a DOM: tabs in the URL, old links, the
 * search across tabs (lib/settings/tabs.ts, search.ts, search-index.ts).
 */
import { SEARCH_INDEX, TAB_IDS, type IndexRow } from '#lib/settings/search-index.ts';
import { MAX_HITS, searchSettings, visibleRows } from '#lib/settings/search.ts';
import {
	ADMIN_TABS,
	TABS,
	decodeHash,
	hashTab,
	parseTab,
	tabAllowed,
	anyTabAllowed,
	tabDescKey,
	placeHref,
	placeOfId,
	tabSearch
} from '#lib/settings/tabs.ts';

describe('settings tabs in the URL', () => {
	test('?tab= picks the tab, any case; anything else is General', () => {
		expect(parseTab('branding')).toBe('branding');
		expect(parseTab('AUTH')).toBe('auth');
		expect(parseTab('nope')).toBe('general');
		expect(parseTab('')).toBe('general');
		expect(parseTab(null)).toBe('general');
		expect(parseTab('__proto__')).toBe('general');
	});

	test('the server-wide tabs need server.config; General, Appearance and Branding are for everyone', () => {
		// Sign-in keeps only what applies to everyone: your own part is on Your account
		expect([...ADMIN_TABS].sort()).toEqual([
			'auth',
			'email',
			'integrations',
			'joining',
			'ldap',
			'meshcentral',
			'quicksupport',
			'sso',
			'time'
		]);
		const only =
			(...permissions: string[]) =>
			(p: string) =>
				permissions.includes(p);
		for (const tab of TABS) expect(tabAllowed(tab, { can: () => true, admin: true })).toBe(true);
		for (const tab of TABS.filter((x) => x !== 'device-fields'))
			expect(tabAllowed(tab, { can: only('server.config') })).toBe(true);
		// The default technician and viewer get no tab, the guest issuer neither
		const technician = only(
			'device.view',
			'device.connect',
			'device.edit',
			'device.fields_edit',
			'billing.reports'
		);
		const viewer = only('device.view', 'audit.view', 'metrics.view', 'chat.support', 'chat.team');
		for (const can of [technician, viewer, only('device.view', 'guest.create')]) {
			for (const tab of TABS) expect(tabAllowed(tab, { can })).toBe(false);
			expect(anyTabAllowed({ can })).toBe(false);
		}
		// General shows the server information to the admin roles
		expect(tabAllowed('general', { can: only(), admin: true })).toBe(true);
		expect(tabAllowed('auth', { can: only(), admin: true })).toBe(false);
		// Appearance and Branding with branding.edit, Recordings with recording.manage
		for (const tab of ['branding', 'brand'] as const)
			expect(tabAllowed(tab, { can: only('branding.edit') })).toBe(true);
		expect(tabAllowed('recordings', { can: only('recording.manage') })).toBe(true);
		expect(tabAllowed('general', { can: only('branding.edit', 'recording.manage') })).toBe(false);
		// Defining device fields: device.fields_edit with an admin role or server.config
		expect(tabAllowed('device-fields', { can: only('device.fields_edit'), admin: true })).toBe(true);
		expect(tabAllowed('device-fields', { can: only('device.fields_edit', 'server.config') })).toBe(true);
		expect(tabAllowed('device-fields', { can: only('device.fields_edit') })).toBe(false);
		// An organization's admin with wazuh.manage: Integrations only (its Wazuh section),
		// and the search finds the Wazuh section and nothing else of that tab
		const wazuh = only('wazuh.manage');
		for (const tab of TABS) expect(tabAllowed(tab, { can: wazuh })).toBe(tab === 'integrations');
		const integrations = visibleRows(wazuh)
			.filter((r) => r[0] === 'integrations')
			.map((r) => r[1]);
		expect(integrations).toEqual(['wazuh-section']);
		expect(tabAllowed('device-fields', { can: only('server.config'), admin: true })).toBe(false);
		expect(anyTabAllowed({ can: only(), admin: true })).toBe(true);
	});

	test('General has no ?tab=, the others keep the old names', () => {
		expect(tabSearch('general')).toBe('');
		expect(tabSearch('branding')).toBe('?tab=branding');
		expect(tabSearch('general', new URLSearchParams('tab=auth&x=1'))).toBe('?x=1');
	});

	test('General and Sign-in say less to people who cannot change the server', () => {
		expect(tabDescKey('general', true)).toBe('settings.page.general_desc');
		expect(tabDescKey('general', false)).toBe('settings.page.general_desc_viewer');
		expect(tabDescKey('auth', false)).toBe('settings.page.auth_desc_viewer');
		// The sign-in rules only: your own password is on Your account
		expect(tabDescKey('auth', true)).toBe('settings.page.auth_rules_desc');
		expect(tabDescKey('branding', false)).toBe('settings.page.branding_desc');
		// Integrations keeps its strings under its own prefix
		expect(tabDescKey('integrations', true)).toBe('integrations.description');
	});
});

describe('old links into settings', () => {
	test('#<tab> and #server are tabs; an element id is not', () => {
		expect(hashTab('#branding')).toBe('branding');
		expect(hashTab('#server')).toBe('general');
		expect(hashTab('#public-endpoints')).toBeNull();
		expect(hashTab('')).toBeNull();
	});

	test('a broken escape in the hash is kept as it is', () => {
		expect(decodeHash('#a%20b')).toBe('a b');
		expect(decodeHash('#%E0%A4%A')).toBe('%E0%A4%A');
	});

	test('an element id leads to the tab or the page that holds it', () => {
		// Links the old console has: dashboard, keys and scaling point at General
		expect(placeOfId('public-endpoints')).toBe('general');
		// Your password and two-factor sign-in are on Your account
		expect(placeOfId('current-password')).toBe('account');
		expect(placeOfId('two-factor')).toBe('account');
		expect(placeOfId('account-password')).toBeNull();
		expect(placeHref('account', 'new-password')).toBe('/account#new-password');
		// Sign-in split into Sign-in, Directory (LDAP), Single sign-on and Joining; MeshCentral left General
		expect(placeOfId('ldap-host')).toBe('ldap');
		expect(placeOfId('auth-panel-oidc')).toBe('sso');
		expect(placeOfId('oidc-issuer-url')).toBe('sso');
		expect(placeOfId('enrollment-rich-approve')).toBe('joining');
		expect(placeOfId('device-scope-settings-panel')).toBe('joining');
		expect(placeOfId('availability-history-enabled')).toBe('joining');
		expect(placeOfId('mesh-msh-name')).toBe('meshcentral');
		expect(placeOfId('client-sessions-form')).toBe('auth');
		// Name, logo and the pages others see are Branding; colours and fonts stay Appearance
		expect(placeOfId('brand-name')).toBe('brand');
		expect(placeOfId('logo-text-input')).toBe('brand');
		expect(placeOfId('login-promo-mode-selector')).toBe('brand');
		expect(placeOfId('agent-show-powered')).toBe('brand');
		expect(placeOfId('rdclient-bg-color')).toBe('brand');
		expect(placeOfId('brand-accent')).toBe('brand');
		expect(placeOfId('color-accent_blue')).toBe('branding');
		expect(placeOfId('font-body-search')).toBe('branding');
		expect(placeOfId('branding-css')).toBe('branding');
		expect(placeOfId('color-accent_blue')).toBe('branding');
		expect(placeOfId('nothing-like-this')).toBeNull();
		// Backup, Updates and Advanced are pages of the Server section now
		expect(placeOfId('scheduled-backup-enabled')).toBe('server-backups');
		expect(placeOfId('backup-retention-input')).toBe('server-backups');
		expect(placeOfId('update-channel-panel')).toBe('server-updates');
		expect(placeOfId('advanced-config-save')).toBe('server-config-files');
		expect(placeHref('server-backups', 'backup-create')).toBe('/server/backups#backup-create');
		expect(placeHref('auth', 'ldap-host')).toBe('/settings?tab=auth#ldap-host');
		expect(placeHref('general')).toBe('/settings');
	});

	test('every index row points at an id of its own tab', () => {
		for (const [tab, id] of SEARCH_INDEX) {
			expect(TAB_IDS[tab]?.split(' ')).toContain(id);
		}
	});
});

// A tiny translation table: label, section and hint keys of a few rows
const EN: Record<string, string> = {
	'settings.tab_general': 'General',
	'settings.tab_auth': 'Sign-in',
	'settings.tab_branding': 'Appearance',
	'settings.public_endpoints_title': 'Public client endpoints',
	'settings.public_endpoints_server_id': 'Public ID server',
	'settings.general.endpoint_id_hint': 'Host name or IP address of the ID server',
	'settings.server_info': 'Server information',
	'settings.general.server_version': 'Server version',
	'account.password': 'Password',
	'settings.current_password': 'Current password',
	'settings.ldap_title': 'LDAP / Active Directory',
	'settings.ldap_host': 'Server address',
	'branding.footer_title': 'Footer',
	'branding.footer_text': 'Footer text:'
};
const t = (k: string) => EN[k] ?? k;

const ROWS: IndexRow[] = [
	[
		'general',
		'public-server-id',
		'settings.public_endpoints_server_id',
		'settings.public_endpoints_title',
		['settings.general.endpoint_id_hint'],
		'server.config'
	],
	['general', 'go-server-version', 'settings.general.server_version', 'settings.server_info', [], ''],
	['auth', 'current-password', 'settings.current_password', 'account.password', [], ''],
	['auth', 'ldap-host', 'settings.ldap_host', 'settings.ldap_title', [], 'server.config'],
	['auth', 'ldap-host', 'settings.ldap_host', 'settings.ldap_title', [], 'server.config'],
	['branding', 'footer-text', 'branding.footer_text', 'branding.footer_title', [], ''],
	['bogus', 'x', 'settings.ldap_host', '', [], '']
];

const admin = (p: string) => p === 'server.config' || p === 'branding.edit';
const viewer = () => false;

describe('settings search', () => {
	test('needs two characters', () => {
		expect(searchSettings('s', { t, can: admin, current: 'general' }, ROWS)).toEqual([]);
		expect(searchSettings('se', { t, can: admin, current: 'general' }, ROWS).length).toBeGreaterThan(0);
	});

	test('every word must match the label, the section or a hint', () => {
		const hits = searchSettings('server address ldap', { t, can: admin, current: 'general' }, ROWS);
		expect(hits.map((h) => h.id)).toEqual(['ldap-host']);
		// "host name" is only in the hint of the public ID server
		expect(searchSettings('host name', { t, can: admin, current: 'auth' }, ROWS).map((h) => h.id)).toEqual([
			'public-server-id'
		]);
	});

	test('people without server.config do not find what they cannot see', () => {
		// An admin role reads the server information on General, a viewer no tab at all
		expect(
			searchSettings('server', { t, can: viewer, admin: true, current: 'general' }, ROWS).map((h) => h.id)
		).toEqual(['go-server-version']);
		expect(searchSettings('server', { t, can: viewer, current: 'general' }, ROWS)).toEqual([]);
		expect(visibleRows(viewer, ROWS).some((r) => r[5] !== '')).toBe(false);
	});

	test('label matches first, then the tab open now; the same row once; where it is', () => {
		const hits = searchSettings('server', { t, can: admin, current: 'auth' }, ROWS);
		// "Server address" (Sign-in, open) and "Server version" match by label, Public ID server too
		expect(hits[0]).toEqual({
			place: 'auth',
			id: 'ldap-host',
			label: 'Server address',
			where: 'Sign-in › LDAP / Active Directory',
			href: '/settings?tab=auth#ldap-host'
		});
		expect(hits.filter((h) => h.id === 'ldap-host')).toHaveLength(1);
		expect(hits.map((h) => h.id)).not.toContain('x');
	});

	test('a trailing colon goes from the label', () => {
		expect(searchSettings('footer text', { t, can: admin, current: 'general' }, ROWS)[0]?.label).toBe(
			'Footer text'
		);
	});

	test('at most eight results over the real index', () => {
		const hits = searchSettings('se', { t: (k) => k, can: admin, current: 'general' });
		expect(hits.length).toBe(MAX_HITS);
	});
});
