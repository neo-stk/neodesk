import { render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { describe, expect, test, vi } from 'vitest';
import { readLoginQuery } from '../../../src/lib/public/login.ts';
import { loginPage, posted, reply, serveLogin } from './login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

serveLogin();

describe('a new password at sign-in, as an admin asked', () => {
	test('after the password the person sets a new one, then the sign-in goes on', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, password_change_required: true } });
		reply('/api/auth/password/required', { body: { success: true, redirect: '/tickets' } });
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery('?return=%2Ftickets'), go });
		await userEvent.type(screen.getByLabelText('auth.username'), 'demo');
		await userEvent.type(screen.getByLabelText('auth.password'), 'Temp-Pass-1{Enter}');

		expect(await screen.findByRole('heading', { name: 'auth.change_required_title' })).toBeInTheDocument();
		await userEvent.type(screen.getByLabelText('users.new_password'), 'Chosen-Pass-1!');
		await userEvent.type(screen.getByLabelText('password_link.repeat_password'), 'Chosen-Pass-2!');
		await userEvent.click(screen.getByRole('button', { name: 'auth.change_required_save' }));
		expect(await screen.findByText('password_link.passwords_differ')).toBeInTheDocument();
		expect(posted('/api/auth/password/required')).toEqual([]);

		await userEvent.clear(screen.getByLabelText('password_link.repeat_password'));
		await userEvent.type(screen.getByLabelText('password_link.repeat_password'), 'Chosen-Pass-1!');
		await userEvent.click(screen.getByRole('button', { name: 'auth.change_required_save' }));
		await vi.waitFor(() => expect(go).toHaveBeenCalledWith('/tickets'));
		expect(posted('/api/auth/password/required')).toEqual([
			{ new_password: 'Chosen-Pass-1!', confirm_password: 'Chosen-Pass-1!', return: '/tickets' }
		]);
	}, 30_000);

	test('with a second factor the code comes first; a mandatory set-up comes after', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_required: true } });
		reply('/api/auth/totp/verify', { body: { success: true, password_change_required: true } });
		reply('/api/auth/password/required', { body: { success: true, totp_setup_required: true } });
		reply('/api/auth/totp/required/setup', { body: { success: true, qr_code: '', secret: 'GEZDGNBV' } });
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText('auth.username'), 'demo');
		await userEvent.type(screen.getByLabelText('auth.password'), 'Temp-Pass-1{Enter}');
		await userEvent.type(await screen.findByLabelText('auth.totp_code'), '123456');
		expect(await screen.findByRole('heading', { name: 'auth.change_required_title' })).toBeInTheDocument();
		await userEvent.type(screen.getByLabelText('users.new_password'), 'Chosen-Pass-1!');
		await userEvent.type(screen.getByLabelText('password_link.repeat_password'), 'Chosen-Pass-1!{Enter}');
		expect(
			await screen.findByRole('heading', { name: 'auth.totp_setup_required_title' })
		).toBeInTheDocument();
		expect(go).not.toHaveBeenCalled();
	}, 30_000);
});
