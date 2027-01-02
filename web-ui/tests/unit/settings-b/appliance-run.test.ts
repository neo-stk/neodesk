// @vitest-environment node
import { expect, test, vi } from 'vitest';
import { watchRun } from '../../../src/lib/settings-b/appliance-run.ts';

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
