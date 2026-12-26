/**
 * Accessible authentication (WCAG 3.3.8): a two-factor code can be pasted
 * as authenticator apps and password managers show it, with a space or a
 * dash in the middle, and it is not cut short.
 */
import { render, screen, waitFor } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { describe, expect, test, vi } from 'vitest';
import { readLoginQuery } from '../../../src/lib/public/login.ts';
import { loginPage, posted, reply, serveLogin } from './login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

serveLogin();

describe('pasting a two-factor code', () => {
	for (const pasted of ['123 456', '123-456', ' 123456 ']) {
		test(`"${pasted}" sends all six digits`, async () => {
			reply('/api/auth/oidc/status', { body: { enabled: false } });
			reply('/api/auth/login', { body: { success: true, totp_required: true } });
			reply('/api/auth/totp/verify', { body: { success: true, redirect: '/devices' } });
			const go = vi.fn();
			render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
			const user = userEvent.setup();
			await user.type(screen.getByLabelText('auth.username'), 'demo');
			await user.type(screen.getByLabelText('auth.password'), 'secret{Enter}');
			const code = await screen.findByLabelText('auth.totp_code');
			await waitFor(() => expect(code).toHaveFocus());
			await user.paste(pasted);
			await waitFor(() => expect(posted('/api/auth/totp/verify')[0]).toMatchObject({ code: '123456' }));
		});
	}
});
