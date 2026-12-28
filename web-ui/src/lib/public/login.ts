/**
 * The sign-in page's rules, apart from the markup (public/js/login.js and
 * desktop-login.js): what the address asks for, when single sign-on starts
 * by itself, and which sentence a failed sign-in shows.
 */

import { ApiError, clientMessages } from '#lib/api/client.ts';
import type { OidcStatus } from '#lib/api/signin.ts';
import { has, t } from '#lib/i18n/i18n.svelte.ts';
import { safeReturnPath } from './returnUrl.ts';

export interface LoginQuery {
	/** Where to go afterwards (R3), already checked */
	returnPath: string | null;
	/** ?expired=1: the session ended (the server adds it only then, R4) */
	expired: boolean;
	/**
	 * ?reason=: why it ended, when another browser, an admin, the session
	 * limit, a change to the account (A239) or the allowed networks ended
	 * it; null otherwise.
	 */
	endedBy: EndedBy | null;
	/**
	 * ?error=: why a single sign-on did not sign the person in: an oidc_*
	 * code, username_collision (the name belongs to an account that signs in
	 * another way) or account_disabled. Null for none or an unknown value.
	 */
	oidcError: string | null;
	/** ?error= with any value: a single sign-on just failed */
	ssoFailed: boolean;
	/** ?autoLaunch=0: show the password form although "Prefer SSO" is on */
	autoLaunch: boolean;
	/** ?desktop=1: the compact sign-in of the old desktop mode */
	desktop: boolean;
	/**
	 * ?username=: fills the username field, as "Copy sign-in link" on the
	 * user's page makes it. Only fills the field: a name with characters no
	 * username has, or longer than 200, is left out.
	 */
	username: string;
}

/** ?username= as the field takes it: trimmed, printable, at most 200 characters; '' otherwise */
export function usernameFromQuery(value: string | null): string {
	const v = (value ?? '').trim();
	// eslint-disable-next-line no-control-regex
	if (!v || v.length > 200 || /[\u0000-\u001f\u007f]/.test(v)) return '';
	return v;
}

/** The reasons a session ended elsewhere, with the sign-in page's sentence for each */
export const ENDED_BY = {
	session_signed_out: 'auth.signed_out_elsewhere',
	session_ended_by_admin: 'auth.signed_out_by_admin',
	session_replaced: 'auth.signed_out_replaced',
	session_limit: 'auth.signed_out_limit',
	session_revoked: 'auth.signed_out_account_changed',
	session_outside_network: 'auth.signed_out_network'
} as const;
export type EndedBy = keyof typeof ENDED_BY;

function endedBy(reason: string | null): EndedBy | null {
	return reason && Object.hasOwn(ENDED_BY, reason) ? (reason as EndedBy) : null;
}

/**
 * The codes besides oidc_* and saml_* that the server's single sign-on sends
 * back; network_not_allowed: the console's allowed networks leave this
 * browser out
 */
const SSO_CODES = ['username_collision', 'account_disabled', 'network_not_allowed'];

export function readLoginQuery(search: string): LoginQuery {
	const q = new URLSearchParams(search);
	const error = q.get('error');
	return {
		returnPath: safeReturnPath(q.get('return')),
		expired: q.get('expired') === '1' || q.get('expired') === 'true',
		endedBy: endedBy(q.get('reason')),
		oidcError:
			error && (/^(oidc|saml)_[a-z_]{1,40}$/.test(error) || SSO_CODES.includes(error)) ? error : null,
		ssoFailed: error !== null,
		autoLaunch: q.get('autoLaunch') !== '0',
		desktop: q.get('desktop') === '1',
		username: usernameFromQuery(q.get('username'))
	};
}

const NOTICES = ['expired', 'error', 'reason'];

/** Whether the address carries one-time notices (expired, error, reason) */
export function hasNotices(href: string): boolean {
	const q = new URL(href).searchParams;
	return NOTICES.some((key) => q.has(key));
}

/** The address without the one-time notices, so a reload doesn't show them again */
export function withoutNotices(href: string): URL {
	const url = new URL(href);
	for (const key of NOTICES) url.searchParams.delete(key);
	return url;
}

/**
 * "Prefer SSO": go straight to the identity provider, unless the address
 * says ?autoLaunch=0, a single sign-on just failed (any ?error=, so a
 * refusal never sends the person round in a loop), the visitor is on the
 * local network (the server says so), or it is the compact desktop sign-in
 * (which never offered single sign-on).
 */
export function autoStartsSso(status: OidcStatus, query: LoginQuery): boolean {
	return (
		status.enabled &&
		status.prefer_sso &&
		!status.local_bypass &&
		query.autoLaunch &&
		!query.ssoFailed &&
		!query.desktop
	);
}

/**
 * The sentence for ?error=: its own when the strings have one, the general
 * one otherwise. A name taken by another account has a sentence of its own
 * for single sign-on (the password sign-in's speaks of the local password),
 * and one linked to another person needs the administrator like one without
 * a confirmed address.
 */
export function oidcErrorText(code: string): string {
	const own: Record<string, string> = {
		username_collision: 'auth.sso_username_collision',
		sso_linked: 'auth.oidc_address'
	};
	const key = own[code] ?? `auth.${code}`;
	return has(key) ? t(key) : t('auth.oidc_error');
}

/**
 * Why a sign-in request failed, in the page's language: too many attempts
 * and an unreachable server get their own sentence; otherwise the server's
 * (translated) message, or `fallbackKey`. After too many wrong codes the
 * server's says when codes work again and what helps until then.
 */
export function signInErrorText(err: unknown, fallbackKey: string): string {
	if (err instanceof ApiError) {
		if (err.status === 429 && err.code !== 'too_many_codes') return t('auth.totp_rate_limited');
		if (err.status === 0) return clientMessages.network;
		if (err.status === 200) return t(fallbackKey);
		return err.message || t(fallbackKey);
	}
	return t(fallbackKey);
}

/** Digits only, six at most (the authenticator code field) */
export function codeDigits(value: string): string {
	return value.replace(/\D/g, '').slice(0, 6);
}
