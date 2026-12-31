// @vitest-environment node
import { describe, expect, test } from 'vitest';
import type { DlpDeviceReport } from '../../../src/lib/api/dataguard.ts';
import { appliesSince, appliesState, dgTabFrom, filterReports } from '../../../src/lib/rules/dataguard.ts';

const type = (policy_type: string, supported: boolean, partial = false, reason = '', since = '') => ({
	policy_type,
	supported,
	partial,
	reason,
	since
});
const dev = (device_id: string, hostname: string, types: DlpDeviceReport['types']): DlpDeviceReport => ({
	device_id,
	hostname,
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
});
