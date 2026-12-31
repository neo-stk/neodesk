/**
 * The settings tabs, the pages of settings outside Settings, and the rules
 * for their URLs (no DOM, unit tested).
 *
 * Each tab is a sub-page: /settings?tab=<name> (General without a tab).
 * An unknown tab is General. Old links used #<tab> and #server; those
 * become ?tab=. #<element-id> points at one setting, also on another tab
 * or page.
 *
 * A place is where a setting of the settings list (search-index.ts) lives:
 * a tab of Settings or a page of its own, such as the Server section's
 * Backups. Both searches and the links into settings go by place.
 */

import { decodeHash } from '#lib/redirects.ts';
import { SEARCH_INDEX, TAB_IDS } from './search-index.ts';

export { decodeHash };

export const TABS = [
	'general',
	'auth',
	'ldap',
	'sso',
	'joining',
	'branding',
	'brand',
	'email',
	'time',
	'meshcentral',
	'quicksupport',
	'recordings',
	'integrations',
	'device-fields'
] as const;
export type TabId = (typeof TABS)[number];

/** The tab's name: page title, breadcrumb and search results */
export const TAB_TITLE: Readonly<Record<TabId, string>> = {
	general: 'settings.tab_general',
	auth: 'settings.tab_auth',
	ldap: 'settings.ldap_title',
	sso: 'settings.oidc_title',
	joining: 'settings.enrollment_title',
	branding: 'settings.tab_branding',
	brand: 'settings.tab_brand',
	email: 'settings.tab_email',
	time: 'settings.tab_time',
	meshcentral: 'nav.meshcentral',
	quicksupport: 'settings.tab_quicksupport',
	recordings: 'nav.recording',
	integrations: 'channels.ui.title',
	'device-fields': 'customfields.tab_title'
};

/**
 * Pages of settings outside Settings: where they are, their name, the
 * section of the sidebar they are in ('' for none, as Your account, which
 * the account menu opens) and the permission they need ('' for every
 * account, 'super_admin' for Roles)
 */
export const PAGES = {
	account: { href: '/account', title: 'account.title', section: '', need: '' },
	'server-backups': {
		href: '/server/backups',
		title: 'nav.server_backups',
		section: 'nav.backup_and_updates',
		need: 'server.config'
	},
	'server-updates': {
		href: '/server/updates',
		title: 'updates.tab_title',
		section: 'nav.backup_and_updates',
		need: 'server.config'
	},
	'server-config-files': {
		href: '/server/config-files',
		title: 'nav.server_config_files',
		section: 'nav.backup_and_updates',
		need: 'server.config'
	},
	/* Settings › Integrations › Log forwarding: the page is the audit log's (audit.view), changing it needs server.config */
	'audit-forwarding': {
		href: '/security-audit?tab=forwarding',
		title: 'nav.log_forwarding',
		section: 'integrations.title',
		need: 'server.config+audit.view'
	},
	/* An organization's policies: the four admin roles (requireAdmin), whatever their permissions */
	policies: { href: '/policies', title: 'nav.policies', section: 'nav.section_rules', need: 'admin' },
	permissions: {
		href: '/permissions',
		title: 'nav.permissions',
		section: 'nav.section_people',
		need: 'super_admin'
	}
} as const satisfies Record<
	string,
	{
		href: string;
		title: string;
		section: string;
		need: '' | 'server.config' | 'server.config+audit.view' | 'admin' | 'super_admin';
	}
>;
export type PageId = keyof typeof PAGES;

export type PlaceId = TabId | PageId;

/** The sentence under the title; General and Sign-in say less to people who can't change the server */
export function tabDescKey(tab: TabId, canServerConfig: boolean): string {
	if (tab === 'general')
		return canServerConfig ? 'settings.page.general_desc' : 'settings.page.general_desc_viewer';
	// Your own password and two-factor sign-in are on Your account, not here
	if (tab === 'auth')
		return canServerConfig ? 'settings.page.auth_rules_desc' : 'settings.page.auth_desc_viewer';
	if (tab === 'integrations') return 'integrations.description';
	if (tab === 'device-fields') return 'customfields.tab_desc';
	return `settings.page.${tab}_desc`;
}

export function isTab(name: string | null | undefined): name is TabId {
	return !!name && (TABS as readonly string[]).includes(name);
}

export function isPage(name: string | null | undefined): name is PageId {
	return !!name && Object.hasOwn(PAGES, name);
}

export function isPlace(name: string | null | undefined): name is PlaceId {
	return isTab(name) || isPage(name);
}

/** ?tab= value to a tab: case does not matter, anything else is General */
export function parseTab(raw: string | null | undefined): TabId {
	const name = String(raw ?? '').toLowerCase();
	return isTab(name) ? name : 'general';
}

/** The account a tab or place is checked for: its permissions and whether its role is one of the four admin roles */
export interface TabWho {
	can: (permission: string) => boolean;
	admin?: boolean;
	superAdmin?: boolean;
}

/**
 * Whether a person may open a tab, as the server's navigation shows it
 * (console/access/nav.go): every tab needs server.config, but General,
 * which shows the server information to the admin roles; Appearance and
 * Branding, which branding.edit reads and changes; Recordings, which
 * recording.manage changes; and Device fields, which device.fields_edit
 * defines together with an admin role or server.config. Technicians and viewers get no tab.
 */
export function tabAllowed(tab: TabId, who: TabWho): boolean {
	const admin = !!who.admin || !!who.superAdmin;
	const config = who.can('server.config');
	switch (tab) {
		case 'general':
			return config || admin;
		case 'branding':
		case 'brand':
			return config || who.can('branding.edit');
		case 'recordings':
			return config || who.can('recording.manage');
		case 'device-fields':
			return (admin || config) && who.can('device.fields_edit');
		case 'integrations':
			// wazuh.manage: the Wazuh connections of the account's organizations
			return config || who.can('wazuh.manage');
	}
	return config;
}

/** Whether a person may open any tab of Settings */
export function anyTabAllowed(who: TabWho): boolean {
	return TABS.some((tab) => tabAllowed(tab, who));
}

/**
 * Whether a person may open a place: the tabs as tabAllowed says, the
 * pages of the Server section need server.config, Log forwarding
 * server.config and audit.view, Policies an admin role, Roles and
 * permissions a super admin, Your account nothing
 */
export function placeAllowed(place: PlaceId, who: TabWho): boolean {
	if (!isPage(place)) return tabAllowed(place, who);
	const need: string = PAGES[place].need;
	if (need === '') return true;
	if (need === 'server.config+audit.view') return who.can('server.config') && who.can('audit.view');
	if (need === 'admin') return !!who.admin || !!who.superAdmin;
	if (need === 'super_admin') return !!who.superAdmin;
	return who.can('server.config');
}

/** The place's name: the tab title or the page title */
export function placeTitle(place: PlaceId): string {
	return isPage(place) ? PAGES[place].title : TAB_TITLE[place];
}

/** An old #<tab> or #server link: the tab it means, or null for anything else */
export function hashTab(hash: string): TabId | null {
	const name = decodeHash(hash);
	if (name === 'server') return 'general';
	return isTab(name) ? name : null;
}

let idPlace: Map<string, PlaceId> | null = null;

/** The tab or page that holds an element id, or null when none has it */
export function placeOfId(id: string): PlaceId | null {
	if (!idPlace) {
		idPlace = new Map();
		for (const [place, ids] of Object.entries(TAB_IDS)) {
			if (!isPlace(place)) continue;
			for (const one of ids.split(' ')) if (one) idPlace.set(one, place);
		}
		for (const row of SEARCH_INDEX) if (isPlace(row[0]) && !idPlace.has(row[1])) idPlace.set(row[1], row[0]);
	}
	return idPlace.get(id) ?? null;
}

/** The query string for a tab: General has none, as in the old links */
export function tabSearch(tab: TabId, rest?: URLSearchParams): string {
	const q = new URLSearchParams(rest);
	if (tab === 'general') q.delete('tab');
	else q.set('tab', tab);
	const s = q.toString();
	return s ? `?${s}` : '';
}

/** The address of a place, with #<id> when given (without the base) */
export function placeHref(place: PlaceId, id?: string): string {
	const hash = id ? `#${encodeURIComponent(id)}` : '';
	return isPage(place) ? `${PAGES[place].href}${hash}` : `/settings${tabSearch(place)}${hash}`;
}
