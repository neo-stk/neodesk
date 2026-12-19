/**
 * NeoDesk's navigation for the kit's frame, worked out from what the server
 * sent (bootstrap `nav`, from console/access/nav.go): the server's areas,
 * entries and tabs as the kit's nav model (kitNav), the page key of an
 * address and the area, entry and tab it belongs to (kitMatch), the entry
 * title and tab row the console draws above a page, and the document
 * title. Pure functions so every rule can be tested without a DOM.
 *
 * The frame never adds or hides entries or tabs: what the server sent is
 * what the person may open.
 */

import type { NavArea } from '#lib/api/console.ts';
import { redirectTarget } from '#lib/redirects.ts';
import type {
	NavArea as KitArea,
	NavEntry as KitEntry,
	NavMatch,
	NavTab as KitTab
} from '#lib/shell/nav-model.ts';

/**
 * Resolve a console path and query string into the server nav's tab page key.
 * Old addresses that redirect (lib/redirects.ts) resolve through their target
 * so bookmarks and links highlight the right area, entry and tab immediately.
 */
export function pageKey(
	path: string,
	search: { get(name: string): string | null; toString(): string } | string = ''
): string {
	const rawSearch = typeof search === 'string' ? search : search.toString();
	const redirected = redirectTarget(path, rawSearch);
	let effectivePath = path;
	let q: { get(name: string): string | null };
	if (redirected) {
		const [addr = ''] = redirected.split('#');
		const [rPath = '', rQuery = ''] = addr.split('?');
		effectivePath = rPath;
		q = new URLSearchParams(rQuery);
	} else {
		q = typeof search === 'string' ? new URLSearchParams(search) : search;
	}

	const [first = '', second = ''] = effectivePath.replace(/^\/+/, '').split('/');
	const tab = (q.get('tab') ?? '').toLowerCase();

	if (first === '') return 'dashboard';
	if (first === 'devices' && second === 'add') {
		if (!tab) return 'devices-add';
		if (tab === 'agents') return 'devices-add:companion';
		if (tab === 'receiver' || tab === 'silent-install') return 'devices-add:invites';
		if (tab === 'pairing') return 'devices-add:tokens';
		return `devices-add:${tab}`;
	}
	if (first === 'help-requests' && second === 'feedback') return 'quick-support-feedback';
	if (first === 'settings') {
		if (second === 'wazuh') return 'settings:wazuh';
		return `settings:${tab || 'general'}`;
	}
	if (first === 'server-management') return 'server-management:overview';
	if (first === 'server' && second) return `server-${second}`;
	if (first === 'security-audit') {
		if (tab === 'events' || tab === 'forwarding') return `security-audit:${tab}`;
		return 'security-audit:audit';
	}
	if (first === 'billing') {
		if (tab === 'sessions' || tab === 'reports') return `billing:${tab}`;
		return 'billing:packages';
	}
	return first;
}

/**
 * Detail and sub-pages keep their own <h1> and do not show the entry title
 * and tab strip above them, while still highlighting their parent entry in
 * the rail and entry list.
 */
export function isDetailPath(path: string): boolean {
	const parts = path.replace(/^\/+/, '').split('/').filter(Boolean);
	if (parts.length < 2) return false;
	const [first, second, third] = parts;
	if (first === 'users' || first === 'organizations' || first === 'authorize-device' || first === 'policies')
		return true;
	if (first === 'cdap' && second === 'devices' && third) return true;
	if (first === 'remote' && second === 'session') return true;
	if (first === 'settings' && second === 'wazuh' && third === 'alerts') return true;
	return false;
}

/**
 * The page's own title: its first h1 that is not the shell's entry title.
 * The shell names a page with it when the menu has no entry for the page
 * (the account may open it, but it is not in the account's menu) or the
 * page is a detail page that sets no title of its own.
 */
export function pageHeadingOf(main: ParentNode | null): string {
	if (!main) return '';
	for (const h of main.querySelectorAll('h1')) {
		if (h.closest('.shell-entry-head')) continue;
		const text = h.textContent?.replace(/\s+/g, ' ').trim();
		if (text) return text;
	}
	return '';
}

/**
 * Browser tab title: names tab and entry ("All devices - Devices - NeoDesk"),
 * deduplicating when they match ("Home - NeoDesk"), or falls back to the
 * page's own title when outside the menu or on a detail page.
 */
export function documentTitle(
	match: Pick<NavMatch, 'entry' | 'tab'>,
	isDetail: boolean,
	pageTitle: string | null | undefined,
	appName: string
): string {
	if (!isDetail && match.entry && match.tab) {
		const tab = match.tab.text;
		const entry = match.entry.text;
		if (tab && entry && tab !== entry) return `${tab} - ${entry} - ${appName}`;
		const one = tab || entry;
		return one ? `${one} - ${appName}` : appName;
	}
	if (pageTitle) return `${pageTitle} - ${appName}`;
	return appName;
}

/** Every visible tab key across the whole navigation (for cross-links in widgets) */
export function allNavPages(nav: readonly NavArea[]): Set<string> {
	return new Set(nav.flatMap((a) => a.entries.flatMap((e) => e.tabs.map((t) => t.page))));
}

/**
 * The menu's place of each address: area, entry and tab texts, for search
 * results outside the page list (settings found in the settings index)
 */
export function menuPlaces(nav: readonly NavArea[]): (href: string) => readonly string[] | null {
	const places = new Map<string, readonly string[]>();
	for (const a of nav)
		for (const e of a.entries)
			for (const t of e.tabs) if (!places.has(t.href)) places.set(t.href, [a.text, e.text, t.text]);
	return (href) => places.get(href.split('#')[0] ?? '') ?? null;
}

/* ── The kit's nav model ── */

/** A kit entry or tab with the server's count id (a count beside it: waiting registrations, unread chat) */
export type Counted = { countId?: string | null };

let lastIn: readonly NavArea[] | null = null;
let lastOut: KitArea[] = [];

/**
 * The server's navigation as the kit's: a tab's id is its page key, an
 * entry without tabs is left out (the account may open none of it), an
 * area opens on its first entry. The same input gives the same output, so
 * the frame redraws only when the server's navigation changes.
 */
export function kitNav(nav: readonly NavArea[]): KitArea[] {
	if (nav === lastIn) return lastOut;
	const out: KitArea[] = [];
	for (const a of nav) {
		const entries: (KitEntry & Counted)[] = [];
		for (const e of a.entries) {
			if (!e.tabs.length) continue;
			const tabs: (KitTab & Counted)[] = e.tabs.map((t) => ({
				id: t.page,
				href: t.href,
				text: t.text,
				keywords: t.keywords,
				external: t.external,
				countId: t.count_id
			}));
			entries.push({
				id: e.id,
				href: e.href || (e.tabs[0]?.href ?? ''),
				text: e.text,
				// The server's words belong to the tabs: a tab is found by its own words only
				keywords: '',
				tabs,
				countId: e.count_id
			});
		}
		if (entries.length)
			out.push({ id: a.id, icon: a.icon, text: a.text, href: entries[0]?.href ?? '', entries });
	}
	lastIn = nav;
	lastOut = out;
	return out;
}

/**
 * The area, entry and tab of an address: by its page key (pageKey), so an
 * old address that redirects and a tab named by ?tab= find their place.
 * Install opens its first tab for a tab the account doesn't have.
 */
export function kitMatch(
	nav: readonly KitArea[],
	path: string,
	search: { get(name: string): string | null; toString(): string }
): NavMatch {
	let key = pageKey(path, search);
	const all = new Set(nav.flatMap((a) => a.entries.flatMap((e) => e.tabs.map((t) => t.id))));
	if (key.startsWith('devices-add:') && !all.has(key)) key = 'devices-add';
	for (const area of nav)
		for (const entry of area.entries) {
			const tab =
				entry.tabs.find((t) => t.id === key) ??
				(key === 'devices-add' ? entry.tabs.find((t) => t.id.startsWith('devices-add:')) : undefined);
			if (tab) return { area, entry, tab };
		}
	return { area: null, entry: null, tab: null };
}

/**
 * The entry title and tab row above the page: on a page of the menu that
 * is not a detail page, when the entry has more than one tab or its tab is
 * named apart from it
 */
export function showsEntryHead(match: NavMatch, isDetail: boolean): boolean {
	if (isDetail || !match.entry || !match.tab) return false;
	return match.entry.tabs.length > 1 || match.entry.text !== match.tab.text;
}
