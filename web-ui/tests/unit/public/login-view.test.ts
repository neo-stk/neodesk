import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { LoginPage } from '../../../src/lib/api/signin.ts';
import { readLoginQuery } from '../../../src/lib/public/login.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;
const { i18n, setStrings } = await import('#lib/i18n/i18n.svelte.ts');

function page(over: Partial<LoginPage> = {}, branding: Partial<LoginPage['branding']> = {}): LoginPage {
	return {
		success: true,
		csrf_token: 'tok',
		app_name: 'NeoDesk',
		app_version: '3.5.0',
		desktop_mode: false,
		signed_in: false,
		branding: {
			logo_type: 'default',
			logo_svg: '',
			logo_url: '',
			logo_text: '',
			logo_text_accent: '',
			logo_icon: '',
			login_title: '',
			login_subtitle: '',
			login_promo_mode: 'classic',
			login_slides: [],
			footer_text: '',
			show_powered_by: true,
			...branding
		},
		languages: [
			{ code: 'en', name: 'English', native: 'English', flag: '', rtl: false },
			{ code: 'de', name: 'German', native: 'Deutsch', flag: '', rtl: false }
		],
		attestation: null,
		...over
	};
}

type Reply = { status?: number; body: unknown };
let replies: Record<string, Reply[]>;
let sent: { url: string; body: Record<string, unknown> | null }[];

function reply(path: string, ...r: Reply[]) {
	replies[path] = [...(replies[path] ?? []), ...r];
}

beforeEach(() => {
	replies = {};
	sent = [];
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: string, init?: RequestInit) => {
			const url = new URL(input, 'http://localhost');
			sent.push({ url: url.pathname + url.search, body: init?.body ? JSON.parse(String(init.body)) : null });
			const next = replies[url.pathname]?.shift() ?? { status: 404, body: { success: false } };
			return new Response(JSON.stringify(next.body), {
				status: next.status ?? 200,
				headers: { 'Content-Type': 'application/json' }
			});
		})
	);
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	document.body.className = '';
});

/** A field by its label; a required field's label also says "(required)" */
const label = (text: string) => new RegExp('^' + text.replaceAll('.', '\\.'));

const posted = (path: string) => sent.filter((s) => s.url.startsWith(path)).map((s) => s.body);

describe('sign-in', () => {
	test('a password sign-in goes to the return path (R3) and sends the fingerprint', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, redirect: '/devices?open=7' } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery('?return=%2Fdevices%3Fopen%3D7'), go });
		await userEvent.type(screen.getByLabelText(label('auth.username')), ' demo ');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'secret');
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		await waitFor(() => expect(go).toHaveBeenCalledWith('/devices?open=7'));
		const body = posted('/api/auth/login')[0]!;
		expect(body).toMatchObject({
			username: 'demo',
			password: 'secret',
			remember: false,
			return: '/devices?open=7'
		});
		expect(body.client_fingerprint).toMatch(/^[0-9a-f]{16}$/);
	});

	test('a sign-in link fills the username and puts the cursor in the password', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		render(LoginView, { page: page(), query: readLoginQuery('?username=olga%40example.test'), go: vi.fn() });
		expect(screen.getByLabelText('auth.username')).toHaveValue('olga@example.test');
		await waitFor(() => expect(screen.getByLabelText('auth.password')).toHaveFocus());
	});

	test('the page does not follow an unsafe redirect from the server', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, redirect: '//evil.example' } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'secret{Enter}');
		await waitFor(() => expect(go).toHaveBeenCalledWith('/'));
	});

	test('empty fields are named and nothing is sent', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		// The message names the field that is empty
		expect(screen.getByRole('alert')).toHaveTextContent('Enter your username.');
		expect(screen.getByLabelText(label('auth.username'))).toHaveAttribute('aria-invalid', 'true');
		expect(screen.getByLabelText(label('auth.username'))).toHaveFocus();
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo{Enter}');
		expect(screen.getByRole('alert')).toHaveTextContent('Enter your password.');
		expect(screen.getByLabelText(label('auth.password'))).toHaveFocus();
		expect(posted('/api/auth/login')).toHaveLength(0);
	});

	test('a wrong password shows the server message and selects the password', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', {
			status: 401,
			body: { success: false, error: 'Invalid username or password.' }
		});
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'wrong');
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		expect(await screen.findByRole('alert')).toHaveTextContent('Invalid username or password.');
		await waitFor(() => expect(screen.getByLabelText(label('auth.password'))).toHaveFocus());
		expect(go).not.toHaveBeenCalled();
	});

	test('two-factor: the sixth digit sends the code, then the return path', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_required: true } });
		reply('/api/auth/totp/verify', { status: 401, body: { success: false, error: 'Invalid code.' } });
		reply('/api/auth/totp/verify', { body: { success: true, redirect: '/tickets' } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery('?return=%2Ftickets'), go });
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'secret{Enter}');
		const code = await screen.findByLabelText(label('auth.totp_code'));
		await waitFor(() => expect(code).toHaveFocus());
		// It says ahead that the sixth digit signs in
		expect(code).toHaveAccessibleDescription(/Signs in as soon as you type the sixth digit/);
		await userEvent.type(code, '12a345');
		// Five digits: nothing sent yet
		expect(posted('/api/auth/totp/verify')).toHaveLength(0);
		await userEvent.type(code, '6');
		expect(await screen.findByRole('alert')).toHaveTextContent('Invalid code.');
		expect(posted('/api/auth/totp/verify')[0]).toMatchObject({ code: '123456', return: '/tickets' });
		await waitFor(() => expect(screen.getByLabelText(label('auth.totp_code'))).toHaveValue(''));
		await userEvent.type(screen.getByLabelText(label('auth.totp_code')), '654321');
		await waitFor(() => expect(go).toHaveBeenCalledWith('/tickets'));
	});

	test('two-factor: a recovery code instead, and back to the password', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_required: true } });
		reply('/api/auth/totp/verify', { body: { success: true } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'secret{Enter}');
		await userEvent.click(await screen.findByRole('button', { name: 'auth.totp_use_recovery' }));
		const rc = screen.getByLabelText(label('auth.totp_recovery_code'));
		expect(rc).toHaveFocus();
		await userEvent.click(screen.getByRole('button', { name: 'auth.totp_verify' }));
		expect(screen.getByRole('alert')).toHaveTextContent('auth.totp_enter_recovery');
		await userEvent.type(rc, 'ABCD-1234{Enter}');
		await waitFor(() => expect(go).toHaveBeenCalledWith('/'));
		expect(posted('/api/auth/totp/verify')[0]).toMatchObject({ recovery_code: 'ABCD-1234' });
	});

	test('back to the password step from two-factor', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_required: true } });
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		await userEvent.type(screen.getByLabelText(label('auth.username')), 'demo');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'secret{Enter}');
		await userEvent.click(await screen.findByRole('button', { name: 'auth.totp_back_to_login' }));
		await waitFor(() => expect(screen.getByLabelText(label('auth.password'))).toHaveFocus());
	});

	test('Show reveals the password; the name follows the visible word (voice control)', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		setStrings('en', 'ltr', {
			auth: { show_password: 'Show password', password: 'Password' },
			actions: { show_value: 'Show', hide_value: 'Hide' }
		} as never);
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		const toggle = screen.getByRole('button', { name: 'Show password' });
		expect(toggle).toHaveTextContent(/^Show$/);
		expect(screen.getByLabelText(label('Password'))).toHaveAttribute('type', 'password');
		await userEvent.click(toggle);
		expect(screen.getByLabelText(label('Password'))).toHaveAttribute('type', 'text');
		// "Hide" on the button, "Hide password" as its name: not "Show password, pressed"
		expect(toggle).toHaveTextContent(/^Hide$/);
		expect(toggle).toHaveAccessibleName('Hide password');
		expect(toggle).not.toHaveAttribute('aria-pressed');
		setStrings('en', 'ltr', {});
	});
});

describe('single sign-on', () => {
	test('the SSO button carries the return path', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: true, display_name: 'Keycloak' } });
		render(LoginView, { page: page(), query: readLoginQuery('?return=%2Fchat'), go: vi.fn() });
		const sso = await screen.findByRole('link', { name: 'auth.login_sso_with' });
		expect(sso).toHaveAttribute('href', '/api/auth/oidc/authorize?return_url=%2Fchat');
	});

	const ICON = 'data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciLz4=';

	test('the SSO button shows the icon set for it, without a text of its own', async () => {
		reply('/api/auth/oidc/status', {
			body: { enabled: true, display_name: 'NeoStack ID', button_icon: ICON }
		});
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		const sso = await screen.findByRole('link', { name: 'auth.login_sso_with' });
		const img = sso.querySelector('img');
		expect(img).not.toBeNull();
		expect(img).toHaveAttribute('src', ICON);
		expect(img).toHaveAttribute('alt', '');
		expect(sso.firstElementChild).toBe(img);
	});

	test('without an icon, or with one that is no image data URL, the SSO button has none', async () => {
		for (const button_icon of [
			undefined,
			'',
			'https://idp.example.com/icon.svg',
			'data:text/html;base64,PGI+'
		]) {
			reply('/api/auth/oidc/status', { body: { enabled: true, display_name: 'Keycloak', button_icon } });
			render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
			const sso = await screen.findByRole('link', { name: 'auth.login_sso_with' });
			expect(sso.querySelector('img'), String(button_icon)).toBeNull();
			cleanup();
		}
	});

	test('the SAML button shows its own icon', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/saml/status', { body: { enabled: true, display_name: 'Entra', button_icon: ICON } });
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		const sso = await screen.findByRole('link', { name: 'auth.login_sso_with' });
		expect(sso).toHaveAttribute('href', '/api/auth/saml/login');
		expect(sso.querySelector('img')).toHaveAttribute('src', ICON);
	});

	test('"Prefer SSO" leaves for the identity provider right away', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: true, prefer_sso: true, local_bypass: false } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery('?return=%2Fchat'), go });
		await waitFor(() => expect(go).toHaveBeenCalledWith('/api/auth/oidc/authorize?return_url=%2Fchat', true));
		expect(screen.queryByLabelText(label('auth.password'))).toBeNull();
	});

	test('?error=oidc_* shows the error and does not start again', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: true, prefer_sso: true } });
		const go = vi.fn();
		render(LoginView, { page: page(), query: readLoginQuery('?error=oidc_denied'), go });
		expect(screen.getByRole('alert')).toHaveTextContent('auth.oidc_error');
		await screen.findByRole('link', { name: 'auth.login_sso' });
		expect(go).not.toHaveBeenCalled();
	});
});

describe('notices, branding and the compact sign-in', () => {
	test('?expired=1 says the session ended; a first visit says nothing (R4)', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } }, { body: { enabled: false } });
		render(LoginView, { page: page(), query: readLoginQuery('?expired=1'), go: vi.fn() });
		expect(screen.getByRole('status')).toHaveTextContent('auth.session_expired');
		cleanup();
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		expect(screen.queryByText('auth.session_expired')).toBeNull();
	});

	test('a session ended elsewhere says why: another device, an administrator, one session per account (A239)', async () => {
		for (const [reason, text] of [
			['session_signed_out', 'auth.signed_out_elsewhere'],
			['session_ended_by_admin', 'auth.signed_out_by_admin'],
			['session_replaced', 'auth.signed_out_replaced'],
			['session_limit', 'auth.signed_out_limit'],
			['session_revoked', 'auth.signed_out_account_changed'],
			['session_outside_network', 'auth.signed_out_network'],
			['session_idle', 'auth.session_expired'],
			['made_up', 'auth.session_expired']
		] as const) {
			reply('/api/auth/oidc/status', { body: { enabled: false } });
			render(LoginView, { page: page(), query: readLoginQuery(`?expired=1&reason=${reason}`), go: vi.fn() });
			expect(screen.getByRole('status')).toHaveTextContent(text);
			cleanup();
		}
	});

	test("the top bar's language menu: the current language as its label; a choice loads, saves and reloads", async () => {
		const p = page();
		setStrings('en', 'ltr', {}, p.languages);
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/console/strings/de', { body: {} });
		reply('/api/i18n/set/de', { body: { success: true } });
		reply('/api/auth/login-page', { body: page({ csrf_token: 'tok2' }) });
		const user = userEvent.setup();
		render(LoginView, { page: p, query: readLoginQuery(''), go: vi.fn() });
		await user.click(screen.getByRole('button', { name: 'settings.language: English' }));
		await user.click(screen.getByRole('menuitemradio', { name: 'Deutsch' }));
		await waitFor(() => expect(sent.map((x) => x.url)).toContain('/api/auth/login-page'));
		expect(sent.map((x) => x.url)).toEqual(
			expect.arrayContaining(['/api/console/strings/de', '/api/i18n/set/de'])
		);
		expect(i18n.lang).toBe('de');
		expect(screen.getByRole('button', { name: 'settings.language: Deutsch' })).toBeInTheDocument();
		// No select left over from the old picker
		expect(screen.queryByRole('combobox')).toBeNull();
		setStrings('en', 'ltr', {});
	});

	test('admin title, subtitle, footer and version; the wallpaper classes on <body>', () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		render(LoginView, {
			page: page({}, { login_title: 'Acme support', login_subtitle: 'Staff only', footer_text: '(c) Acme' }),
			query: readLoginQuery(''),
			go: vi.fn()
		});
		expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Acme support');
		expect(screen.getByText('Staff only')).toBeInTheDocument();
		expect(screen.getByText('(c) Acme')).toBeInTheDocument();
		// the attribution names NeoDesk and its version (L372)
		expect(document.querySelector('.login-version')).toHaveTextContent('branding.powered_by NeoDesk 3.5.0');
		expect(document.body).toHaveClass('login-page', 'login-layout-classic');
	});

	test('the "Powered by" line gives way to the badge the layout draws (custom branding)', () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		const w = window as unknown as { __ND_BOOT__?: Record<string, unknown> };
		w.__ND_BOOT__ = { powered_by: true };
		try {
			render(LoginView, { page: page({ app_name: 'Acme' }), query: readLoginQuery(''), go: vi.fn() });
			expect(document.querySelector('.login-version')).toBeNull();
		} finally {
			delete w.__ND_BOOT__;
		}
	});

	test('text from branding is text, never markup', () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		const evil = '<img src=x onerror="window.__pwned=1">';
		render(LoginView, {
			page: page(
				{ app_name: evil },
				{ logo_type: 'text', logo_text: evil, login_title: evil, footer_text: evil }
			),
			query: readLoginQuery(''),
			go: vi.fn()
		});
		expect(document.querySelector('img[src="x"]')).toBeNull();
		expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(evil);
	});

	test('the desktop sign-in: no SSO, no Remember me, no promo, no account list (S4)', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: true, prefer_sso: true } });
		const go = vi.fn();
		render(LoginView, {
			page: page({}, { login_promo_mode: 'single', login_title: 'Acme' }),
			query: readLoginQuery('?desktop=1'),
			go
		});
		expect(screen.queryByLabelText(label('auth.remember_me'))).toBeNull();
		expect(screen.queryByRole('link', { name: /auth.login_sso/ })).toBeNull();
		expect(document.querySelector('.login-promo')).toBeNull();
		expect(screen.queryByText('desktop_login.accounts_title')).toBeNull();
		expect(document.body).toHaveClass('login-page', 'desktop-login');
		expect(sent.some((s) => s.url.startsWith('/api/auth/oidc/status'))).toBe(false);
		expect(go).not.toHaveBeenCalled();
	});

	test('the old desktop-mode cookie (desktop_mode) also gives the compact sign-in', () => {
		render(LoginView, { page: page({ desktop_mode: true }), query: readLoginQuery(''), go: vi.fn() });
		expect(screen.queryByLabelText(label('auth.remember_me'))).toBeNull();
	});

	test('the capacity badge shows the tier after a test', () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		render(LoginView, {
			page: page({ attestation: { tier: 'platinum', brand: 'Acme', badge_title: 'Tested', tier_label: '' } }),
			query: readLoginQuery(''),
			go: vi.fn()
		});
		const badge = document.querySelector('.nd-attest-badge')!;
		expect(badge).toHaveClass('nd-attest-tier-platinum');
		expect(badge).toHaveAttribute('title', 'Tested');
		expect(badge).toHaveTextContent('Acme');
	});
});

describe('forgot password', () => {
	test('the sign-in offers Forgot password only when the console can send mail', async () => {
		reply('/api/auth/password-reset/available', { body: { success: true, data: { available: true } } });
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		const linkEl = await screen.findByRole('link', { name: 'auth.forgot_password' });
		expect(linkEl.getAttribute('href')).toMatch(/\/set-password$/);
		cleanup();

		reply('/api/auth/password-reset/available', { body: { success: true, data: { available: false } } });
		render(LoginView, { page: page(), query: readLoginQuery(''), go: vi.fn() });
		await waitFor(() =>
			expect(sent.filter((s) => s.url === '/api/auth/password-reset/available')).toHaveLength(2)
		);
		expect(screen.queryByRole('link', { name: 'auth.forgot_password' })).toBeNull();
	});
});
