import { render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import {
	creationOptions,
	credentialJSON,
	fromBase64url,
	requestOptions,
	toBase64url
} from '../../../src/lib/api/passkeys.ts';
import { readLoginQuery } from '../../../src/lib/public/login.ts';
import { loginPage, posted, reply, serveLogin } from './login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginView = (await import('../../../src/lib/public/LoginView.svelte')).default;

/** A browser answer as navigator.credentials.get returns it */
function assertion(): PublicKeyCredential {
	const bytes = (s: string) => new TextEncoder().encode(s).buffer;
	return {
		id: 'Y3JlZA',
		rawId: bytes('cred'),
		type: 'public-key',
		authenticatorAttachment: 'platform',
		response: {
			clientDataJSON: bytes('{"type":"webauthn.get"}'),
			authenticatorData: bytes('auth'),
			signature: bytes('sig'),
			userHandle: bytes('user')
		},
		getClientExtensionResults: () => ({})
	} as unknown as PublicKeyCredential;
}

const OPTIONS = {
	success: true,
	options: { publicKey: { challenge: 'AAEC', rpId: 'console.example.com', allowCredentials: [] } }
};

serveLogin();
beforeEach(() => {
	vi.stubGlobal('isSecureContext', true);
	vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {});
	Object.defineProperty(navigator, 'credentials', {
		configurable: true,
		value: { get: vi.fn(async () => assertion()), create: vi.fn() }
	});
});

describe('the WebAuthn glue', () => {
	test('base64url round-trips bytes the browser and the server exchange', () => {
		const bytes = new Uint8Array([0, 1, 2, 250, 251, 252, 253, 254, 255]);
		const text = toBase64url(bytes);
		expect(text).toBe('AAEC-vv8_f7_');
		expect(new Uint8Array(fromBase64url(text))).toEqual(bytes);
	});

	test('the options get their challenge, user id and credential ids as bytes', () => {
		const create = creationOptions({
			publicKey: {
				challenge: 'AAEC',
				user: { id: 'AQID', name: 'ada', display_name: 'ada' },
				excludeCredentials: [{ id: 'BAUG', type: 'public-key' }]
			}
		});
		expect(new Uint8Array(create.publicKey!.challenge as ArrayBuffer)).toEqual(new Uint8Array([0, 1, 2]));
		expect(new Uint8Array(create.publicKey!.user.id as ArrayBuffer)).toEqual(new Uint8Array([1, 2, 3]));
		expect(new Uint8Array(create.publicKey!.excludeCredentials![0]!.id as ArrayBuffer)).toEqual(
			new Uint8Array([4, 5, 6])
		);
		const get = requestOptions({
			publicKey: { challenge: 'AAEC', allowCredentials: [{ id: 'BAUG', type: 'public-key' }] }
		});
		expect(new Uint8Array(get.publicKey!.allowCredentials![0]!.id as ArrayBuffer)).toEqual(
			new Uint8Array([4, 5, 6])
		);
	});

	test('an answer goes to the server as JSON with its bytes in base64url', () => {
		const json = credentialJSON(assertion());
		expect(json).toMatchObject({
			id: 'Y3JlZA',
			rawId: 'Y3JlZA',
			type: 'public-key',
			response: { authenticatorData: 'YXV0aA', signature: 'c2ln', userHandle: 'dXNlcg' },
			clientExtensionResults: {}
		});
	});
});

describe('signing in with a passkey', () => {
	test('without a user name: the passkey signs in and the page goes on', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/passkeys/signin/options', { body: OPTIONS });
		reply('/api/auth/passkeys/signin', {
			body: { success: true, user: { username: 'ada' }, redirect: '/devices' }
		});
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
		await userEvent.click(screen.getByRole('button', { name: 'auth.passkey_sign_in' }));
		await vi.waitFor(() => expect(go).toHaveBeenCalledWith('/devices'));
		expect(posted('/api/auth/passkeys/signin/options')).toEqual([{}]);
		const body = posted('/api/auth/passkeys/signin')[0]!;
		expect(body.credential).toMatchObject({ id: 'Y3JlZA', response: { signature: 'c2ln' } });
		expect(body.step).toBeUndefined();
	});

	test('as the second step: an account whose only factor is a passkey gets no code field', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', {
			body: { success: true, totp_required: true, methods: ['passkey', 'recovery'] }
		});
		reply('/api/auth/passkeys/signin/options', { body: OPTIONS });
		reply('/api/auth/passkeys/signin', { body: { success: true, user: { username: 'ada' }, redirect: '/' } });
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText('auth.username'), 'ada');
		await userEvent.type(screen.getByLabelText('auth.password'), 'secret');
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		await screen.findByRole('button', { name: 'auth.passkey_use' });
		expect(screen.queryByLabelText('auth.totp_code')).toBeNull();
		expect(screen.getByRole('button', { name: 'auth.totp_use_recovery' })).toBeTruthy();
		await userEvent.click(screen.getByRole('button', { name: 'auth.passkey_use' }));
		await vi.waitFor(() => expect(go).toHaveBeenCalledWith('/'));
		expect(posted('/api/auth/passkeys/signin/options')).toEqual([{ step: 'second' }]);
		expect(posted('/api/auth/passkeys/signin')[0]).toMatchObject({ step: 'second' });
	});

	test('a server before passkeys names no methods: the code field as before, no passkey button', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, totp_required: true } });
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go: vi.fn() });
		await userEvent.type(screen.getByLabelText('auth.username'), 'ada');
		await userEvent.type(screen.getByLabelText('auth.password'), 'secret');
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		await screen.findByLabelText('auth.totp_code');
		expect(screen.queryByRole('button', { name: 'auth.passkey_use' })).toBeNull();
	});

	test('a closed browser dialog says so and stays on the page', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/passkeys/signin/options', { body: OPTIONS });
		(navigator.credentials.get as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
			new DOMException('closed', 'NotAllowedError')
		);
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
		await userEvent.click(screen.getByRole('button', { name: 'auth.passkey_sign_in' }));
		await screen.findByText('auth.passkey_cancelled');
		expect(go).not.toHaveBeenCalled();
		expect(posted('/api/auth/passkeys/signin')).toEqual([]);
	});

	test('a role that must use a passkey adds one before the sign-in ends', async () => {
		reply('/api/auth/oidc/status', { body: { enabled: false } });
		reply('/api/auth/login', { body: { success: true, passkey_setup_required: true } });
		reply('/api/auth/passkeys/register/options', {
			body: {
				success: true,
				options: { publicKey: { challenge: 'AAEC', user: { id: 'AQID', name: 'ada' } } }
			}
		});
		reply('/api/auth/passkeys/register', {
			body: { success: true, redirect: '/', recovery_codes: ['AAAA-BBBB'] }
		});
		(navigator.credentials.create as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
			...assertion(),
			response: {
				clientDataJSON: new TextEncoder().encode('{}').buffer,
				attestationObject: new TextEncoder().encode('att').buffer,
				getTransports: () => ['internal']
			}
		});
		const go = vi.fn();
		render(LoginView, { page: loginPage(), query: readLoginQuery(''), go });
		await userEvent.type(screen.getByLabelText('auth.username'), 'ada');
		await userEvent.type(screen.getByLabelText('auth.password'), 'secret');
		await userEvent.click(screen.getByRole('button', { name: 'auth.login' }));
		await screen.findByRole('heading', { name: 'auth.passkey_setup_title' });
		await userEvent.type(screen.getByLabelText('account.passkey_name'), 'Laptop');
		await userEvent.click(screen.getByRole('button', { name: 'account.passkey_add' }));
		await screen.findByText('AAAA-BBBB');
		expect(posted('/api/auth/passkeys/register')[0]).toMatchObject({
			name: 'Laptop',
			credential: { response: { attestationObject: 'YXR0', transports: ['internal'] } }
		});
		expect(go).not.toHaveBeenCalled();
	});
});
