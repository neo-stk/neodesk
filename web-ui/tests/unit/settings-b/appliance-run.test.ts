// @vitest-environment node
import { expect, test, vi } from 'vitest';
import { bundleVersion, runText, watchRun } from '../../../src/lib/settings-b/appliance-run.ts';

const state = (version: string, step = '', request_waiting = false) => ({
	version,
	request_waiting,
	progress: step ? { action: 'install', version: '2.0.0', step, started_at: '', at: '' } : null
});

test('the page loads again when the new server answers before the update is over', () => {
	const reload = vi.fn();
	const watch = watchRun(reload);
	watch(state('1.0.0'));
	watch(state('1.0.0', '', true));
	watch(state('1.0.0', 'install'));
	// The new server runs, the update service still checks it
	watch(state('2.0.0', 'install'));
	expect(reload).not.toHaveBeenCalled();
	watch(state('2.0.0'));
	expect(reload).toHaveBeenCalledTimes(1);
});

test('an update that failed and left the version leaves the page', () => {
	const reload = vi.fn();
	const watch = watchRun(reload);
	watch(state('1.0.0', 'install'));
	watch(state('1.0.0'));
	expect(reload).not.toHaveBeenCalled();
});

test('a waiting request names what was asked for, and no version when that is not known', () => {
	const waiting = state('2.0.0', '', true);
	expect(runText(waiting, { kind: 'install', version: '2.1.0' })).toEqual({
		key: 'updates.appliance.requested_note',
		version: '2.1.0'
	});
	expect(runText(waiting, { kind: 'go_back', version: '1.9.0' })?.key).toBe('updates.appliance.step_go_back');
	expect(runText(waiting, { kind: 'upload', version: '' })?.key).toBe('updates.appliance.requested_any');
	expect(runText(waiting, null)).toEqual({ key: 'updates.appliance.requested_any', version: '' });
	expect(runText(state('2.0.0', 'check'), null)).toEqual({
		key: 'updates.appliance.step_check',
		version: '2.0.0'
	});
	expect(runText(state('2.0.0'), null)).toBeNull();
});

test('the version in the name of an update file', () => {
	expect(bundleVersion('neodesk-appliance-27.1.2-linux-amd64.tar')).toBe('27.1.2');
	expect(bundleVersion('neodesk-appliance-27.2.0-rc.1-linux-amd64 (1).tar')).toBe('27.2.0-rc.1');
	expect(bundleVersion('update.tar')).toBe('');
});
