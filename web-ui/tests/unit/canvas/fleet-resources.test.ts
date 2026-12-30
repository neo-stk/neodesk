/**
 * Fleet > Resources for an account with a device scope: the list is whole,
 * only the resources of its devices have actions, and the form asks for
 * device IDs. Any other account picks the organization, groups or devices.
 */
import { cleanup, render, screen, waitFor, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';

const saveResource = vi.fn(async () => ({}));
vi.mock('#lib/api/fleet.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/fleet.ts')>()),
	saveResource
}));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/state/session.svelte.ts')>()),
	canWrite: () => true
}));

beforeEach(() => saveResource.mockClear());
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

async function open(limited: boolean) {
	const resources = [
		{ id: 1, name: 'Office DNS', type: 'dns', address: '192.0.2.1', scope: 'org', can_edit: !limited },
		{ id: 2, name: 'Desk printer', type: 'printer', scope: 'device', scope_value: 'D1', can_edit: true }
	];
	vi.stubGlobal(
		'fetch',
		vi.fn(
			async () =>
				new Response(JSON.stringify({ success: true, resources, limited }), {
					headers: { 'content-type': 'application/json' }
				})
		)
	);
	const Tab = (await import('../../../src/routes/(console)/fleet/ResourcesTab.svelte')).default;
	render(Tab, {
		ready: true,
		unavailable: false,
		orgs: [{ id: 'acme', name: 'Acme' }],
		orgsState: 'ok',
		onreloadorgs: () => {},
		org: 'acme',
		type: ''
	} as never);
	await screen.findByText('Desk printer');
	return userEvent.setup();
}

const row = (name: string) => within(screen.getByText(name).closest('tr')!);
const scopeSelect = () => screen.queryByRole('combobox', { name: 'fleet.scope_label' });

test('an account with a device scope changes only the resources of its devices', async () => {
	const user = await open(true);
	expect(row('Office DNS').queryByRole('button', { name: 'fleet.actions_for' })).toBeNull();
	expect(row('Desk printer').getByRole('button', { name: 'fleet.actions_for' })).toBeTruthy();
	await user.click(screen.getByText('Office DNS'));
	expect(screen.queryByRole('dialog')).toBeNull();
	await user.click(screen.getByText('Desk printer'));
	expect(await screen.findByRole('textbox', { name: 'fleet.scope_label' })).toHaveValue('D1');
});

test('an account with a device scope gives a new resource to the devices it names', async () => {
	const user = await open(true);
	await user.click(screen.getByRole('button', { name: 'fleet.add_resource' }));
	const devices = await screen.findByRole('textbox', { name: 'fleet.scope_label' });
	expect(scopeSelect()).toBeNull();
	await user.type(screen.getByRole('textbox', { name: 'fleet.col_name' }), 'Lab printer');
	const save = within(screen.getByRole('dialog')).getByRole('button', { name: 'fleet.add_resource' });
	await user.click(save);
	await waitFor(() => expect(devices).toHaveAccessibleDescription(/organizations.device_id_required/));
	expect(saveResource).not.toHaveBeenCalled();
	await user.type(devices, 'D1, D2');
	await user.click(save);
	await waitFor(() => expect(saveResource).toHaveBeenCalled());
	expect(saveResource).toHaveBeenCalledWith(
		'acme',
		null,
		expect.objectContaining({ name: 'Lab printer', scope: 'device', scope_value: 'D1, D2' })
	);
});

test('any other account starts with the organization and changes every resource', async () => {
	const user = await open(false);
	expect(row('Office DNS').getByRole('button', { name: 'fleet.actions_for' })).toBeTruthy();
	await user.click(screen.getByRole('button', { name: 'fleet.add_resource' }));
	await screen.findByRole('dialog');
	expect(scopeSelect()).toHaveValue('org');
});

test('organization scope hides and clears scope value, while group and device scopes require it', async () => {
	const user = await open(false);
	await user.click(screen.getByRole('button', { name: 'fleet.add_resource' }));
	await screen.findByRole('dialog');

	expect(scopeSelect()).toHaveValue('org');
	expect(screen.queryByRole('textbox', { name: 'fleet.scope_value' })).toBeNull();

	await user.type(screen.getByRole('textbox', { name: 'fleet.col_name' }), 'Branch printer');
	await user.selectOptions(scopeSelect()!, 'group');
	const scopeInput = screen.getByRole('textbox', { name: 'fleet.scope_value' });
	const save = within(screen.getByRole('dialog')).getByRole('button', { name: 'fleet.add_resource' });

	await user.click(save);
	await waitFor(() => expect(scopeInput).toHaveAttribute('aria-invalid', 'true'));
	expect(saveResource).not.toHaveBeenCalled();

	await user.type(scopeInput, 'sales');
	await user.selectOptions(scopeSelect()!, 'org');
	expect(screen.queryByRole('textbox', { name: 'fleet.scope_value' })).toBeNull();

	await user.click(save);
	await waitFor(() => expect(saveResource).toHaveBeenCalled());
	expect(saveResource).toHaveBeenCalledWith(
		'acme',
		null,
		expect.objectContaining({ name: 'Branch printer', scope: 'org', scope_value: '' })
	);
});

test('unsupported resource counts appear separately from applied counts', async () => {
	const resources = [
		{
			id: 1,
			name: 'Office Share',
			type: 'network_drive',
			address: '\\\\srv\\share',
			scope: 'org',
			devices: 2,
			applied: 1,
			unsupported: 1,
			can_edit: true
		},
		{
			id: 2,
			name: 'Office DNS',
			type: 'dns',
			address: '192.0.2.1',
			scope: 'org',
			devices: 2,
			applied: 2,
			can_edit: true
		}
	];
	vi.stubGlobal(
		'fetch',
		vi.fn(
			async () =>
				new Response(JSON.stringify({ success: true, resources, limited: false }), {
					headers: { 'content-type': 'application/json' }
				})
		)
	);
	const Tab = (await import('../../../src/routes/(console)/fleet/ResourcesTab.svelte')).default;
	render(Tab, {
		ready: true,
		unavailable: false,
		orgs: [{ id: 'acme', name: 'Acme' }],
		orgsState: 'ok',
		onreloadorgs: () => {},
		org: 'acme',
		type: ''
	} as never);
	await screen.findByText('Office Share');
	expect(row('Office Share').getByText('fleet.unsupported_count')).toBeTruthy();
	expect(row('Office DNS').queryByText('fleet.unsupported_count')).toBeNull();
});
