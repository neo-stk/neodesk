/**
 * New recovery codes on Your account (L111): with two-factor sign-in on,
 * a current code makes eight new ones, shown once.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { session, type User } from '../../../src/lib/state/session.svelte.ts';
import { Reply, serve } from '../settings/serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

let server: ReturnType<typeof serve>;

beforeEach(() => {
	session.user = { id: 7, username: 'demo', role: 'viewer' } as User;
	server = serve({
		'GET /api/auth/totp/status': new Reply({ success: true, enabled: true }),
		'POST /api/auth/totp/recovery-codes': new Reply({
			success: true,
			recovery_codes: ['AAAA-BBBB', 'CCCC-DDDD']
		})
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.user = null;
});

test('a current code makes new recovery codes and the tab shows them', async () => {
	const PasswordAndTwoFactor = (await import('../../../src/lib/account/PasswordAndTwoFactor.svelte')).default;
	render(PasswordAndTwoFactor);
	await userEvent.click(await screen.findByRole('button', { name: 'settings.signin.recovery_new' }));
	await userEvent.type(screen.getByLabelText('auth.totp_code'), '123456');
	await userEvent.click(screen.getByRole('button', { name: 'settings.signin.recovery_new' }));
	expect(await screen.findByText('settings.signin.recovery_renewed')).toBeInTheDocument();
	expect(screen.getByText(/AAAA-BBBB/)).toBeInTheDocument();
	expect(server.sent('POST', '/api/auth/totp/recovery-codes')).toEqual([{ code: '123456' }]);
}, 30_000);
