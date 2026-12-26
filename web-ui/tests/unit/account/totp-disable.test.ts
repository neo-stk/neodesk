/**
 * Turning two-factor sign-in off on Your account (L112): a directory or
 * single sign-on account, which has no password here, gives a current code;
 * a local account its password.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { session, type User } from '../../../src/lib/state/session.svelte.ts';
import { Reply, serve } from '../settings/serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

let server: ReturnType<typeof serve>;
let disableWith: string;

beforeEach(() => {
	disableWith = 'code';
	session.user = { id: 7, username: 'demo', role: 'viewer' } as User;
	server = serve({
		'GET /api/auth/totp/status': () => new Reply({ success: true, enabled: true, disable_with: disableWith })
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.user = null;
});

test('a directory account turns it off with a current code', async () => {
	const PasswordAndTwoFactor = (await import('../../../src/lib/account/PasswordAndTwoFactor.svelte')).default;
	render(PasswordAndTwoFactor);
	await userEvent.click(await screen.findByRole('button', { name: 'settings.signin.totp_turn_off' }));
	expect(document.getElementById('totp-disable-password')).toBeNull();
	await userEvent.type(document.getElementById('totp-disable-code') as HTMLElement, '123456');
	await userEvent.click(screen.getByRole('button', { name: 'settings.signin.totp_turn_off' }));
	await screen.findByText('settings.totp_disabled_success');
	expect(server.sent('POST', '/api/auth/totp/disable')).toEqual([{ code: '123456' }]);
}, 30_000);

test('a local account turns it off with its password', async () => {
	disableWith = 'password';
	const PasswordAndTwoFactor = (await import('../../../src/lib/account/PasswordAndTwoFactor.svelte')).default;
	render(PasswordAndTwoFactor);
	await userEvent.click(await screen.findByRole('button', { name: 'settings.signin.totp_turn_off' }));
	expect(document.getElementById('totp-disable-code')).toBeNull();
	await userEvent.type(document.getElementById('totp-disable-password') as HTMLElement, 'secret');
	await userEvent.click(screen.getByRole('button', { name: 'settings.signin.totp_turn_off' }));
	await screen.findByText('settings.totp_disabled_success');
	expect(server.sent('POST', '/api/auth/totp/disable')).toEqual([{ password: 'secret' }]);
}, 30_000);
