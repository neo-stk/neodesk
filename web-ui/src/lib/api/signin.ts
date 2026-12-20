/**
 * The sign-in page's server calls (routes/auth.routes.js). Nobody is signed
 * in yet, so a 401 here is a wrong password, not a reason to leave the page
 * (allowAnonymous).
 */

import * as v from 'valibot';
import { api } from './client';
import { Language } from './console';

const Slide = v.object({
	id: v.string(),
	slide_key: v.string(),
	image_url: v.string(),
	title: v.string(),
	body: v.string(),
	overlay: v.number()
});
export type Slide = v.InferOutput<typeof Slide>;

/** GET /api/auth/login-page: what the page shows before sign-in (no user data) */
export const LoginPage = v.object({
	success: v.literal(true),
	csrf_token: v.string(),
	app_name: v.string(),
	app_version: v.string(),
	desktop_mode: v.boolean(),
	/** This browser has a console session (absent on servers before it was added) */
	signed_in: v.optional(v.boolean(), false),
	branding: v.object({
		logo_type: v.string(),
		logo_svg: v.string(),
		logo_url: v.string(),
		logo_dark_url: v.optional(v.string()),
		logo_text: v.string(),
		logo_text_accent: v.string(),
		logo_icon: v.optional(v.string(), ''),
		login_title: v.string(),
		login_subtitle: v.string(),
		login_promo_mode: v.picklist(['classic', 'single', 'slides']),
		login_slides: v.array(Slide),
		footer_text: v.string(),
		show_powered_by: v.boolean()
	}),
	languages: v.array(Language),
	attestation: v.nullable(
		v.object({ tier: v.string(), brand: v.string(), badge_title: v.string(), tier_label: v.string() })
	),
	/** The server turned "Remember me" off (SESSION_REMEMBER_MAX_AGE=0); absent while it is on */
	remember_me_off: v.optional(v.boolean()),
	/** First-run VM appliance setup needed (no accounts yet and setup code file configured) */
	setup_needed: v.optional(v.boolean())
});
export type LoginPage = v.InferOutput<typeof LoginPage>;
export type LoginBranding = LoginPage['branding'];
export type Attestation = NonNullable<LoginPage['attestation']>;

export function getLoginPage(signal?: AbortSignal): Promise<LoginPage> {
	return api(LoginPage, '/api/auth/login-page', { signal, allowAnonymous: true });
}

/** POST /api/auth/login and /api/auth/totp/verify */
export const SignInResult = v.looseObject({
	success: v.literal(true),
	totp_required: v.optional(v.boolean(), false),
	/** Two-factor sign-in is mandatory and the account has none: set it up first */
	totp_setup_required: v.optional(v.boolean(), false),
	/** An admin requires a new password: choose it before the sign-in ends */
	password_change_required: v.optional(v.boolean(), false),
	/** The account's role must sign in with a passkey and it has none: add one first */
	passkey_setup_required: v.optional(v.boolean(), false),
	/**
	 * With totp_required: how the account can give its second factor
	 * ("passkey", "totp", "recovery"). Servers before passkeys send none:
	 * the app's code and a recovery code then.
	 */
	methods: v.optional(v.array(v.string())),
	redirect: v.optional(v.string())
});
export type SignInResult = v.InferOutput<typeof SignInResult>;

export interface PasswordSignIn {
	username: string;
	password: string;
	remember?: boolean;
	client_fingerprint: string;
	return?: string;
}

export function signIn(body: PasswordSignIn): Promise<SignInResult> {
	return api(SignInResult, '/api/auth/login', { method: 'POST', body, allowAnonymous: true });
}

export type TotpSignIn = ({ code: string } | { recovery_code: string }) & {
	client_fingerprint: string;
	return?: string;
};

export function verifyTotp(body: TotpSignIn): Promise<SignInResult> {
	return api(SignInResult, '/api/auth/totp/verify', { method: 'POST', body, allowAnonymous: true });
}

/**
 * The new password an admin asked for, after the password step (and the
 * code, with a second factor). The answer finishes the sign-in, or asks for
 * the set-up of a mandatory second factor (totp_setup_required).
 */
export function changeRequiredPassword(body: {
	new_password: string;
	confirm_password: string;
	return?: string;
}): Promise<SignInResult> {
	return api(SignInResult, '/api/auth/password/required', { method: 'POST', body, allowAnonymous: true });
}

/** The secret and QR code of the two-factor set-up a mandatory second factor asks for after the password */
export const RequiredTotpSetup = v.looseObject({
	qr_code: v.optional(v.string(), ''),
	secret: v.optional(v.string(), '')
});
export type RequiredTotpSetup = v.InferOutput<typeof RequiredTotpSetup>;

export function setupRequiredTotp(): Promise<RequiredTotpSetup> {
	return api(RequiredTotpSetup, '/api/auth/totp/required/setup', { method: 'POST', allowAnonymous: true });
}

/** The first code turns two-factor sign-in on and finishes the sign-in; the recovery codes are shown once */
export const RequiredTotpResult = v.looseObject({
	success: v.literal(true),
	redirect: v.optional(v.string()),
	recovery_codes: v.optional(v.array(v.string()), [])
});
export type RequiredTotpResult = v.InferOutput<typeof RequiredTotpResult>;

export function enableRequiredTotp(body: { code: string; return?: string }): Promise<RequiredTotpResult> {
	return api(RequiredTotpResult, '/api/auth/totp/required/enable', {
		method: 'POST',
		body,
		allowAnonymous: true
	});
}

/** GET /api/auth/oidc/status: whether single sign-on is on, and whether to start it right away */
export const OidcStatus = v.looseObject({
	enabled: v.optional(v.boolean(), false),
	display_name: v.optional(v.nullable(v.string())),
	/** The button's icon, a data URL (#lib/util/button-icon.ts); missing without one */
	button_icon: v.optional(v.string()),
	prefer_sso: v.optional(v.boolean(), false),
	local_bypass: v.optional(v.boolean(), false)
});
export type OidcStatus = v.InferOutput<typeof OidcStatus>;

export function getOidcStatus(signal?: AbortSignal): Promise<OidcStatus> {
	return api(OidcStatus, '/api/auth/oidc/status', { signal, allowAnonymous: true });
}

/** The browser goes here to sign in with the identity provider (a page, not a fetch) */
export function oidcStartUrl(returnPath: string | null): string {
	return '/api/auth/oidc/authorize' + (returnPath ? '?return_url=' + encodeURIComponent(returnPath) : '');
}

/** POST /api/setup: create the first administrator on a fresh VM appliance */
export const SetupResult = v.looseObject({
	success: v.literal(true),
	user: v.optional(
		v.looseObject({
			id: v.number(),
			username: v.string(),
			role: v.string()
		})
	)
});
export type SetupResult = v.InferOutput<typeof SetupResult>;

export function completeSetup(body: {
	username: string;
	password: string;
	setup_code: string;
}): Promise<SetupResult> {
	return api(SetupResult, '/api/setup', { method: 'POST', body, allowAnonymous: true });
}
