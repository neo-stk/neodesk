/**
 * The access rule's form: each client setting is its three choices side by
 * side (client decides, on, off), one click to change, and Save sends only
 * the settings that are on or off.
 */
import { cleanup, render, screen, waitFor, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import StrategySheet from '../../src/routes/(console)/devices/StrategySheet.svelte';
import type { Strategy } from '../../src/lib/api/strategies.ts';
import { session } from '../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

let posted: { method: string; path: string; body: unknown }[] = [];

beforeEach(() => {
	posted = [];
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		const method = init.method ?? 'GET';
		if (method !== 'GET')
			posted.push({
				method,
				path: url.pathname,
				body: typeof init.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined
			});
		const data = url.pathname === '/api/user-groups' ? { success: true, data: [] } : { success: true };
		return {
			ok: true,
			status: 200,
			redirected: false,
			url: url.href,
			headers: new Headers({ 'content-type': 'application/json' }),
			json: async () => data,
			text: async () => JSON.stringify(data)
		} as unknown as Response;
	});
});

afterEach(() => {
	session.permissions = [];
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
});

describe('client settings', () => {
	test('each setting is a group of three choices; one click sets it, Save sends only what is on or off', async () => {
		const rule = {
			guid: 'r1',
			name: 'Kiosk',
			enabled: true,
			permissions: { 'enable-audio': 'N' }
		} as unknown as Strategy;
		const onsaved = vi.fn();
		render(StrategySheet, { rule, groups: [], onclose: vi.fn(), onsaved });

		const transfer = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_file_transfer' });
		const choices = within(transfer).getAllByRole('radio');
		expect(choices.map((c) => c.closest('.segment')?.textContent?.trim())).toEqual([
			'devices.strategy_perm_default',
			'devices.strategy_perm_allow',
			'devices.strategy_perm_deny'
		]);
		expect(choices[0]).toBeChecked();

		const audio = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_audio' });
		expect(within(audio).getAllByRole('radio')[2]).toBeChecked();

		await userEvent.click(within(transfer).getByLabelText('devices.strategy_perm_allow'));
		await userEvent.click(within(audio).getByLabelText('devices.strategy_perm_default'));
		await userEvent.click(screen.getByRole('button', { name: 'actions.save' }));

		await waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(posted).toEqual([
			{
				method: 'PATCH',
				path: '/api/panel/strategies/r1',
				body: {
					name: 'Kiosk',
					user_group_guid: '',
					device_group_guid: '',
					enabled: true,
					permissions: { 'enable-file-transfer': 'Y' }
				}
			}
		]);
	});

	test('privacy mode sits under input blocking, and both can be set on and off', async () => {
		const rule = {
			guid: 'r1',
			name: 'Helpdesk',
			enabled: true,
			permissions: { 'enable-block-input': 'Y' }
		} as unknown as Strategy;
		const onsaved = vi.fn();
		render(StrategySheet, { rule, groups: [], onclose: vi.fn(), onsaved });

		const names = [...document.querySelectorAll('.perm-name')].map((n) => n.textContent?.trim());
		expect(names.slice(-4, -2)).toEqual([
			'devices.strategy_perm_block_input',
			'devices.strategy_perm_privacy_mode'
		]);

		const block = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_block_input' });
		const privacy = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_privacy_mode' });
		expect(within(block).getAllByRole('radio')[1]).toBeChecked();
		expect(within(privacy).getAllByRole('radio')[0]).toBeChecked();

		await userEvent.click(within(privacy).getByLabelText('devices.strategy_perm_allow'));
		await userEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalledTimes(1));
		expect((posted.at(-1)?.body as { permissions: unknown }).permissions).toEqual({
			'enable-block-input': 'Y',
			'enable-privacy-mode': 'Y'
		});

		await userEvent.click(within(privacy).getByLabelText('devices.strategy_perm_deny'));
		await userEvent.click(within(block).getByLabelText('devices.strategy_perm_deny'));
		await userEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalledTimes(2));
		expect((posted.at(-1)?.body as { permissions: unknown }).permissions).toEqual({
			'enable-block-input': 'N',
			'enable-privacy-mode': 'N'
		});
	});

	test('the two audit file settings come last, with the sentence on personal data and the held-back systems', async () => {
		session.permissions = ['device.view', 'device.edit', 'server.config'];
		const rule = { guid: 'r2', name: 'Audit', enabled: true, permissions: {} } as unknown as Strategy;
		const onsaved = vi.fn();
		render(StrategySheet, { rule, groups: [], onclose: vi.fn(), onsaved });
		expect(screen.queryByTestId('audit-file-names-hint')).toBeNull();

		const names = [...document.querySelectorAll('.perm-name')].map((n) => n.textContent?.trim());
		expect(names.slice(-2)).toEqual([
			'devices.strategy_perm_audit_file',
			'devices.strategy_perm_audit_file_names'
		]);
		expect(screen.getByTestId('audit-file-hint').textContent).toBe('devices.strategy_audit_file_hint');

		const file = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_audit_file' });
		const names_ = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_audit_file_names' });
		expect(within(file).getAllByRole('radio')[0]).toBeChecked();
		await userEvent.click(within(file).getByLabelText('devices.strategy_perm_allow'));
		await userEvent.click(within(names_).getByLabelText('devices.strategy_perm_deny'));
		await userEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalledTimes(1));
		expect((posted.at(-1)?.body as { permissions: unknown }).permissions).toEqual({
			'nd-audit-file': 'Y',
			'nd-audit-file-names': 'N'
		});
	});

	test('without the server settings permission the file names setting is locked, and the sheet says why', async () => {
		session.permissions = ['device.view', 'device.edit'];
		const rule = {
			guid: 'r3',
			name: 'Audit',
			enabled: true,
			permissions: { 'nd-audit-file-names': 'Y' }
		} as unknown as Strategy;
		const onsaved = vi.fn();
		render(StrategySheet, { rule, groups: [], onclose: vi.fn(), onsaved });
		const names = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_audit_file_names' });
		for (const choice of within(names).getAllByRole('radio')) expect(choice).toBeDisabled();
		expect(within(names).getAllByRole('radio')[1]).toBeChecked();
		const file = screen.getByRole('radiogroup', { name: 'devices.strategy_perm_audit_file' });
		for (const choice of within(file).getAllByRole('radio')) expect(choice).toBeEnabled();
		expect(screen.getByTestId('audit-file-names-hint').textContent).toBe(
			'devices.strategy_audit_file_names_needs'
		);
		await userEvent.click(within(file).getByLabelText('devices.strategy_perm_allow'));
		await userEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalledTimes(1));
		// The setting goes back as it was
		expect((posted.at(-1)?.body as { permissions: unknown }).permissions).toEqual({
			'nd-audit-file': 'Y',
			'nd-audit-file-names': 'Y'
		});
	});
});
