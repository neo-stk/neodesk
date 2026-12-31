/**
 * The users page's rules without a DOM: which roles someone may give, the
 * password rules the server applies, search, and the texts for a user's
 * device scope. Mirrors routes/users.routes.js (canAssignUserRole) and
 * services/authService.js (validatePasswordStrength).
 */

import { dayKey, dayStart, parseDate } from '#lib/i18n/format.ts';
import type { ConsoleUser, EffectiveScope, UserOrg } from '#lib/api/users.ts';
import {
	customRole,
	customRoleFallback,
	customRoles,
	isCustomRoleName,
	type CustomRoleRef
} from '#lib/state/custom-roles.svelte.ts';
import { session } from '#lib/state/session.svelte.ts';
import { pluralKey } from '#lib/i18n/i18n.svelte.ts';
import { pick } from '#lib/util/lists.ts';

/**
 * Roles in the order the picker shows them. "admin" is the older name of
 * super_admin (same permissions, see middleware/auth.js).
 */
export const ROLE_ORDER = [
	'viewer',
	'guest_issuer',
	'operator',
	'global_admin',
	'server_admin',
	'super_admin',
	'admin',
	'pro'
] as const;

/** The roles described in the side column, as the old page listed them */
export const DESCRIBED_ROLES = [
	'viewer',
	'guest_issuer',
	'operator',
	'global_admin',
	'server_admin',
	'super_admin',
	'pro'
] as const;

/**
 * A role's label: a custom role's label as its maker named it, a built-in
 * role's in the language, else its name as it is (a role the console
 * doesn't know; a custom role it can't list reads as its word).
 */
export function roleLabel(role: string, t: (key: string) => string): string {
	const custom = customRole(role);
	if (custom) return custom.label;
	const key = `users.role_${role}`;
	const text = t(key);
	return text === key ? customRoleFallback(role) : text;
}

/**
 * A role's label for a heading or the account menu: as roleLabel, but a
 * role the console doesn't know reads as words ("help_desk" as "Help desk")
 */
export function roleTitle(role: string, t: (key: string) => string): string {
	const label = roleLabel(role, t);
	if (label !== role) return label;
	const words = role.replace(/_/g, ' ');
	return words.charAt(0).toUpperCase() + words.slice(1);
}

/** A role's sentence: a custom role's description, a built-in role's in the language, '' without one */
export function roleDescription(role: string, t: (key: string) => string): string {
	const custom = customRole(role);
	if (custom) return custom.description;
	const key = `users.role_desc_${role}`;
	const text = t(key);
	return text === key ? '' : text;
}

/** The built-in roles in the order of the pickers, then the custom roles (by label, as the server lists them) */
export function roleOrder(custom: readonly CustomRoleRef[] = customRoles.list): string[] {
	return [...ROLE_ORDER, ...custom.map((r) => r.name)];
}

const SUPER_ROLES = new Set(['super_admin', 'admin']);

export function isSuperRole(role: string | null | undefined): boolean {
	return SUPER_ROLES.has(String(role ?? ''));
}

/**
 * Roles the signed-in person may give (auth.CanAssignRole and MayGiveRole
 * on the server): super admins every role, global admins four built-in
 * ones and the custom roles that have no permission they lack (held, the
 * permissions of the signed-in account).
 */
export function assignableRoles(
	myRole: string | null | undefined,
	custom: readonly CustomRoleRef[] = customRoles.list,
	held: readonly string[] = session.permissions
): string[] {
	if (isSuperRole(myRole)) return roleOrder(custom);
	if (myRole === 'global_admin') {
		const mine = new Set(held);
		return [
			'viewer',
			'guest_issuer',
			'operator',
			'pro',
			...custom.filter((r) => r.permissions.every((p) => mine.has(p))).map((r) => r.name)
		];
	}
	return [];
}

/**
 * Whether the signed-in person may edit, reset or delete this account, as
 * mayChange on the server: their own, or one whose role they may give.
 */
export function mayChangeUser(
	myRole: string | null | undefined,
	myId: string,
	user: Pick<ConsoleUser, 'id' | 'role'>
): boolean {
	if (String(user.id) === myId) return true;
	return assignableRoles(myRole).includes(user.role);
}

/**
 * Whether the signed-in person may disable or enable this account: one
 * they may change, but never their own (the server refuses that).
 */
export function mayDisableUser(
	myRole: string | null | undefined,
	myId: string,
	user: Pick<ConsoleUser, 'id' | 'role'>
): boolean {
	return String(user.id) !== myId && mayChangeUser(myRole, myId, user);
}

/**
 * The role choices of the user sheet: the roles the editor may give, plus
 * the user's current role (shown, but not choosable) so it stays clear.
 * LDAP accounts get their role from the directory: every choice is locked.
 */
export function roleChoices(
	myRole: string | null | undefined,
	user: Pick<ConsoleUser, 'role' | 'auth_provider'> | null
): { role: string; disabled: boolean }[] {
	const allowed = new Set(assignableRoles(myRole));
	const current = user ? user.role : 'viewer';
	const locked = !!user && providerOf(user) === 'ldap';
	const order = roleOrder();
	// A custom role the console can't list stays visible as the account's role
	if (isCustomRoleName(current) && !order.includes(current)) order.push(current);
	return order
		.filter((r) => allowed.has(r) || r === current)
		.map((role) => ({
			role,
			disabled: locked || !allowed.has(role)
		}));
}

export function providerOf(user: Pick<ConsoleUser, 'auth_provider'>): string {
	return String(user.auth_provider || 'local').toLowerCase();
}

/**
 * The string key of an account's sign-in tag on the Users page. An account
 * SCIM made signs in through single sign-on, so it has the SSO tag.
 */
export function providerLabelKey(provider: string): string {
	return `users.provider_${provider === 'scim' ? 'oidc' : provider}`;
}

/**
 * What Delete says it does: a directory or single sign-on account comes
 * back at its next sign-in while Auto-create users is on, so its text says
 * so and offers Disable instead
 */
export function deleteConfirmKey(user: Pick<ConsoleUser, 'auth_provider'>): string {
	return providerOf(user) === 'local' ? 'users.delete_confirm' : 'users.delete_confirm_external';
}

export type Strength = 'weak' | 'medium' | 'strong';

/** A rough strength for the line under the field; the server refuses none for it */
export function passwordStrength(password: string): Strength {
	let score = 0;
	if (password.length >= 8) score++;
	if (password.length >= 12) score++;
	if (/[a-z]/.test(password)) score++;
	if (/[A-Z]/.test(password)) score++;
	if (/[0-9]/.test(password)) score++;
	if (/[^a-zA-Z0-9]/.test(password)) score++;
	return score <= 2 ? 'weak' : score <= 4 ? 'medium' : 'strong';
}

/** Why a password would be refused (a string key), or null when it is fine */
export function passwordProblem(password: string, required: boolean): string | null {
	if (!password) return required ? 'users.password_required' : null;
	if (password.length < 8) return 'users.password_too_short';
	return null;
}

/** The server's rule for an account name: 3 to 64 letters, digits and _ . @ - */
export const USERNAME_RE = /^[A-Za-z0-9_.@-]{3,64}$/;

/** Why a new username would be refused (a string key), or null */
export function usernameProblem(username: string): string | null {
	if (!username) return 'users.username_required';
	if (!USERNAME_RE.test(username)) return 'users.invalid_username';
	return null;
}

/**
 * The username the server gives an invited account without one: the part
 * of the address before the @, without what a username may not hold, at
 * least 3 characters. '' without an @. The server adds -2, -3 … while the
 * name is taken.
 */
export function usernameFromEmail(email: string): string {
	const at = email.trim().indexOf('@');
	if (at < 0) return '';
	let name = email
		.trim()
		.slice(0, at)
		.replace(/[^A-Za-z0-9_.-]+/g, '')
		.replace(/^[._-]+|[._-]+$/g, '')
		.slice(0, 60);
	while (name.length < 3) name += '_';
	return name;
}

/** Every ID is a device ID as the server takes it: letters, numbers and . _ - : @ */
export function deviceIdsOk(ids: readonly string[]): boolean {
	return ids.every((id) => /^[A-Za-z0-9._:@-]{1,64}$/.test(id));
}

/** Users whose username, display name, email or role name contains every word of the search */
export function filterUsers(
	users: readonly ConsoleUser[],
	query: string,
	roleLabel: (role: string) => string
): ConsoleUser[] {
	const words = query.toLowerCase().split(/\s+/).filter(Boolean);
	if (!words.length) return users as ConsoleUser[];
	return users.filter((u) => {
		const text = [u.username, u.display_name, u.email, roleLabel(u.role)]
			.filter(Boolean)
			.join(' ')
			.toLowerCase();
		return words.every((w) => text.includes(w));
	});
}

export type ScopeText = { key: string; params?: Record<string, number>; muted: boolean };

/** The Devices cell: still loading, failed, all, none or a count */
export function scopeText(scope: EffectiveScope | 'error' | undefined): ScopeText {
	if (!scope) return { key: '', muted: true };
	if (scope === 'error') return { key: 'users.scope_unknown', muted: true };
	if (!scope.restricted) return { key: 'users.scope_all', muted: false };
	if (scope.count === 0) return { key: 'users.scope_none', muted: false };
	return {
		key: pluralKey('users.scope_count_one', 'users.scope_count_many', scope.count),
		params: { count: scope.count },
		muted: false
	};
}

/** Organizations of a user that are not theirs yet */
export function availableOrgs<O extends { id: string }>(all: readonly O[], member: readonly UserOrg[]): O[] {
	const ids = new Set(member.map((o) => o.id));
	return all.filter((o) => !ids.has(String(o.id)));
}

/** Run `fn` over items, at most `limit` at a time (counts per row without flooding the server) */
export async function eachLimited<T>(
	items: readonly T[],
	limit: number,
	fn: (item: T) => Promise<void>
): Promise<void> {
	const queue = [...items];
	const worker = async () => {
		while (queue.length) {
			const item = queue.shift() as T;
			await fn(item);
		}
	};
	await Promise.all(Array.from({ length: Math.min(limit, queue.length) }, worker));
}

/** Notes the server gives its built-in groups, in English, and their keys */
const GROUP_NOTES: Readonly<Record<string, string>> = {
	'Default user group': 'users.note_default_user_group',
	'Default device group': 'users.note_default_device_group',
	'Default group created with organization (commercialization)': 'users.note_org_default_group'
};

/** A group's note: a built-in group's in the console language, anyone else's as written */
export function groupNote(note: string, t: (key: string) => string): string {
	const key = GROUP_NOTES[note];
	const text = key ? t(key) : '';
	return text && text !== key ? text : note;
}

/** A state of an account's sign-in the list shows under its name */
export interface SignInState {
	key: string;
	tone: 'danger' | 'warning' | 'waiting';
	/** The longer text on hover, with the date it names */
	titleKey?: string;
	date?: string;
}

/** What the list says about an account's sign-in: locked, a new password due, a reset link waiting */
export function signInStates(
	u: Pick<ConsoleUser, 'locked' | 'locked_until' | 'must_change_password' | 'password_reset_until'>
): SignInState[] {
	const out: SignInState[] = [];
	if (u.locked)
		out.push({
			key: 'users.state_locked',
			tone: 'danger',
			titleKey: 'users.state_locked_until',
			date: u.locked_until ?? ''
		});
	if (u.must_change_password) out.push({ key: 'users.state_must_change', tone: 'warning' });
	if (u.password_reset_until)
		out.push({
			key: 'users.state_reset_waiting',
			tone: 'waiting',
			titleKey: 'users.state_reset_until',
			date: u.password_reset_until
		});
	return out;
}

/** The two-factor column: on, off, or required and not set up yet */
export function twoFactorStatus(u: Pick<ConsoleUser, 'two_factor_state' | 'totp_enabled'>): {
	tone: 'good' | 'neutral' | 'warning';
	key: string;
} {
	const state = u.two_factor_state === 'off' && u.totp_enabled ? 'on' : u.two_factor_state;
	if (state === 'on') return { tone: 'good', key: 'users.two_factor_on' };
	if (state === 'required') return { tone: 'warning', key: 'users.two_factor_required_state' };
	return { tone: 'neutral', key: 'users.two_factor_off' };
}

/* ── End dates and inactive accounts ── */

/** The day of a time in the reader's time zone, as a date field takes it ('' for none) */
export function localDate(iso: string | null | undefined): string {
	return dayKey(iso);
}

/**
 * What an edit sends for the End date field: nothing when the day is the
 * one the account has, null to take the date away, else the start of the
 * chosen day in the reader's time zone.
 */
export function expiryBody(day: string, current: string | null | undefined): { expires_at?: string | null } {
	if (day === localDate(current)) return {};
	if (!day) return { expires_at: null };
	const start = dayStart(day);
	return start ? { expires_at: start.toISOString() } : {};
}

/** The filter of the users list for accounts that have not signed in: ?inactive=30, 60, 90 or never */
export const INACTIVE_FILTERS = ['30', '60', '90', 'never'] as const;
export type InactiveFilter = (typeof INACTIVE_FILTERS)[number];

export function inactiveFilter(value: string | null | undefined): InactiveFilter | '' {
	return pick(value, INACTIVE_FILTERS, '');
}

/**
 * The accounts the filter keeps: never signed in, or whose last sign-in
 * is at least that many days ago (an account that never signed in counts
 * as inactive for every number of days).
 */
export function filterInactive(
	users: readonly ConsoleUser[],
	filter: InactiveFilter | '',
	now = Date.now()
): ConsoleUser[] {
	if (!filter) return users as ConsoleUser[];
	return users.filter((u) => {
		if (filter === 'never') return !u.last_login;
		const last = parseDate(u.last_login)?.getTime();
		if (last === undefined) return true;
		return now - last >= Number(filter) * 24 * 60 * 60 * 1000;
	});
}
