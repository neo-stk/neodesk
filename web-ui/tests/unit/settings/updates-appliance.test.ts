/**
 * Server > Updates in Docker Compose host-updater mode vs raw Docker mode
 * vs VM appliance mode.
 */
import { cleanup, render, screen, waitFor, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { ApplianceView, UpdateCheck } from '../../../src/lib/api/settings-system.ts';

const mocks = vi.hoisted(() => ({
	appliance: null as ApplianceView | null,
	check: null as UpdateCheck | null,
	backupDisk: null as null | { available_bytes: number; minimum_free_bytes: number; sufficient: boolean },
	installCalled: [] as Array<[string, boolean, boolean]>,
	vmInstall: vi.fn()
}));

vi.mock('#lib/api/settings-system.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings-system.ts')>()),
	getServerBinaryStatus: vi.fn(async () => ({
		stale: false,
		docker_mode: false,
		detail: '',
		cli_outdated: false
	})),
	installApplianceUpdate: mocks.vmInstall,
	getApplianceState: vi.fn(async () => {
		if (!mocks.appliance) throw new Error('not appliance');
		return mocks.appliance;
	}),
	checkForUpdates: vi.fn(async () => {
		if (!mocks.check) throw new Error('no check');
		return mocks.check;
	}),
	getUpdateChanges: vi.fn(async () => ({ commits: [], grouped: {}, total_files: 0 })),
	getUpdatePreflight: vi.fn(async () => ({
		ready: true,
		docker_helper: !!mocks.check?.docker_helper,
		issues: [],
		warnings: [],
		backup_disk: mocks.backupDisk
	})),
	installUpdate: vi.fn(async (sha: string, backup: boolean, anyway: boolean) => {
		mocks.installCalled.push([sha, backup, anyway]);
		return {
			applied: [],
			failed: [],
			removed: [],
			services_failed: [],
			needs_console_restart: false,
			console_restart_blocked: null,
			agentRebuildQueued: false,
			agentRebuildDeferred: false,
			agentRebuildRemoteSHA: '',
			host_updater_requested: true
		};
	})
}));

import UpdatesTab from '../../../src/lib/settings/tabs/UpdatesTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

function baseCheck(over: Partial<UpdateCheck> = {}): UpdateCheck {
	return {
		local_version: '4.1.0',
		latest_version: '4.2.0',
		remote_sha: '2222222222222222222222222222222222222222',
		update_available: true,
		baseline_established: false,
		commits_behind: 1,
		latest_message: 'NeoDesk 4.2.0',
		latest_committed_at: '2026-12-20T00:00:00Z',
		docker_sha_unknown: false,
		deployment_mode: 'docker-image',
		docker_image_mode: true,
		docker_helper: false,
		docker_update: {
			commands: ['docker compose pull', 'docker compose up -d'],
			images: ['ghcr.io/neo-stk/neodesk:4.2.0']
		},
		...over
	};
}

beforeEach(() => {
	session.isSuperAdmin = true;
	mocks.appliance = null;
	mocks.check = null;
	mocks.backupDisk = null;
	mocks.installCalled = [];
	vi.stubGlobal(
		'fetch',
		vi.fn(
			async () =>
				new Response('{"success":false}', { status: 404, headers: { 'Content-Type': 'application/json' } })
		)
	);
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.isSuperAdmin = false;
});

describe('UpdatesTab in Docker helper, raw Docker, and VM appliance modes', () => {
	test('raw Docker without helper shows host CLI commands and hides browser install', async () => {
		mocks.appliance = {
			appliance: false,
			docker_helper: false,
			version: '4.1.0',
			can_upload: false,
			request_waiting: false,
			previous_version: '',
			progress: null,
			last_result: null,
			disk: null,
			step_up: null
		};
		mocks.check = baseCheck({ docker_helper: false });

		render(UpdatesTab);
		await userEvent.click(screen.getByRole('button', { name: 'updates.check_now' }));

		await waitFor(() => expect(screen.getByText('settings.updates_tab.docker_title')).toBeInTheDocument());
		expect(screen.queryByRole('button', { name: 'updates.install' })).toBeNull();
	});

	test('Docker Compose with host updater enables browser install and shows Go back', async () => {
		mocks.appliance = {
			appliance: false,
			docker_helper: true,
			version: '4.1.0',
			can_upload: false,
			request_waiting: false,
			previous_version: '4.0.0',
			progress: null,
			last_result: null,
			disk: null,
			step_up: { password: true, code: false, passkey: false, app: false }
		};
		mocks.check = baseCheck({ docker_helper: true });

		render(UpdatesTab);
		await waitFor(() => expect(screen.getByText('updates.appliance.docker_helper_hint')).toBeInTheDocument());
		expect(screen.getByRole('button', { name: /updates\.appliance\.go_back/ })).toBeInTheDocument();

		await userEvent.click(screen.getByRole('button', { name: 'updates.check_now' }));
		await waitFor(() => expect(screen.getByRole('button', { name: 'updates.install' })).toBeInTheDocument());
		expect(screen.queryByText('settings.updates_tab.docker_title')).toBeNull();
	});

	test('a backup that may not fit holds the install until it is left out or tried anyway', async () => {
		mocks.check = baseCheck({ docker_image_mode: false, docker_update: null, deployment_mode: 'native' });
		mocks.backupDisk = { available_bytes: 5e9, minimum_free_bytes: 12e9, sufficient: false };
		render(UpdatesTab);
		await userEvent.click(screen.getByRole('button', { name: 'updates.check_now' }));

		await screen.findByRole('checkbox', { name: 'updates.try_anyway' });
		const install = () => screen.getByRole('button', { name: 'updates.install' });
		expect(install()).toBeDisabled();
		const backup = screen.getByRole('checkbox', { name: 'updates.create_backup' });
		await userEvent.click(backup);
		expect(install()).toBeEnabled();
		expect(screen.queryByRole('checkbox', { name: 'updates.try_anyway' })).toBeNull();
		await userEvent.click(backup);
		expect(install()).toBeDisabled();

		await userEvent.click(await screen.findByRole('checkbox', { name: 'updates.try_anyway' }));
		await userEvent.click(install());
		const dialog = await screen.findByRole('dialog');
		await userEvent.click(within(dialog).getByRole('button', { name: 'updates.install' }));
		await waitFor(() => expect(mocks.installCalled).toHaveLength(1));
		expect(mocks.installCalled[0]?.slice(1)).toEqual([true, true]);
	});

	test('VM appliance shows upload, SSH, and OS security update sections', async () => {
		mocks.appliance = {
			appliance: true,
			docker_helper: false,
			version: '4.1.0',
			can_upload: true,
			request_waiting: false,
			previous_version: '4.0.0',
			progress: null,
			last_result: null,
			disk: { free_bytes: 10 * 1024 ** 3, total_bytes: 32 * 1024 ** 3, status: 'ok' },
			ssh: {
				available: true,
				enabled: false,
				user: 'admin',
				keys: [],
				waiting: false,
				confirm: [],
				changed_at: null,
				changed_by: '',
				error: ''
			},
			os: {
				available: true,
				settings: { window_start_hours: 3, window_hours: 3, restart: true },
				status: {
					at: '2026-12-20T00:00:00Z',
					updates: 2,
					security_updates: 1,
					security_since: null,
					last_run: null,
					restart_needed: true,
					restart_packages: ['linux-image-amd64'],
					restart_since: null,
					clock_synced: true,
					read_error: ''
				},
				waiting: false,
				restart_waiting: false
			},
			step_up: { password: true, code: false, passkey: false, app: false }
		};

		render(UpdatesTab);
		await waitFor(() => expect(screen.getByText('updates.appliance.ssh_title')).toBeInTheDocument());
		expect(screen.getByText('updates.appliance.os_title')).toBeInTheDocument();
		expect(screen.getByRole('button', { name: 'updates.appliance.upload' })).toBeInTheDocument();
		expect(screen.getByRole('button', { name: 'updates.appliance.os_restart_now' })).toBeInTheDocument();
	});

	test('the switch for an incomplete backup shows after such a stop and counts for one update', async () => {
		const stopped: ApplianceView = {
			appliance: true,
			docker_helper: false,
			version: '4.1.0',
			can_upload: false,
			request_waiting: false,
			previous_version: '',
			progress: null,
			last_result: { from: '4.1.0', to: '4.2.0', outcome: 'failed', at: null, error: 'x', missing: null },
			disk: null,
			step_up: { password: false, code: false, passkey: false, app: false }
		};
		const lacks = { name: 'updates.appliance.lacks_switch' };
		mocks.check = baseCheck({ docker_image_mode: false, docker_update: null, deployment_mode: 'appliance' });
		mocks.appliance = stopped;
		render(UpdatesTab);
		await screen.findByText(/updates\.appliance\.outcome_failed/);
		expect(screen.queryByRole('checkbox', lacks)).toBeNull();
		cleanup();

		const missing = [{ name: 'audit_log', label: 'Audit log', reason: 'damaged' }];
		mocks.appliance = { ...stopped, last_result: { ...stopped.last_result!, missing } };
		mocks.vmInstall.mockResolvedValue(mocks.appliance);
		render(UpdatesTab);
		await userEvent.click(screen.getByRole('button', { name: 'updates.check_now' }));
		const install = async () => {
			await userEvent.click(await screen.findByRole('button', { name: 'updates.install (4.2.0)' }));
			const dialog = await screen.findByRole('dialog');
			await userEvent.click(within(dialog).getByRole('button', { name: 'updates.install' }));
			await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		};
		expect(await screen.findByText('Audit log (audit_log)')).toBeInTheDocument();
		await userEvent.click(screen.getByRole('checkbox', lacks));
		await install();
		expect(screen.getByRole('checkbox', lacks)).not.toBeChecked();
		await install();
		expect(mocks.vmInstall.mock.calls).toEqual([
			['4.2.0', {}, ['audit_log']],
			['4.2.0', {}, []]
		]);
	});
});
