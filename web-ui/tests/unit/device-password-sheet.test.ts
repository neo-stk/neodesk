/**
 * The device password sheet: says when the computer's client can't take a
 * password from the console, offers Show only to an account that may and
 * has a second factor, sends the account's password and code with Show,
 * and hides the revealed password again after the time the server names.
 * An account whose second factor is a passkey confirms Show with it.
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { DevicePasswordStatus } from '../../src/lib/api/devicePassword.ts';

const api = vi.hoisted(() => ({
	status: null as unknown,
	reveal: vi.fn(),
	passkeys: true,
	confirm: vi.fn()
}));

vi.mock('../../src/lib/api/passkeys.ts', () => ({
	passkeysSupported: () => api.passkeys,
	confirmWithPasskey: api.confirm,
	PasskeyCancelled: class PasskeyCancelled extends Error {}
}));

vi.mock('../../src/lib/api/devicePassword.ts', () => ({
	getDevicePassword: async () => api.status,
	setDevicePassword: async () => api.status,
	removeDevicePassword: async () => api.status,
	revealPassword: api.reveal,
	getPasswordPolicy: async () => null,
	savePasswordPolicy: async () => null
}));

import DevicePasswordSheet from '../../src/lib/devices/dialogs/DevicePasswordSheet.svelte';

function status(over: Partial<DevicePasswordStatus>): DevicePasswordStatus {
	return {
		available: true,
		set: true,
		op: 'set',
		state: 'applied',
		state_reason: '',
		source: 'generated',
		reason: 'manual',
		set_at: '2026-11-29T10:00:00Z',
		set_by: 'boss',
		applied_at: '2026-11-29T10:01:00Z',
		changed_at: '',
		client: 'capable',
		policy: null,
		may_set: true,
		may_use: true,
		may_show: true,
		show_needs: { password: true, code: true, passkey: false, app: true },
		...over
	} as DevicePasswordStatus;
}

function open() {
	render(DevicePasswordSheet, { device: { id: '900100020' }, settle: () => {} });
}

beforeEach(() => {
	api.reveal.mockReset();
	api.confirm.mockReset();
	api.passkeys = true;
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

// t() answers with the key in the unit tests
describe('device password sheet', () => {
	test('a computer that waits for its administrator: says so, and a password can be set for later', async () => {
		api.status = status({ waits_for_administrator: true, state: 'pending' });
		open();
		expect(await screen.findByText('devices.waits_for_administrator')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'devices.device_password_generate' })).toBeTruthy();
		cleanup();
		api.status = status({ waits_for_administrator: false });
		open();
		expect(await screen.findByText('devices.device_password_state_applied')).toBeTruthy();
		expect(screen.queryByText('devices.waits_for_administrator')).toBeNull();
	});

	test('a RustDesk client: says it cannot take a password from the console', async () => {
		api.status = status({ client: 'stock', set: false, op: '', state: '' });
		open();
		expect(await screen.findByText('devices.device_password_client_stock')).toBeTruthy();
		expect(screen.getByText('devices.device_password_state_none')).toBeTruthy();
		// It can't take one, so the sheet doesn't offer Set or Generate (#615)
		expect(screen.queryByRole('button', { name: 'devices.device_password_set' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'devices.device_password_generate' })).toBeNull();
		expect(screen.queryByLabelText('devices.device_password_new')).toBeNull();
	});

	test('a client that needs an update still offers Set: it takes the password once updated', async () => {
		api.status = status({ client: 'needs_update', set: false, op: '', state: '' });
		open();
		expect(await screen.findByText('devices.device_password_client_update')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'devices.device_password_set' })).toBeTruthy();
	});

	test('no Show without the permission, and only a hint without a second factor', async () => {
		api.status = status({ may_show: false });
		open();
		await screen.findByText('devices.device_password_state_applied');
		expect(screen.queryByText('devices.device_password_show_desc')).toBeNull();
		cleanup();
		api.status = status({ show_needs: { password: true, code: false, passkey: false, app: false } });
		open();
		expect(await screen.findByText('devices.device_password_show_needs_2fa')).toBeTruthy();
		expect(screen.queryByLabelText('devices.device_password_code')).toBeNull();
	});

	test('Show sends the password and the code, shows the answer and hides it after the given time', async () => {
		api.status = status({});
		api.reveal.mockResolvedValue({ password: 'abcd-efgh-jkmn-pqrs', hideAfter: 30 });
		open();
		const pass = await screen.findByLabelText('devices.device_password_your_password');
		await fireEvent.input(pass, { target: { value: 'my own password' } });
		await fireEvent.input(screen.getByLabelText('devices.device_password_code'), {
			target: { value: ' 123456 ' }
		});
		vi.useFakeTimers();
		await fireEvent.click(screen.getByRole('button', { name: 'devices.device_password_show' }));
		await vi.waitFor(() => expect(screen.getByText('abcd-efgh-jkmn-pqrs')).toBeTruthy());
		expect(api.reveal).toHaveBeenCalledWith('900100020', { password: 'my own password', code: '123456' });
		await vi.advanceTimersByTimeAsync(29_000);
		expect(screen.queryByText('abcd-efgh-jkmn-pqrs')).toBeTruthy();
		await vi.advanceTimersByTimeAsync(2_000);
		expect(screen.queryByText('abcd-efgh-jkmn-pqrs')).toBeNull();
	});
	test('an account with only a passkey confirms Show with it: its proof goes as the code', async () => {
		api.status = status({ show_needs: { password: true, code: true, passkey: true, app: false } });
		api.confirm.mockResolvedValue('passkey-proof');
		api.reveal.mockResolvedValue({ password: 'abcd-efgh-jkmn-pqrs', hideAfter: 30 });
		open();
		expect(await screen.findByText('devices.device_password_passkey_note')).toBeTruthy();
		expect(screen.queryByLabelText('devices.device_password_code')).toBeNull();
		expect(screen.queryByText('impersonation.use_app_code')).toBeNull();
		await fireEvent.input(screen.getByLabelText('devices.device_password_your_password'), {
			target: { value: 'my own password' }
		});
		await fireEvent.click(screen.getByRole('button', { name: 'devices.device_password_show' }));
		await vi.waitFor(() => expect(screen.getByText('abcd-efgh-jkmn-pqrs')).toBeTruthy());
		expect(api.confirm).toHaveBeenCalledTimes(1);
		expect(api.reveal).toHaveBeenCalledWith('900100020', {
			password: 'my own password',
			code: 'passkey-proof'
		});
	});

	test('a closed passkey dialog says so and asks the server nothing', async () => {
		api.status = status({ show_needs: { password: false, code: true, passkey: true, app: false } });
		const { PasskeyCancelled } = await import('../../src/lib/api/passkeys.ts');
		api.confirm.mockRejectedValue(new PasskeyCancelled());
		open();
		await screen.findByText('devices.device_password_passkey_note');
		await fireEvent.click(screen.getByRole('button', { name: 'devices.device_password_show' }));
		expect(await screen.findByText('auth.passkey_cancelled')).toBeTruthy();
		expect(api.reveal).not.toHaveBeenCalled();
	});

	test('only a passkey but none in this browser: says why and Show stays off', async () => {
		api.passkeys = false;
		api.status = status({ show_needs: { password: true, code: true, passkey: true, app: false } });
		open();
		expect(await screen.findByText('auth.passkey_unavailable')).toBeTruthy();
		const button = screen.getByRole('button', { name: 'devices.device_password_show' }) as HTMLButtonElement;
		expect(button.disabled).toBe(true);
	});

	test('passkey and app: the code field first, and a switch to the passkey and back', async () => {
		api.status = status({ show_needs: { password: true, code: true, passkey: true, app: true } });
		open();
		await screen.findByLabelText('devices.device_password_code');
		await fireEvent.click(screen.getByRole('button', { name: 'impersonation.use_passkey' }));
		expect(screen.getByText('devices.device_password_passkey_note')).toBeTruthy();
		expect(screen.queryByLabelText('devices.device_password_code')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'impersonation.use_app_code' }));
		expect(screen.getByLabelText('devices.device_password_code')).toBeTruthy();
	});
});
