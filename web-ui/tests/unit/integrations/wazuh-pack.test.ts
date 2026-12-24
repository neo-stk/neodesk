// @vitest-environment node
import { afterEach, describe, expect, test, vi } from 'vitest';
import type { PackStatus } from '#lib/api/wazuh.ts';
import { packStageLabel, packView, watchPack } from '#lib/integrations/wazuh/pack.ts';

const installed = {
	version: 12,
	files: [],
	partial: [],
	missing_lists: [],
	workers_missing_lists: [],
	installed_at: 1,
	installed_by: 'admin'
};
const partial = { ...installed, partial: ['correlation.xml'], missing_lists: ['neodesk-work-hours'] };
const restart = {
	operation: 'install' as const,
	loaded: 'waiting' as const,
	command: 'systemctl restart wazuh-manager',
	nodes: []
} satisfies PackStatus['restart'];

function status(
	changes: Partial<PackStatus> = {},
	result?: NonNullable<PackStatus['run']>['result']
): PackStatus {
	return {
		shipped: { version: 12, files: [] },
		installed: null,
		run: result
			? {
					id: 'one',
					operation: 'install',
					result,
					stage: 'record',
					stages: [],
					restored: false,
					to_restore: [],
					needs_setup: false,
					left_out: [],
					list_warnings: [],
					error: ''
				}
			: null,
		running: false,
		cluster: false,
		interrupted: false,
		reload: 'reload',
		restart: null,
		update_available: false,
		...changes
	};
}

describe('Wazuh pack state', () => {
	test.each([
		['never installed', status(), 'not_installed', 'install'],
		['installed', status({ installed }, 'installed'), 'installed', 'remove'],
		['unchanged', status({ installed }, 'unchanged'), 'unchanged', 'remove'],
		['update', status({ installed, update_available: true }, 'installed'), 'update_available', 'update'],
		['partial', status({ installed: partial }, 'partial'), 'partial', 'install_again'],
		[
			'partial with newer pack',
			status({ installed: partial, update_available: true }),
			'partial',
			'install_again'
		],
		[
			'restart after a partial install',
			status({ installed: partial, restart }, 'restart_needed'),
			'restart',
			null
		],
		[
			'restart check unavailable',
			status({ restart: { ...restart, loaded: 'unknown' } }, 'restart_needed'),
			'restart',
			null
		],
		[
			'restart after removal',
			status({ restart: { ...restart, operation: 'uninstall' } }, 'restart_needed'),
			'restart',
			null
		],
		[
			'restart loaded a partial pack',
			status({ installed: partial, restart: { ...restart, loaded: 'loaded' } }, 'restart_needed'),
			'partial',
			'install_again'
		],
		[
			'restart loaded a full pack',
			status({ installed, restart: { ...restart, loaded: 'loaded' } }, 'restart_needed'),
			'installed',
			'remove'
		],
		[
			'restart loaded removal',
			status({ restart: { ...restart, operation: 'uninstall', loaded: 'loaded' } }, 'restart_needed'),
			'removed',
			'install'
		],
		['removed', status({}, 'removed'), 'removed', 'install'],
		['running', status({ running: true, installed: partial, cluster: true, restart }), 'running', null],
		['interrupted', status({ interrupted: true, installed: partial }, 'failed'), 'restore', null],
		['cluster without the pack', status({ cluster: true }), 'not_installed', 'install'],
		[
			'cluster whose nodes have the files',
			status({
				installed,
				cluster: true,
				restart: {
					...restart,
					nodes: [
						{ node: 'master', loaded: 'loaded' },
						{ node: 'worker', loaded: 'waiting' }
					]
				}
			}),
			'cluster',
			null
		],
		[
			'cluster with the pack loaded',
			status({ installed, cluster: true }, 'installed'),
			'installed',
			'remove'
		],
		[
			'worker without a list',
			status({ installed: { ...installed, workers_missing_lists: [{ node: 'worker', lists: ['x'] }] } }),
			'partial',
			'install_again'
		],
		['refused', status({}, 'refused'), 'refused', 'install'],
		['failed without pending restore', status({ installed }, 'failed'), 'failed', 'install_again'],
		[
			'refused with an installed pack',
			status({ installed, update_available: true }, 'refused'),
			'refused',
			'install_again'
		],
		[
			'confirmed removal restart with pending restart cleared',
			status({ run: { ...status({}, 'restart_needed').run!, operation: 'uninstall' } }),
			'removed',
			'install'
		]
	] as const)('%s', (_, input, state, action) => {
		expect(packView(input)).toMatchObject({ state, action });
	});

	test('recreates the exact declarations from the server’s list names', () => {
		expect(packView(status({ installed: partial })).listLines).toBe(
			'<list>etc/lists/neodesk-work-hours</list>'
		);
	});
});

test.each([
	['restore', 'waiting', 'wazuh_pack.stage_waiting'],
	['declare', 'waiting', 'wazuh_pack.stage_waiting_for_you'],
	['load', 'waiting', 'wazuh_pack.stage_waiting_for_you'],
	['load', 'ok', 'wazuh.stage_ok']
] as const)('labels %s in state %s', (id, state, key) => {
	expect(packStageLabel({ id, state })).toBe(key);
});

describe('Wazuh pack status polling', () => {
	afterEach(() => vi.useRealTimers());

	test('observes a run started elsewhere and stops polling after closing', async () => {
		vi.useFakeTimers();
		const read = vi
			.fn()
			.mockResolvedValueOnce(status())
			.mockResolvedValueOnce(status({ running: true }))
			.mockResolvedValueOnce(status({ installed }, 'installed'));
		const update = vi.fn();
		const poll = watchPack(read, update, vi.fn());

		await vi.advanceTimersByTimeAsync(0);
		expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ running: false }));
		await vi.advanceTimersByTimeAsync(29_999);
		expect(read).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(1);
		expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ running: true }));
		await vi.advanceTimersByTimeAsync(2_000);
		expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ installed }));
		poll.stop();
		await vi.advanceTimersByTimeAsync(60_000);
		expect(read).toHaveBeenCalledTimes(3);
	});

	test('aborts the outstanding status request and discards a late result on close', async () => {
		vi.useFakeTimers();
		let resolve!: (value: PackStatus) => void;
		const read = vi.fn((_signal: AbortSignal) => new Promise<PackStatus>((done) => (resolve = done)));
		const update = vi.fn();
		const poll = watchPack(read, update, vi.fn());
		poll.stop();
		expect(read.mock.calls[0]?.[0].aborted).toBe(true);
		resolve(status());
		await vi.advanceTimersByTimeAsync(60_000);
		expect(update).not.toHaveBeenCalled();
		expect(read).toHaveBeenCalledTimes(1);
	});

	test('checks for restart completion without overlapping requests', async () => {
		vi.useFakeTimers();
		let resolve!: (value: PackStatus) => void;
		const loaded = status({ restart: { ...restart, loaded: 'loaded' } });
		const read = vi
			.fn()
			.mockResolvedValueOnce(status({ restart }))
			.mockImplementationOnce(() => new Promise<PackStatus>((done) => (resolve = done)))
			.mockResolvedValueOnce(status({ installed }, 'restart_needed'));
		const update = vi.fn();
		const poll = watchPack(read, update, vi.fn());
		await vi.advanceTimersByTimeAsync(29_999);
		expect(read).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(1);
		expect(read).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(60_000);
		expect(read).toHaveBeenCalledTimes(2);
		resolve(loaded);
		await vi.advanceTimersByTimeAsync(0);
		expect(update).toHaveBeenLastCalledWith(loaded);
		await vi.advanceTimersByTimeAsync(29_999);
		expect(read).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(1);
		expect(read).toHaveBeenCalledTimes(3);
		poll.stop();
	});
});
