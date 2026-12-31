/**
 * The device verification page: a device two computers answer as shows both
 * chips and takes the real one only by an administrator's choice, and a
 * device that can't answer without HTTPS says so.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const confirmMock = vi.hoisted(() => vi.fn());
vi.mock('#lib/ui/dialogs.svelte.ts', async (orig) => ({
	...(await orig<typeof import('#lib/ui/dialogs.svelte.ts')>()),
	confirm: confirmMock
}));

import { i18n } from '#lib/i18n/i18n.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';
import Page from '../../../src/routes/(console)/attestation/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import enStrings from '../../../../neodesk-server/console/static/files/lang/en.json';

const double = {
	device_id: '900100001',
	hostname: 'office-pc',
	status: 'two_computers',
	chip_hash: 'aaaaaaaaaaaaaaaa',
	known_since: '2026-12-01T08:00:00Z',
	chip_answered: '2026-12-31T08:00:00Z',
	chip_address: '192.0.2.10',
	other_chip_hash: 'bbbbbbbbbbbbbbbb',
	other_since: '2026-12-30T08:00:00Z',
	other_answered: '2026-12-31T09:00:00Z',
	other_address: '198.51.100.20',
	first_chip_hash: 'aaaaaaaaaaaaaaaa'
};
let records: Record<string, unknown>[] = [];
let puts: { path: string; body: unknown }[] = [];
let gets: string[] = [];

beforeEach(() => {
	i18n.strings = enStrings;
	records = [double];
	puts = [];
	gets = [];
	confirmMock.mockReset();
	session.user = { id: 1, username: 'admin', role: 'super_admin' } as typeof session.user;
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		const url = new URL(input, location.origin);
		let data: unknown = {};
		if (init?.method === 'PUT') puts.push({ path: url.pathname, body: JSON.parse(String(init.body)) });
		else if (url.pathname === '/api/panel/attestation') {
			gets.push(url.search);
			const offset = Number(url.searchParams.get('offset'));
			data = {
				records: records.slice(offset, offset + Number(url.searchParams.get('limit'))),
				total: records.length
			};
		}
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
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.user = null;
	i18n.strings = {};
});

describe('device verification page', () => {
	test('two computers: both chips with their addresses, no accept button, and the choice names its chip', async () => {
		const user = userEvent.setup();
		render(Page);
		const picker = await screen.findByRole('region', { name: /office-pc \(900100001\)/ });
		for (const text of [double.chip_hash, double.other_chip_hash, double.chip_address, double.other_address])
			expect(within(picker).getByText(text)).toBeTruthy();
		expect(within(picker).getAllByText('seen first')).toHaveLength(1);
		expect(screen.queryByRole('button', { name: 'Accept the new chip' })).toBeNull();

		// Saying no changes nothing
		const other = within(picker).getByRole('button', { name: /bbbbbbbbbbbbbbbb/ });
		confirmMock.mockResolvedValueOnce(false);
		await user.click(other);
		expect(puts).toEqual([]);

		confirmMock.mockResolvedValueOnce(true);
		await user.click(other);
		expect(confirmMock.mock.lastCall?.[0].title).toContain('bbbbbbbbbbbbbbbb');
		expect(confirmMock.mock.lastCall?.[0].message).toContain('aaaaaaaaaaaaaaaa');
		await vi.waitFor(() =>
			expect(puts).toEqual([
				{
					path: '/api/panel/attestation/900100001',
					body: { action: 'accept', chip_hash: 'bbbbbbbbbbbbbbbb' }
				}
			])
		);
	});

	test('a changed chip names the three causes and the new chip', async () => {
		records = [{ ...double, status: 'chip_changed' }];
		render(Page);
		expect(
			await screen.findByText('A new mainboard, a cleared chip or a copy of this computer.')
		).toBeTruthy();
		expect(screen.getByText('New chip: bbbbbbbbbbbbbbbb')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Accept the new chip' })).toBeTruthy();
		expect(screen.queryByRole('region', { name: /office-pc/ })).toBeNull();
	});

	test('a device that needs HTTPS says so and has no actions', async () => {
		records = [{ device_id: '900100002', status: 'unknown', needs_https: true }];
		render(Page);
		expect(
			await screen.findByText('No answer. On Linux and macOS this needs HTTPS on the server.')
		).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Actions for/ })).toBeNull();
	});

	test('Check now leaves a verified device verified, with Checking beside it', async () => {
		records = [
			{ device_id: '900100003', status: 'verified', checking: true },
			{ device_id: '900100004', status: 'verified' }
		];
		render(Page);
		expect(await screen.findAllByText('Checking')).toHaveLength(1);
		expect(screen.getAllByText('Verified')).toHaveLength(2);
	});

	test('the bar names only what there is, and what waits is as grey as its row', async () => {
		records = [
			{ device_id: '900100005', status: 'pending' },
			{ device_id: '900100006', status: 'unknown', needs_https: true },
			{ device_id: '900100007', status: 'chip_changed', other_chip_hash: 'cccccccccccccccc' }
		];
		render(Page);
		const legend = await screen.findByRole('list', { name: 'Device verification' });
		const parts = within(legend).getAllByRole('listitem');
		expect(parts.map((li) => li.textContent?.trim())).toEqual([
			'1 chip changed, missing or not checked recently',
			'2 not verified yet'
		]);
		expect(parts.map((li) => li.querySelector('.key')?.className)).toEqual([
			expect.stringContaining('is-warning'),
			expect.stringContaining('is-muted')
		]);
	});

	test('reads every page of the list, so a finding far back shows', async () => {
		records = [
			...Array.from({ length: 200 }, (_, i) => ({ device_id: `dev${i}`, status: 'verified' })),
			double
		];
		render(Page);
		expect(await screen.findByRole('region', { name: /office-pc/ })).toBeTruthy();
		expect(gets).toEqual(['?limit=200&offset=0', '?limit=200&offset=200']);
	});
});
