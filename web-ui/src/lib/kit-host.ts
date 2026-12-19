/**
 * NeoDesk hands its data to the shared UI kit (web-ui/kit, neodeskapp/ui):
 * the signed-in person, the navigation the server sent (as the kit's nav
 * model, found by page key), NeoDesk's links, the counts beside entries
 * and tabs, the account menu's own items, and what saving a language, a
 * theme or the accessibility settings means here. The root layout calls
 * setupNeoDeskKit() before anything draws; the unit tests call it in
 * tests/unit/setup.ts. Nothing here is read before the kit asks, so a
 * test's mock of one of these modules still works.
 */

import { saveAccessibility } from '#lib/api/accessibility.ts';
import { ApiError } from '#lib/api/client.ts';
import { chat } from '#lib/chat/client.svelte.ts';
import { formatNumber } from '#lib/i18n/format.ts';
import { t, tf } from '#lib/i18n/i18n.svelte.ts';
import { mayMakeTokens } from '#lib/people/apiTokens.ts';
import { shownName } from '#lib/people/erased.ts';
import { roleTitle } from '#lib/people/users.ts';
import { fromRemoteScreen } from '#lib/remote/screen-focus.ts';
import { accountSheets } from '#lib/shell/account-sheets.svelte.ts';
import { live } from '#lib/shell/live-events.svelte.ts';
import { kitMatch, kitNav, type Counted } from '#lib/shell/nav-pages.ts';
import { avatarDirectory, refreshAvatarDirectory } from '#lib/state/avatars.svelte.ts';
import { canWrite, session } from '#lib/state/session.svelte.ts';
import { OWN_ICONS } from '#lib/util/icons.ts';
import { DISCORD_URL, DOCS_URL, REPO_URL } from '#lib/util/links.ts';
import { setupKit } from '#kit/kit/host.ts';

/** The keys NeoDesk keeps in the browser start with this; /console-boot.js reads neodesk_accessibility */
export const STORAGE_PREFIX = 'neodesk_';

/** The count beside an entry or a tab with this count id (nav.go), 0 for none */
export function countOf(countId: string | null | undefined): number {
	if (countId === 'reg-sidebar-badge') return live.registrations ?? 0;
	if (countId === 'chat-unread') return chat.total;
	return 0;
}

/** What screen readers hear for that count */
export function countLabel(countId: string | null | undefined, n: number): string {
	if (countId === 'chat-unread') return t('chat.unread_count', { count: formatNumber(n) });
	return tf('nav.registrations_waiting', '{count} waiting', { count: formatNumber(n) });
}

export function setupNeoDeskKit(): void {
	setupKit({
		storagePrefix: STORAGE_PREFIX,
		appName: () => session.appName,
		// A text logo (Settings › Appearance) names the install over the entry list, both its lines
		serverName: () => {
			const b = session.raw?.branding;
			return b?.logo_type === 'text' ? [b.logo_text, b.logo_text_accent].filter(Boolean).join(' ') : '';
		},
		appVersion: () => session.appVersion,
		// The frame draws NeoDesk's logo itself (shell/RailLogo.svelte)
		railLogo: () => '',
		helpLinks: () => [
			{ href: DOCS_URL, icon: 'menu_book', label: t('help.panel.link_docs') },
			{ href: DISCORD_URL, icon: 'chat', label: t('help.panel.link_discord') },
			{ href: REPO_URL, icon: 'code', label: t('help.panel.link_repo') },
			{
				href: `${DOCS_URL}/project/accessibility`,
				icon: 'fact_check',
				label: t('help.panel.link_accessibility')
			}
		],
		icons: OWN_ICONS,
		// Relative times and durations follow the chosen console language
		wordsInFormatsLocale: false,
		nav: () => kitNav(session.nav),
		matchNav: (nav, path, search) => kitMatch(nav, path, search),
		areaOrder: ['support', 'manage', 'settings'],
		exactPaths: ['/'],
		fallbackHref: '/',
		entryBadge: (_area, entry) => countOf((entry as Counted).countId),
		tabBadge: (_entry, tab) => countOf((tab as Counted).countId),
		badgeLabel: (item, n) => countLabel((item as Counted).countId, n),
		ownsKey: (e) => fromRemoteScreen(e),
		user: () => {
			const u = session.user;
			return u
				? {
						id: String(u.id),
						username: u.username,
						displayName: u.display_name || u.username,
						roleLabel: u.role_label || roleTitle(u.role, t),
						avatarVersion: u.avatar_version == null ? null : String(u.avatar_version)
					}
				: null;
		},
		canWrite: (permission) => canWrite(permission),
		isOwner: () => session.isSuperAdmin,
		accountHref: '/account',
		accountItems: () => [
			{
				id: 'sessions',
				icon: 'devices',
				label: t('sessions.title'),
				onselect: () => (accountSheets.sessions = true)
			},
			...(mayMakeTokens(session.user?.role)
				? [{ id: 'api-tokens', icon: 'api', label: t('api_tokens.title'), href: '/account#api-tokens' }]
				: [])
		],
		personName: (name) => shownName(name),
		avatarUrl: (id, version) =>
			`/api/users/${encodeURIComponent(id)}/avatar?v=${encodeURIComponent(version)}`,
		avatars: {
			get versions() {
				return avatarDirectory.versions;
			},
			get ids() {
				return avatarDirectory.ids;
			},
			refresh: () => refreshAvatarDirectory()
		},
		loadStrings: async (code) => {
			const res = await fetch(`/api/console/strings/${encodeURIComponent(code)}`, {
				credentials: 'same-origin',
				headers: { Accept: 'application/json' }
			});
			if (!res.ok) throw new Error(`HTTP ${res.status}`);
			return (await res.json()) as Record<string, unknown>;
		},
		// Loaded when used: a test's vi.mock of these modules then still applies
		chooseLanguage: async (code) => (await import('#lib/shell/language.ts')).chooseLanguage(code),
		chooseTheme: async (choice) => (await import('#lib/shell/theme-choice.ts')).chooseTheme(choice),
		signOut: async () => (await import('#lib/shell/sign-out.ts')).signOut(),
		saveA11y: (settings) => saveAccessibility(settings),
		readError: (err) => {
			if (!(err instanceof ApiError)) return null;
			const field =
				err.data && typeof err.data === 'object' ? (err.data as { field?: unknown }).field : undefined;
			return { message: err.message, field: typeof field === 'string' && field ? field : null };
		}
	});
}
