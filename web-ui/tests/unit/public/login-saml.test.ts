/**
 * The sign-in page with SAML: a button to the identity provider when the
 * server has SAML on, with the return path; while password sign-in is
 * off (A286) the password form and its reset link are gone and the page
 * says why; a server without SAML (or older than it) leaves the page as
 * it was.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { readLoginQuery } from '../../../src/lib/public/login.ts';
import { loginPage } from './login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

let replies: Record<string, { status?: number; body: unknown }>;

beforeEach(() => {
	replies = {};
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: string) => {
			const url = new URL(input, 'http://localhost');
			const next = replies[url.pathname] ?? { status: 404, body: { success: false } };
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

describe('SAML on the sign-in page', () => {
	test('a button to the identity provider, with the page to return to', async () => {
		replies['/api/auth/saml/status'] = {
			body: { success: true, enabled: true, display_name: 'Example', password_signin: true }
		};
		render(LoginView, { page: loginPage(), query: readLoginQuery('?return=%2Fdevices'), go: vi.fn() });
		const button = await screen.findByRole('link', { name: 'auth.login_sso_with' });
		expect(button.getAttribute('href')).toBe('/api/auth/saml/login?return=%2Fdevices');
		expect(screen.getByLabelText('auth.password')).toBeVisible();
	});

	test('while password sign-in is off, the password form is gone and the page says so', async () => {
		replies['/api/auth/saml/status'] = {
			body: { success: true, enabled: true, display_name: '', password_signin: false }
		};
		replies['/api/auth/password-reset/available'] = { body: { success: true, available: true } };
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go: vi.fn() });
		expect(await screen.findByText('auth.saml_password_signin_off')).toBeVisible();
		expect(screen.getByLabelText('auth.password')).not.toBeVisible();
		expect(screen.queryByRole('link', { name: 'auth.forgot_password' })).toBeNull();
		expect(screen.getByRole('link', { name: 'auth.login_sso' })).toBeVisible();
		// Nothing before the button to say 'or' to
		expect(screen.queryByText('auth.or')).toBeNull();
	});

	test('a server without SAML, or older than it, changes nothing', async () => {
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go: vi.fn() });
		expect(await screen.findByLabelText('auth.password')).toBeVisible();
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByRole('link', { name: /auth\.login_sso/ })).toBeNull();
		expect(screen.queryByText('auth.saml_password_signin_off')).toBeNull();
	});

	test('an error the identity provider sign-in sent back is shown', async () => {
		render(LoginView, { page: loginPage(), query: readLoginQuery('?error=saml_no_account'), go: vi.fn() });
		expect(await screen.findByText('auth.oidc_error')).toBeVisible();
	});
});
