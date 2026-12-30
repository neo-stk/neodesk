/**
 * Who is signed in and what they may do.
 *
 * The server checks every request; `can()` only decides what the UI hides,
 * so an action that would fail with 403 is not offered. Never use it to
 * show something the server would refuse to send anyway.
 */

import * as v from 'valibot';
import { Bootstrap, saveLanguage, type NavArea, type PanelAccess } from '#lib/api/console.ts';
import { ApiError, clientMessages, setCsrfToken, setViewingAs } from '#lib/api/client.ts';
import { setStrings, savedLanguage, switchLanguage } from '#lib/i18n/i18n.svelte.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { applyAccountA11y, leaveAccountA11y } from '#lib/shell/a11y.svelte.ts';
import { fromApiSettings } from '#lib/api/accessibility.ts';
import { PREF, writePref } from '#lib/util/storage.ts';

export type User = Bootstrap['user'];

class Session {
	user = $state.raw<User | null>(null);
	permissions = $state.raw<readonly string[]>([]);
	/** Panel access policy; null without one (the role alone decides) */
	access = $state.raw<PanelAccess | null>(null);
	/** The page being shown, without the base: the console layout keeps it current */
	path = $state('');
	isSuperAdmin = $state(false);
	nav = $state.raw<NavArea[]>([]);
	appName = $state('NeoDesk');
	appVersion = $state('');
	/** The server's time zone (IANA name), for times the server schedules */
	serverTimeZone = $state('UTC');
	emergencyMode = $state(false);
	/** null while loading; an error when the console could not start */
	ready = $state(false);
	error = $state<string | null>(null);
	raw = $state.raw<Bootstrap | null>(null);
	/** An admin views the console as this account (Sign in as): read-only, null otherwise */
	impersonation = $state.raw<Bootstrap['impersonation']>(null);
}

export const session = new Session();

const RANK = { none: 0, read: 1, write: 2 } as const;

/** The panel access section a page belongs to: the longest matching rule, as the server's findRule */
function sectionAt(path: string): string | null {
	let best: { length: number; section: string } | null = null;
	for (const rule of session.access?.pages ?? []) {
		const at = rule.path ?? rule.prefix ?? '';
		const hit = rule.path !== undefined ? path === rule.path : path === at || path.startsWith(at + '/');
		if (hit && (!best || at.length > best.length)) best = { length: at.length, section: rule.section };
	}
	return best?.section ?? null;
}

/** The panel access section of the page shown and the account's level there, when the policy has one */
function sectionHere() {
	const access = session.access;
	const section = access ? sectionAt(session.path) : null;
	if (!access || !section) return null;
	const level = access.sections[section];
	if (!level) return null;
	return { level, entry: access.catalog.find((e) => e.key === section) };
}

/**
 * The person's level in a panel access section, as the server's guard
 * reads it for a route of that section: write without a policy (the role
 * alone decides), none for a section the policy leaves out.
 */
export function sectionLevel(section: string): 'none' | 'read' | 'write' {
	if (session.isSuperAdmin || !session.access) return 'write';
	return session.access.sections[section] ?? 'none';
}

/**
 * Whether the signed-in person may do something here, as HasPermission on
 * the server decides it: the role must hold the permission, and on a page
 * of a panel access section the section's level can take it away. The
 * section's read permission needs read and its write permission write;
 * the read permission is looked at first, so where both are the same one
 * it needs read. Controls that write ask canWrite.
 */
export function can(permission: string): boolean {
	if (session.isSuperAdmin) return true;
	if (!session.permissions.includes(permission)) return false;
	const here = sectionHere();
	if (here?.entry?.read === permission) return RANK[here.level] >= RANK.read;
	if (here?.entry?.write === permission) return RANK[here.level] >= RANK.write;
	return true;
}

/**
 * Whether the person may write with this permission here: can(), and on a
 * page of a panel access section whose read or write permission it is,
 * the level write there, as the server's guard asks for every write.
 */
export function canWrite(permission: string): boolean {
	if (session.impersonation) return false;
	if (!can(permission)) return false;
	if (session.isSuperAdmin) return true;
	const here = sectionHere();
	if (here?.entry?.read === permission || here?.entry?.write === permission) return here.level === 'write';
	return true;
}

/** The page's panel access section, when it has one, is at write: the guard lets its writes through */
export function sectionWritable(): boolean {
	if (session.impersonation) return false;
	if (session.isSuperAdmin) return true;
	const here = sectionHere();
	return !here || here.level === 'write';
}

/**
 * The server's panel access guard refuses this page (its section is not
 * readable). A device's session page stays open to a role with Open a shell
 * on devices that has nothing of remote access: its terminals are shown
 * there. An account whose role reads remote access and whose policy closes
 * the section stays out.
 */
export function sectionDenied(path: string): boolean {
	const access = session.access;
	const section = access ? sectionAt(path) : null;
	if (!access || !section) return false;
	const level = access.sections[section];
	if (level && level !== 'none') return false;
	const read = access.catalog.find((e) => e.key === section)?.read;
	return !(
		/^\/remote\/session\/[^/]+$/.test(path) &&
		session.permissions.includes('device.shell') &&
		!(read && session.permissions.includes(read))
	);
}

/** The account opens terminals on devices and no screens (device.shell without device.connect) */
export function onlyTerminals(): boolean {
	return (
		!session.isSuperAdmin &&
		session.permissions.includes('device.shell') &&
		!session.permissions.includes('device.connect')
	);
}

export function canAny(...permissions: string[]): boolean {
	return permissions.some(can);
}

/** Apply a bootstrap response (also used by tests). */
export function applyBootstrap(boot: Bootstrap): void {
	session.raw = boot;
	session.user = boot.user;
	session.permissions = boot.permissions;
	session.access = boot.access ?? null;
	session.isSuperAdmin = boot.is_super_admin;
	session.nav = boot.nav;
	session.appName = boot.branding.app_name;
	session.appVersion = boot.app_version;
	session.serverTimeZone = boot.server_time_zone;
	setFormatPrefs({
		formats: boot.user.formats,
		clock: boot.user.clock,
		timeZone: boot.user.time_zone,
		serverTimeZone: boot.server_time_zone,
		offered: boot.formats_locales
	});
	session.emergencyMode = boot.emergency_mode;
	session.impersonation = boot.impersonation ?? null;
	setViewingAs(!!session.impersonation);
	setCsrfToken(boot.csrf_token);
	// The account's accessibility settings win over the browser's copy
	// The API names the settings in snake_case, the kit keeps its own names
	applyAccountA11y(
		fromApiSettings(boot.user.accessibility ?? null) as Parameters<typeof applyAccountA11y>[0]
	);
}

interface BootWindow {
	__ND_BOOT__?: {
		lang: string;
		dir: 'ltr' | 'rtl';
		strings_url: string;
		strings?: Promise<Response>;
		session?: Promise<Response>;
	};
}

async function json(
	res: Promise<Response> | undefined,
	url: string
): Promise<{ status: number; body: unknown }> {
	const r = await (res ??
		fetch(url, { credentials: 'same-origin', headers: { Accept: 'application/json' } }));
	let body: unknown;
	try {
		body = await r.json();
	} catch {
		body = null;
	}
	return { status: r.status, body };
}

/**
 * Start the console: use the requests /console-boot.js already started (or
 * start them), load strings and session in parallel, apply both.
 * Throws ApiError(401) when nobody is signed in.
 */
export async function startSession(): Promise<void> {
	const boot = (window as unknown as BootWindow).__ND_BOOT__;
	const fallbackLang = document.documentElement.lang || 'en';
	// A response body can be read once: take the early requests, so a second
	// start (Try again) asks the server again
	const early = { strings: boot?.strings, session: boot?.session };
	if (boot) {
		boot.strings = undefined;
		boot.session = undefined;
	}
	const [strings, sess] = await Promise.all([
		json(early.strings, boot?.strings_url ?? `/api/console/strings/${fallbackLang}`),
		json(early.session, '/api/console/bootstrap')
	]);
	if (sess.status === 401) {
		// A session ended elsewhere says why (session_signed_out, ...): the
		// sign-in page tells the person, whichever request noticed first
		const code = (sess.body as { code?: unknown } | null)?.code;
		throw new ApiError('Signed out', 401, {
			code: typeof code === 'string' && /^session_[a-z_]{1,40}$/.test(code) ? code : 'session_required'
		});
	}
	if (sess.status !== 200) throw new ApiError(`HTTP ${sess.status}`, sess.status);
	const parsed = v.safeParse(Bootstrap, sess.body);
	if (!parsed.success) throw new ApiError(clientMessages.invalid, 200, { code: 'invalid_response' });
	const b = parsed.output;
	setStrings(
		b.lang.code,
		b.lang.dir,
		(strings.body ?? {}) as Parameters<typeof setStrings>[2],
		b.lang.available
	);
	applyBootstrap(b);
	session.ready = true;
	restoreLanguage(b);
}

/**
 * A language picked in this browser (before signing in, or on another
 * account) comes back when neither the account nor a cookie has one; it is
 * then saved on the account. Otherwise the browser remembers the current one.
 */
function restoreLanguage(b: Bootstrap): void {
	const saved = savedLanguage();
	const cookie = document.cookie.split(';').some((c) => c.trim().startsWith('neodesk_lang='));
	const known = b.lang.available.some((l) => l.code === saved);
	if (saved && saved !== b.lang.code && known && !cookie && !b.user.preferred_language) {
		void switchLanguage(saved, saveLanguage).catch(() => {});
	} else {
		writePref(PREF.lang, b.lang.code);
	}
}

/** Forget everything about the signed-in person (after sign-out) */
export function clearSession(): void {
	session.user = null;
	session.permissions = [];
	session.access = null;
	session.path = '';
	session.isSuperAdmin = false;
	session.nav = [];
	session.raw = null;
	session.impersonation = null;
	setViewingAs(false);
	session.ready = false;
	setCsrfToken('');
	leaveAccountA11y();
}
