// @vitest-environment node
import { expect, test } from 'vitest';
import { headlessUpdate, type PanelDevice } from '../../src/lib/devices/panel-logic.ts';

const told = (headless_update: unknown) =>
	headlessUpdate({ id: '700100001', telemetry: { headless_update } } as unknown as PanelDevice);

test('a failed update says of which version and why', () => {
	expect(told({ state: 'failed', version: '1.7.3', reason: 'it did not start' })).toEqual({
		key: 'device_detail.headless_state_failed',
		version: '1.7.3',
		reason: 'it did not start'
	});
	expect(told({ state: 'failed', version: '', reason: 'damaged' })?.key).toBe(
		'device_detail.headless_state_failed_plain'
	);
});

test('nothing to say while idle, for an unknown state and without a report', () => {
	expect(told({ state: 'idle', version: '', reason: '' })).toBeNull();
	expect(told({ state: 'other' })).toBeNull();
	expect(told(undefined)).toBeNull();
});
