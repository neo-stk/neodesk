// @vitest-environment node
import { describe, expect, test } from 'vitest';
import type { DlpDeviceReport } from '../../../src/lib/api/dataguard.ts';
import {
	appliesSince,
	appliesState,
	deviceReason,
	dgTabFrom,
	fileEventDetails,
	filterByState,
	filterReports,
	reasonText
} from '../../../src/lib/rules/dataguard.ts';

const type = (policy_type: string, supported: boolean, partial = false, reason = '', since = '') => ({
	policy_type,
	supported,
	partial,
	reason_code: '',
	reason,
	since
});
const dev = (
	device_id: string,
	hostname: string,
	types: DlpDeviceReport['types'],
	device_type = ''
): DlpDeviceReport => ({
	device_id,
	hostname,
	device_type,
	types,
	updated_at: ''
});

describe('data protection: what a computer applies', () => {
	test('applies all when every type is supported and none only in part', () => {
		expect(appliesState([type('file_transfer', true), type('file_type', true)])).toBe('all');
	});

	test('a partial type, or a type it cannot apply, means it applies only in part', () => {
		expect(appliesState([type('file_transfer', true, true)])).toBe('part');
		expect(appliesState([type('file_transfer', true), type('usb', false)])).toBe('part');
	});

	test('nothing supported is not applied', () => {
		expect(appliesState([type('usb', false)])).toBe('none');
		expect(appliesState([])).toBe('none');
	});

	test('the since shown is the newest of the reported types', () => {
		expect(
			appliesSince([
				type('a', true, false, '', '2026-01-01T00:00:00Z'),
				type('b', true, false, '', '2026-02-01T00:00:00Z')
			])
		).toBe('2026-02-01T00:00:00Z');
		expect(appliesSince([])).toBe('');
	});

	test('the search matches hostname, id, type and reason', () => {
		const list = [
			dev('PEER1', 'pc-sales', [type('file_transfer', true, true, 'not a service')]),
			dev('PEER2', 'pc-ops', [type('usb', false, false, 'unknown')])
		];
		expect(filterReports(list, 'sales').map((d) => d.device_id)).toEqual(['PEER1']);
		expect(filterReports(list, 'service').map((d) => d.device_id)).toEqual(['PEER1']);
		expect(filterReports(list, 'PEER2').map((d) => d.device_id)).toEqual(['PEER2']);
		expect(filterReports(list, '')).toHaveLength(2);
	});

	test('devices is a known tab, unknown falls back to policies', () => {
		expect(dgTabFrom('devices')).toBe('devices');
		expect(dgTabFrom('events')).toBe('events');
		expect(dgTabFrom('nope')).toBe('policies');
	});

	test('the state filter keeps only the chosen state', () => {
		const list = [
			dev('A', 'a', [type('file_transfer', true)]),
			dev('B', 'b', [type('file_transfer', true, true)]),
			dev('C', 'c', [])
		];
		expect(filterByState(list, '').map((d) => d.device_id)).toEqual(['A', 'B', 'C']);
		expect(filterByState(list, 'all').map((d) => d.device_id)).toEqual(['A']);
		expect(filterByState(list, 'part').map((d) => d.device_id)).toEqual(['B']);
		expect(filterByState(list, 'none').map((d) => d.device_id)).toEqual(['C']);
	});

	test('a reason code is said in words, an unknown code falls back to English', () => {
		const say = (k: string) => `T:${k}`;
		expect(reasonText(say, 'removable', 'english')).toBe('T:dataguard.reason_removable');
		expect(reasonText(say, 'what', 'english fallback')).toBe('english fallback');
	});

	test('a device that never reported says why, by its kind', () => {
		const say = (k: string) => k;
		expect(deviceReason(say, dev('M', 'm', [], 'meshagent'))).toBe('dataguard.not_applied_meshagent');
		expect(deviceReason(say, dev('O', 'o', [], 'neodesk-desktop'))).toBe('dataguard.not_applied_old_app');
		// A device that did report has no device-level reason (the types carry it).
		expect(deviceReason(say, dev('R', 'r', [type('file_transfer', true)]))).toBe('');
	});
});
