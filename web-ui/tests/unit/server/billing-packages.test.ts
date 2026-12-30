/**
 * The packages view: the currency of an assigned package stays locked,
 * also when the assignments are filtered to a status it has none in.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import PackagesView from '../../../src/routes/(console)/billing/PackagesView.svelte';

beforeEach(() => {
	vi.stubGlobal('fetch', async (input: string) => {
		const url = new URL(input, location.origin);
		const contracts = [
			{
				id: 'c1',
				target_type: 'device_group',
				target_key: 'g1',
				target_name: 'Harbor',
				package_id: 'p1',
				status: 'suspended'
			}
		];
		const status = url.searchParams.get('status');
		const body = url.pathname.endsWith('/packages')
			? { packages: [{ id: 'p1', name: 'Gold', included_minutes: 60, currency: 'EUR' }] }
			: url.pathname.endsWith('/contracts')
				? { contracts: contracts.filter((c) => !status || c.status === status) }
				: {};
		return new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

test('the currency of a package stays locked while the filter hides its assignment', async () => {
	const user = userEvent.setup();
	render(PackagesView, { canManage: true, settingsOpen: false });
	await screen.findByText('Harbor');
	await user.selectOptions(
		screen.getByRole('combobox', { name: 'commercialization.contracts.status' }),
		'active'
	);
	await vi.waitFor(() => expect(screen.queryByText('Harbor')).toBeNull());
	const row = screen.getByText('Gold').closest('tr') as HTMLElement;
	await user.click(within(row).getByRole('button', { name: 'commercialization.ui.actions_for' }));
	await user.click(await screen.findByRole('menuitem', { name: 'commercialization.actions.edit' }));
	expect(await screen.findByRole('combobox', { name: 'commercialization.packages.currency' })).toBeDisabled();
});
