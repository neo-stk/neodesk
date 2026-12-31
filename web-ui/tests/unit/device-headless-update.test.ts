// @vitest-environment node
import { expect, test } from 'vitest';
import {
	canUpdateNow,
	headlessUpdate,
	panelActions,
	updateLines,
	type PanelDevice
} from '../../src/lib/devices/panel-logic.ts';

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

const asked = (request: unknown, headless_update?: unknown, over: Partial<PanelDevice> = {}) =>
	({
		id: '700100001',
		device_type: 'neodesk-headless',
		telemetry: { headless_update, headless_update_now: { available: true, request } },
		...over
	}) as unknown as PanelDevice;
const editor = (p: string) => p === 'device.edit';

test('Update now is offered where the device takes it, to accounts that edit devices', () => {
	expect(canUpdateNow(asked(undefined), editor)).toBe(true);
	expect(panelActions(asked(undefined), editor).manage).toContain('update-now');
	expect(canUpdateNow(asked(undefined), (p) => p !== 'device.edit')).toBe(false);
	expect(canUpdateNow(asked(undefined, undefined, { banned: true }), editor)).toBe(false);
	expect(canUpdateNow(asked(undefined, undefined, { telemetry: {} }), editor)).toBe(false);
	expect(canUpdateNow(asked({ state: 'queued' }), editor)).toBe(false);
	expect(canUpdateNow(asked({ state: 'waiting' }), editor)).toBe(false);
	expect(canUpdateNow(asked({ state: 'newest' }), editor)).toBe(true);
	expect(updateLines(asked({ state: 'newest' }))).toEqual([
		{ key: 'device_detail.update_now_newest', open: [] }
	]);
	expect(canUpdateNow(asked({ state: 'refused' }), editor)).toBe(true);
});

test('a waiting update names what was open, and the version once the device does', () => {
	const request = { state: 'waiting', waits_for: ['session', 'other', 'audit_record'] };
	const open = ['device_detail.update_now_wait_session', 'device_detail.update_now_wait_audit_record'];
	expect(updateLines(asked(request))).toEqual([{ key: 'device_detail.update_now_waiting', open }]);
	expect(updateLines(asked(request, { state: 'waiting', version: '1.7.3', reason: 'open' }))).toEqual([
		{ key: 'device_detail.headless_state_waiting', version: '1.7.3', reason: '', open }
	]);
});

test('a new request hides the failure before it, and a refusal says why', () => {
	const failed = { state: 'failed', version: '1.7.3', reason: 'it did not start' };
	const keys = (request: unknown) => updateLines(asked(request, failed)).map((l) => l.key);
	expect(keys({ state: 'queued' })).toEqual(['device_detail.update_now_queued']);
	expect(keys({ state: 'unchanged' })).toEqual(['device_detail.headless_state_failed']);
	expect(keys(undefined)).toEqual(['device_detail.headless_state_failed']);
	expect(keys({ state: 'refused', code: 'no_self_update' })).toEqual([
		'device_detail.update_now_refused_no_self_update'
	]);
	expect(keys({ state: 'refused', code: 'new_code' })).toEqual(['device_detail.update_now_refused']);
});
