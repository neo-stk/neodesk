import { render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { describe, expect, test, vi } from 'vitest';
import { readLoginQuery } from '../../../src/lib/public/login.ts';
import { loginPage, posted, reply, serveLogin } from './login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

serveLogin();

describe('mandatory two-factor sign-in (A153)', () => {
	test('an account without it sets it up after the password, sees its recovery codes once, then goes on', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_setup_required: true } });
		reply('/api/auth/totp/required/setup', {
			body: {
				success: true,
				qr_code: 'data:image/png;base64,AAAA',
				secret: 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ'
			}
		});
		reply('/api/auth/totp/required/enable', {
			status: 401,
			body: { success: false, error: 'Invalid code.' }
		});
		reply('/api/auth/totp/required/enable', {
			body: { success: true, redirect: '/tickets', recovery_codes: ['AAAA-BBBB', 'CCCC-DDDD'] }
		});
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery('?return=%2Ftickets'), go });
		await userEvent.type(screen.getByLabelText('auth.username'), 'demo');
		await userEvent.type(screen.getByLabelText('auth.password'), 'secret{Enter}');

		expect(
			await screen.findByRole('heading', { name: 'auth.totp_setup_required_title' })
		).toBeInTheDocument();
		expect(await screen.findByRole('img', { name: 'settings.signin.totp_qr_alt' })).toHaveAttribute(
			'src',
			'data:image/png;base64,AAAA'
		);
		expect(screen.getByText('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ')).toBeInTheDocument();
		await userEvent.type(screen.getByLabelText('auth.totp_code'), '111111');
		expect(await screen.findByRole('alert')).toHaveTextContent('Invalid code.');
		await userEvent.type(screen.getByLabelText('auth.totp_code'), '222222');
		expect(posted('/api/auth/totp/required/enable')).toEqual([
			{ code: '111111', return: '/tickets' },
			{ code: '222222', return: '/tickets' }
		]);

		expect(await screen.findByText(/AAAA-BBBB/)).toBeInTheDocument();
		expect(screen.getByText(/CCCC-DDDD/)).toBeInTheDocument();
		expect(go).not.toHaveBeenCalled();
		await userEvent.click(screen.getByRole('button', { name: 'settings.signin.recovery_saved' }));
		expect(go).toHaveBeenCalledWith('/tickets');
	}, 30_000);
});
