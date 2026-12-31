/**
 * The rollout block's confirmations: a save that does more to devices
 * dry-runs that change first and opens the dialog only with its numbers;
 * the buttons stay busy meanwhile, so a second click opens no second
 * dialog; a dry run that cannot count asks with the reason instead.
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { session } from '../../../src/lib/state/session.svelte.ts';

const api = vi.hoisted(() => ({
	rollout: null as unknown,
	groups: vi.fn(async (): Promise<unknown[]> => []),
	dryRun: vi.fn(),
	update: vi.fn()
}));
const dialogs = vi.hoisted(() => ({
	confirm: vi.fn(async (_o: unknown) => true),
	confirmChecked: vi.fn(async (_o: unknown) => ({ confirmed: true, checked: true }))
}));

vi.mock('../../../src/lib/api/wazuh.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/wazuh.ts')>()),
	getRollout: async () => structuredClone(api.rollout),
	rolloutDryRun: api.dryRun,
	updateRollout: api.update,
	resumeRollout: vi.fn()
}));
vi.mock('../../../src/lib/api/devices.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/devices.ts')>()),
	listDeviceGroups: api.groups
}));
vi.mock('#lib/ui/dialogs.svelte.ts', () => dialogs);

import RolloutSection from '../../../src/lib/integrations/wazuh/RolloutSection.svelte';

const off = {
	connection_id: 'wzc_a',
	state: 'off',
	scope: 'all',
	scope_org_id: '',
	scope_group_id: 0,
	version: '',
	org_groups: false,
	groups: [],
	remove_on_delete: false,
	manager_address: '',
	manager_port: 0,
	run_as: '',
	started_at: 0,
	last_run_at: 0,
	last_error: '',
	stop: null,
	counts: {},
	updated_by: '',
	updated_at: 0
};
const plan = {
	state: 'off',
	stopped: null,
	error: '',
	running_count: 0,
	slots: 50,
	queue: [],
	waiting: [],
	queue_count: 12,
	waiting_count: 0,
	action_counts: { ensure: 12, upgrade: 3 },
	wait_counts: {},
	reason_counts: { no_package: 2 },
	counts: { missing: 12, outdated: 3, not_in_scope: 2 },
	ended: []
};

function open() {
	render(RolloutSection, {
		connection: { id: 'wzc_a', scope: 'server', org_id: '', version: '4.14.11', orphaned: false } as never,
		organizations: []
	});
}

beforeEach(() => {
	session.isSuperAdmin = true;
	api.rollout = off;
	api.dryRun.mockReset();
	api.update.mockReset();
	api.update.mockResolvedValue({ ...off, state: 'running' });
	dialogs.confirm.mockClear();
});

afterEach(() => {
	session.isSuperAdmin = false;
	cleanup();
});

// t() answers with the key in the unit tests
describe('switching the rollout on', () => {
	test('asks only once the dry run of the change answered, with its numbers, and opens no second dialog', async () => {
		let answer: (p: unknown) => void = () => {};
		api.dryRun.mockReturnValue(new Promise((resolve) => (answer = resolve)));
		open();
		const button = await screen.findByRole('button', { name: 'wazuh_rollout.switch_on' });
		await fireEvent.click(button);
		await fireEvent.click(button);
		expect(api.dryRun).toHaveBeenCalledTimes(1);
		expect(api.dryRun.mock.calls[0]?.[1]).toMatchObject({ enabled: true, scope: 'all' });
		expect(dialogs.confirm).not.toHaveBeenCalled();
		answer(plan);
		await waitFor(() => expect(dialogs.confirm).toHaveBeenCalledTimes(1));
		const asked = dialogs.confirm.mock.calls[0]?.[0] as { message: string; items: string[] };
		expect(asked.message).toContain('wazuh_rollout.confirm_on');
		expect(asked.message).toContain('wazuh_rollout.confirm_out_of_scope');
		expect(asked.items).toEqual(['wazuh_rollout.reason_count']);
		await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));
		expect(api.update.mock.calls[0]?.[1]).toMatchObject({ enabled: true });
		expect(api.dryRun).toHaveBeenCalledTimes(1);
	});

	test('a dry run that cannot count asks all the same, with why', async () => {
		api.dryRun.mockResolvedValue({ ...plan, error: 'wazuh_failed' });
		dialogs.confirm.mockResolvedValueOnce(true);
		open();
		await fireEvent.click(await screen.findByRole('button', { name: 'wazuh_rollout.switch_on' }));
		await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));
		expect(dialogs.confirm).toHaveBeenCalledTimes(1);
		expect(dialogs.confirm.mock.calls[0]?.[0]).toMatchObject({
			message: expect.stringContaining('wazuh_rollout.confirm_uncounted')
		});
	});

	test('what the server refuses opens no dialog and saves nothing', async () => {
		api.dryRun.mockResolvedValue({ ...plan, error: 'agents_sync_off' });
		open();
		await fireEvent.click(await screen.findByRole('button', { name: 'wazuh_rollout.switch_on' }));
		await waitFor(() => expect(screen.getByText('wazuh_rollout.error_agents_sync_off')).toBeTruthy());
		expect(dialogs.confirm).not.toHaveBeenCalled();
		expect(api.update).not.toHaveBeenCalled();
	});

	test('a person who says no saves nothing', async () => {
		api.dryRun.mockResolvedValue(plan);
		dialogs.confirm.mockResolvedValueOnce(false);
		open();
		await fireEvent.click(await screen.findByRole('button', { name: 'wazuh_rollout.switch_on' }));
		await waitFor(() => expect(dialogs.confirm).toHaveBeenCalledTimes(1));
		expect(api.update).not.toHaveBeenCalled();
	});
});

test('device groups that could not be read say why, and can be read again', async () => {
	api.rollout = { ...off, scope: 'group', scope_group_id: 7 };
	api.groups.mockRejectedValueOnce(new Error('The database is busy'));
	open();
	expect(await screen.findByText('The database is busy')).toBeInTheDocument();
	api.groups.mockResolvedValueOnce([{ id: 7, name: 'Reception' }]);
	await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
	expect(await screen.findByRole('option', { name: 'Reception' })).toBeInTheDocument();
	expect(screen.queryByText('The database is busy')).toBeNull();
});
