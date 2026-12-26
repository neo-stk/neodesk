/**
 * Your account › Passkeys and security keys: the list, adding one with the
 * password (the browser makes it, the server stores it), the recovery
 * codes of a first second factor, and removing one with the password or,
 * for an account without one, a passkey.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import Passkeys from '../../../src/lib/account/Passkeys.svelte';
import DialogHost from '#lib/ui/DialogHost.svelte';

type Reply = { status?: number; body: unknown };
let replies: Record<string, Reply[]>;
let sent: { method: string; url: string; body: Record<string, unknown> | null }[];
const reply = (key: string, ...r: Reply[]) => (replies[key] = [...(replies[key] ?? []), ...r]);

function list(passkeys: unknown[], over: Record<string, unknown> = {}): Reply {
	return {
		body: {
			success: true,
			data: {
				available: true,
				rp_id: 'console.example.com',
				passkeys,
				signin_allowed: true,
				required: false,
				needs_password: true,
				recovery_codes_left: 0,
				...over
			}
		}
	};
}

const laptop = {
	id: 7,
	name: 'Laptop',
	rp_id: 'console.example.com',
	passwordless: true,
	synced: true,
	created_at: '2025-11-29T07:06:40.000Z'
};

beforeEach(() => {
	replies = {};
	sent = [];
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: string, init?: RequestInit) => {
			const url = new URL(input, 'http://localhost');
			const method = init?.method ?? 'GET';
			sent.push({ method, url: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : null });
			const next = replies[method + ' ' + url.pathname]?.shift() ?? { status: 404, body: { success: false } };
			return new Response(JSON.stringify(next.body), {
				status: next.status ?? 200,
				headers: { 'Content-Type': 'application/json' }
			});
		})
	);
	vi.stubGlobal('isSecureContext', true);
	vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {});
	const bytes = (s: string) => new TextEncoder().encode(s).buffer;
	Object.defineProperty(navigator, 'credentials', {
		configurable: true,
		value: {
			get: vi.fn(),
			create: vi.fn(async () => ({
				id: 'bmV3',
				rawId: bytes('new'),
				type: 'public-key',
				authenticatorAttachment: 'platform',
				response: {
					clientDataJSON: bytes('{}'),
					attestationObject: bytes('att'),
					getTransports: () => ['internal']
				},
				getClientExtensionResults: () => ({ credProps: { rk: true } })
			}))
		}
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

test('adds a passkey with the password and shows the recovery codes of a first second factor', async () => {
	reply('GET /api/auth/passkeys', list([]), list([laptop]));
	reply('POST /api/auth/passkeys/register/options', {
		body: { success: true, options: { publicKey: { challenge: 'AAEC', user: { id: 'AQID', name: 'ada' } } } }
	});
	reply('POST /api/auth/passkeys/register', {
		body: { success: true, data: laptop, recovery_codes: ['AAAA-BBBB'] }
	});
	render(Passkeys);
	const user = userEvent.setup();
	await screen.findByText('account.passkeys_none');
	await user.click(screen.getByRole('button', { name: 'account.passkey_add' }));
	await user.type(screen.getByLabelText('account.passkey_name'), 'Laptop');
	await user.type(screen.getByLabelText('auth.password'), 'secret');
	await user.click(screen.getByRole('button', { name: 'account.passkey_add' }));
	await screen.findByText('Laptop');
	expect(screen.getByText(/AAAA-BBBB/)).toBeTruthy();
	expect(sent.find((s) => s.url === '/api/auth/passkeys/register/options')!.body).toEqual({
		password: 'secret'
	});
	expect(sent.find((s) => s.url === '/api/auth/passkeys/register')!.body).toMatchObject({
		name: 'Laptop',
		credential: { rawId: 'bmV3', response: { attestationObject: 'YXR0' } }
	});
});

test('new recovery codes stay when the list cannot be read again', async () => {
	reply('GET /api/auth/passkeys', list([]), { status: 500, body: { success: false } }, list([laptop]));
	reply('POST /api/auth/passkeys/register/options', {
		body: { success: true, options: { publicKey: { challenge: 'AAEC', user: { id: 'AQID', name: 'ada' } } } }
	});
	reply('POST /api/auth/passkeys/register', {
		body: { success: true, data: laptop, recovery_codes: ['AAAA-BBBB'] }
	});
	render(Passkeys);
	const user = userEvent.setup();
	await user.click(await screen.findByRole('button', { name: 'account.passkey_add' }));
	await user.type(screen.getByLabelText('auth.password'), 'secret');
	await user.click(screen.getByRole('button', { name: 'account.passkey_add' }));
	const retry = await screen.findByRole('button', { name: 'Retry' });
	expect(screen.getByText(/AAAA-BBBB/)).toBeTruthy();
	await user.click(retry);
	await screen.findByText('Laptop');
	expect(screen.getByText(/AAAA-BBBB/)).toBeTruthy();
});

test('removes a passkey only with the password', async () => {
	reply('GET /api/auth/passkeys', list([laptop]), list([]));
	reply('DELETE /api/auth/passkeys/7', { body: { success: true } });
	render(DialogHost);
	render(Passkeys);
	const user = userEvent.setup();
	await screen.findByText('Laptop');
	expect(sent.filter((s) => s.method === 'DELETE')).toEqual([]);
	await user.click(screen.getByRole('button', { name: 'account.passkey_remove' }));
	const dialog = await screen.findByRole('dialog');
	await user.type(within(dialog).getByLabelText('settings.current_password'), 'secret');
	await user.click(within(dialog).getByRole('button', { name: 'account.passkey_remove' }));
	await screen.findByText('account.passkeys_none');
	expect(sent.filter((s) => s.method === 'DELETE')).toEqual([
		{ method: 'DELETE', url: '/api/auth/passkeys/7', body: { password: 'secret' } }
	]);
});

test('an account without a password confirms the removal with a passkey', async () => {
	reply('GET /api/auth/passkeys', list([laptop], { needs_password: false }), list([]));
	reply('POST /api/auth/passkeys/confirm/options', {
		body: { success: true, options: { publicKey: { challenge: 'AAEC', allowCredentials: [] } } }
	});
	reply('POST /api/auth/passkeys/confirm', { body: { success: true, data: { proof: 'passkey:PROOF' } } });
	reply('DELETE /api/auth/passkeys/7', { body: { success: true } });
	const bytes = (s: string) => new TextEncoder().encode(s).buffer;
	vi.mocked(navigator.credentials.get).mockResolvedValue({
		id: 'a2V5',
		rawId: bytes('key'),
		type: 'public-key',
		authenticatorAttachment: 'platform',
		response: {
			clientDataJSON: bytes('{}'),
			authenticatorData: bytes('a'),
			signature: bytes('s'),
			userHandle: null
		},
		getClientExtensionResults: () => ({})
	} as unknown as PublicKeyCredential);
	render(DialogHost);
	render(Passkeys);
	const user = userEvent.setup();
	await screen.findByText('Laptop');
	await user.click(screen.getByRole('button', { name: 'account.passkey_remove' }));
	const dialog = await screen.findByRole('dialog');
	expect(within(dialog).queryByLabelText('settings.current_password')).toBeNull();
	await user.click(within(dialog).getByRole('button', { name: 'account.passkey_remove' }));
	await screen.findByText('account.passkeys_none');
	expect(sent.filter((s) => s.method === 'DELETE')).toEqual([
		{ method: 'DELETE', url: '/api/auth/passkeys/7', body: { code: 'passkey:PROOF' } }
	]);
});

test('a page without HTTPS and a host name says so and offers no Add', async () => {
	reply('GET /api/auth/passkeys', list([], { available: false, rp_id: '' }));
	render(Passkeys);
	await screen.findByText('auth.passkey_unavailable');
	expect(screen.queryByRole('button', { name: 'account.passkey_add' })).toBeNull();
});
