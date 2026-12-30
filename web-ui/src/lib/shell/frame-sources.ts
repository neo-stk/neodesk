/**
 * What NeoDesk hands the kit's frame besides setupKit: the bell's feed
 * (notifications.svelte.ts in the kit's words), and what the search finds
 * besides the pages: things to do (actions.ts), settings (the Settings
 * index) and records (devices and people, loaded on the first search and
 * kept for a minute, matched here word by word).
 */

import { listDevices } from '#lib/api/devices.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import { mayMakeTokens } from '#lib/people/apiTokens.ts';
import { isAdminRole } from '#lib/rules/access.ts';
import { REVEAL_EVENT } from '#lib/settings/reveal-event.ts';
import { settingEntries } from '#lib/settings/search.ts';
import type { KitNotification, NotificationFeed } from '#lib/shell/NotificationsMenu.svelte';
import type { SearchSources } from '#lib/shell/SearchDialog.svelte';
import { norm, words, type SearchRecord } from '#lib/shell/search.ts';
import { can, session } from '#lib/state/session.svelte.ts';
import { theme } from '#lib/state/theme.svelte.ts';
import { ICONS } from '#lib/util/icons.ts';
import { searchActions } from './actions.ts';
import { listUsersForSearch } from './api.ts';
import { menuPlaces } from './nav-pages.ts';
import {
	describe,
	kindText,
	loadNotifications,
	markAllRead,
	markRead,
	notifications
} from './notifications.svelte.ts';
import { runAction } from './run-action.ts';

const KIND_ICON: Record<string, string> = {
	registration: ICONS.enrollment_request,
	ticket: 'confirmation_number',
	ticket_reply: 'confirmation_number',
	restart_back: ICONS.restart,
	help_request: ICONS.help_request
};

/** One notification as the bell shows it: what happened, then who or which device, and details */
export function toKit(item: Parameters<typeof describe>[0]): KitNotification {
	const view = describe(item);
	// A row from a mail has the sender in its first line already
	const who = view.byMail ? '' : [view.name, view.deviceId].filter(Boolean).join(' ');
	return {
		id: item.id,
		icon: KIND_ICON[view.kind] ?? 'notifications',
		title: kindText(view),
		detail: [who, view.detail].filter(Boolean).join(', '),
		link: view.link,
		read: item.read,
		createdAt: item.created_at ?? ''
	};
}

/** The bell's feed: NeoDesk's notifications, and the full lists the person may open */
export const notificationFeed: NotificationFeed = {
	get items() {
		return notifications.items.map(toKit);
	},
	get unread() {
		return notifications.unread;
	},
	get loaded() {
		return notifications.loaded;
	},
	get failed() {
		return notifications.failed;
	},
	load: () => loadNotifications(),
	markRead: (id) => markRead(id),
	markAllRead: () => markAllRead(),
	get links() {
		return [
			...(can('device.view') ? [{ href: '/help-requests', label: t('notifications.see_all') }] : []),
			...(can('enrollment.approve') ? [{ href: '/registrations', label: t('nav.registrations') }] : [])
		];
	}
};

/* ── Search ── */

const CACHE_MS = 60_000;

/** A list kept for a minute. One that could not be loaded is asked for again at the next search. */
function keptList<T>(load: () => Promise<T[]>) {
	let kept: { at: number; items: T[] } | null = null;
	let loading: Promise<T[]> | null = null;
	return {
		async get(): Promise<T[]> {
			if (kept && Date.now() - kept.at < CACHE_MS) return kept.items;
			loading ??= load()
				.then(
					(items) => {
						kept = { at: Date.now(), items };
						return items;
					},
					() => []
				)
				.finally(() => {
					loading = null;
				});
			return loading;
		},
		forget() {
			kept = null;
			loading = null;
		}
	};
}
const deviceList = keptList(() => listDevices());
const userList = keptList(() => listUsersForSearch());

/** Forget the lists (a test, signing out) */
export function resetSearchLists(): void {
	deviceList.forget();
	userList.forget();
}

function matches(hay: unknown[], ws: string[]): boolean {
	const text = norm(hay.filter((x) => typeof x === 'string' || typeof x === 'number').join(' '));
	return ws.every((w) => text.includes(w));
}

const STATE_KEY = { online: 'status.online', offline: 'status.offline', banned: 'status.banned' } as const;

/** The devices, then the people, whose fields hold every word typed */
export async function findRecords(
	q: string,
	limit: number
): Promise<{ items: SearchRecord[]; total: number }> {
	const ws = words(q);
	const [devices, users] = await Promise.all([
		can('device.view') ? deviceList.get() : [],
		can('user.view') ? userList.get() : []
	]);
	const deviceHits: SearchRecord[] = [];
	for (const d of devices) {
		const tags = Array.isArray(d.tags) ? d.tags.join(' ') : (d.tags ?? '');
		if (!matches([d.id, d.hostname, d.display_name, d.alias, d.username, d.platform, d.os, tags, d.note], ws))
			continue;
		const state = d.banned ? 'banned' : d.online ? 'online' : 'offline';
		deviceHits.push({
			title: d.display_name || d.hostname || d.id,
			code: d.id,
			sub: [d.platform || d.os || '', t(STATE_KEY[state])].filter(Boolean).join(', '),
			href: `/devices?search=${encodeURIComponent(d.id)}&open=${encodeURIComponent(d.id)}`,
			icon: ICONS.connect
		});
	}
	deviceHits.sort(
		(a, b) =>
			a.title.toLowerCase().localeCompare(b.title.toLowerCase()) || (a.code ?? '').localeCompare(b.code ?? '')
	);
	const userHits: SearchRecord[] = [];
	for (const u of users) {
		if (!matches([u.username, u.email, u.role], ws)) continue;
		userHits.push({
			title: u.username,
			sub: [u.email, u.role].filter(Boolean).join(', '),
			href: `/users?search=${encodeURIComponent(u.username)}`,
			icon: ICONS.user
		});
	}
	userHits.sort((a, b) => a.title.toLowerCase().localeCompare(b.title.toLowerCase()));
	const found = [...deviceHits, ...userHits];
	return { items: found.slice(0, limit), total: found.length };
}

/** What the search finds besides the pages, for the signed-in person (read reactively) */
export function searchSources(): SearchSources {
	return {
		settings: settingEntries({
			t,
			can,
			admin: isAdminRole(session.user?.role),
			superAdmin: session.isSuperAdmin,
			canHidePoweredBy: !!session.raw?.branding.can_hide_powered_by,
			menuPlace: menuPlaces(session.nav)
		}),
		actions: searchActions({
			can,
			mayMakeTokens: mayMakeTokens(session.user?.role),
			dark: theme.shown === 'dark',
			t
		}),
		findRecords: (q, limit) => findRecords(q, limit),
		onaction: (id) => runAction(id),
		onreveal: (id) => window.dispatchEvent(new CustomEvent(REVEAL_EVENT, { detail: id }))
	};
}
