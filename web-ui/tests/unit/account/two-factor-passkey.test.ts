/**
 * Your account › Two-factor sign-in with a passkey (#613): password
 * sign-in asks for a passkey as the second factor, so an account with a
 * passkey and no authenticator app has two-factor sign-in on. The card
 * says so and offers the app as an extra, instead of "Two-factor sign-in
 * is off". Without a passkey it stays off.
 */
import { cleanup, render } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/account'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	beforeNavigate: vi.fn(),
	pushState: vi.fn(),
	replaceState: vi.fn()
}));

import Page from '../../../src/routes/(console)/account/+page.svelte';
import { ownPasskeys } from '../../../src/lib/account/own-passkeys.svelte.ts';
import { session, type User } from '../../../src/lib/state/session.svelte.ts';

const laptop = {
	id: 7,
	name: 'Laptop',
	rp_id: 'console.example.com',
	passwordless: true,
	synced: true,
	created_at: '2025-11-29T07:06:40.000Z'
};

function serve(passkeys: unknown[]) {
	vi.stubGlobal('fetch', async (input: string) => {
		const url = new URL(input, location.origin);
		const data =
			url.pathname === '/api/auth/totp/status'
				? { success: true, enabled: false, disable_with: 'password' }
				: url.pathname === '/api/auth/passkeys'
					? {
							success: true,
							data: {
								available: true,
								rp_id: 'console.example.com',
								passkeys,
								signin_allowed: true,
								required: false,
								needs_password: true,
								recovery_codes_left: 10
							}
						}
					: { success: true, data: [] };
		return Response.json(data);
	});
}

beforeEach(() => {
	session.user = { id: 7, username: 'hank', role: 'viewer' } as User;
	ownPasskeys.count = null;
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.user = null;
});

const card = () => document.getElementById('two-factor')!;

test('with a passkey the card says two-factor sign-in is on and offers the app as an extra', async () => {
	serve([laptop]);
	render(Page);
	await vi.waitFor(() => expect(card().textContent).toContain('settings.signin.totp_passkey_on'), {
		timeout: 5000
	});
	expect(card().textContent).toContain('settings.signin.totp_passkey_desc');
	expect(card().textContent).toContain('settings.signin.totp_add_app');
	expect(card().textContent).not.toContain('settings.signin.totp_off');
	expect(card().textContent).not.toContain('settings.totp_disabled_desc');
});

test('without a passkey or an app it is off', async () => {
	serve([]);
	render(Page);
	// once the passkeys have loaded, not only before
	await vi.waitFor(() => expect(ownPasskeys.count).toBe(0), { timeout: 5000 });
	await vi.waitFor(() => expect(card().textContent).toContain('settings.signin.totp_off'));
	expect(card().textContent).toContain('settings.totp_disabled_desc');
	expect(card().textContent).not.toContain('settings.signin.totp_passkey_on');
});
