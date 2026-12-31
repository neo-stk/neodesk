/**
 * First-run VM appliance setup form on /login when setup_needed is true.
 */
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { LoginPage } from '../../../src/lib/api/signin.ts';
import { readLoginQuery } from '../../../src/lib/public/login.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

function setupPage(): LoginPage {
	return {
		success: true,
		csrf_token: 'tok',
		app_name: 'NeoDesk',
		app_version: '4.1.0',
		desktop_mode: false,
		signed_in: false,
		setup_needed: true,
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
			show_powered_by: true
		},
		languages: [{ code: 'en', name: 'English', native: 'English', flag: '', rtl: false }],
		attestation: null
	};
}

/** The sign-in after the setup fails */
let loginFails = false;
/** Somebody set the server up already */
let alreadyDone = false;

let sent: Array<{ path: string; body: Record<string, unknown> | null }> = [];

beforeEach(() => {
	sent = [];
	loginFails = false;
	alreadyDone = false;
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: string, init?: RequestInit) => {
			const url = new URL(input, 'http://localhost');
			const body = init?.body ? JSON.parse(String(init.body)) : null;
			sent.push({ path: url.pathname, body });
			if (url.pathname === '/api/setup' && alreadyDone) {
				return new Response(JSON.stringify({ success: false, error: 'done', code: 'setup_already_done' }), {
					status: 409,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			if (url.pathname === '/api/auth/login' && loginFails) throw new TypeError('Failed to fetch');
			if (url.pathname === '/api/setup') {
				return new Response(
					JSON.stringify({ success: true, user: { id: 1, username: 'admin', role: 'admin' } }),
					{ status: 201, headers: { 'Content-Type': 'application/json' } }
				);
			}
			if (url.pathname === '/api/auth/login') {
				return new Response(JSON.stringify({ success: true, redirect: '/' }), {
					status: 200,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			return new Response(JSON.stringify({ success: false }), {
				status: 404,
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

const label = (text: string) => new RegExp('^' + text.replaceAll('.', '\\.'));

describe('LoginView first-run VM setup', () => {
	test('renders setup form when setup_needed is true and signs in after creating admin', async () => {
		const go = vi.fn();
		render(LoginView, { page: setupPage(), query: readLoginQuery(''), go });

		expect(screen.getByRole('heading', { name: 'setup.title' })).toBeInTheDocument();
		await userEvent.type(screen.getByLabelText(label('setup.code')), 'ABCD-EFGH-2345');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'Setup-Pass-1!');
		await userEvent.type(screen.getByLabelText(label('setup.confirm_password')), 'Setup-Pass-1!');
		await userEvent.click(screen.getByRole('button', { name: 'setup.save' }));

		await waitFor(() => expect(go).toHaveBeenCalledWith('/'));
		expect(sent[0]).toEqual({
			path: '/api/setup',
			body: { username: 'admin', password: 'Setup-Pass-1!', setup_code: 'ABCD-EFGH-2345' }
		});
		expect(sent[1]?.path).toBe('/api/auth/login');
	});

	test.each([
		['the sign-in after the setup fails', () => (loginFails = true)],
		['the server says it is set up already', () => (alreadyDone = true)]
	])('goes on to the sign-in form when %s', async (_name, arrange) => {
		arrange();
		render(LoginView, { page: setupPage(), query: readLoginQuery(''), go: vi.fn() });
		await userEvent.type(screen.getByLabelText(label('setup.code')), 'ABCD-EFGH-2345');
		await userEvent.type(screen.getByLabelText(label('auth.password')), 'Setup-Pass-1!');
		await userEvent.type(screen.getByLabelText(label('setup.confirm_password')), 'Setup-Pass-1!');
		await userEvent.click(screen.getByRole('button', { name: 'setup.save' }));

		expect(await screen.findByRole('heading', { name: 'auth.login_title' })).toBeInTheDocument();
		expect(screen.queryByRole('button', { name: 'setup.save' })).toBeNull();
		expect(screen.getByLabelText(label('auth.username'))).toHaveValue('admin');
		expect(screen.getByRole('alert')).toBeInTheDocument();
	});
});
