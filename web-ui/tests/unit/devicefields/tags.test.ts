// @vitest-environment node
/**
 * Tags name:value as device fields without a DOM (lib/devicefields/tags.ts):
 * the rows of the preview, the checks of what the admin changed and the
 * body that converts the ticked rows.
 */
import { describe, expect, test } from 'vitest';
import {
	conversionBody,
	conversionProblems,
	conversionRows,
	hasProblems
} from '../../../src/lib/devicefields/tags.ts';

const LIMITS = { key: 40, label: 80, fields: 50 };

const groups = [
	{ name: 'Customer', key: 'customer', label: 'Customer', conflicts: [], too_long: [] },
	{ name: 'room', key: 'room', label: 'room', conflicts: [], too_long: [] },
	{ name: 'site', key: 'site', label: 'site', conflicts: [{ device_id: 'PC3' }], too_long: [] },
	{ name: 'note', key: 'note', label: 'note', conflicts: [], too_long: [{ device_id: 'PC1' }] }
];

describe('tag conversion', () => {
	test('every group that can be converted is ticked; one with a conflict is blocked', () => {
		const rows = conversionRows(groups);
		expect(rows.map((r) => [r.name, r.on, r.blocked])).toEqual([
			['Customer', true, false],
			['room', true, false],
			['site', false, true],
			['note', false, true]
		]);
	});

	test('the body has the ticked rows with their keys and names, never a blocked one', () => {
		const rows = conversionRows(groups);
		rows[1]!.key = ' room_number ';
		rows[1]!.label = 'Room number';
		rows[2]!.on = true;
		expect(conversionBody(rows)).toEqual([
			{ name: 'Customer', key: 'customer', label: 'Customer' },
			{ name: 'room', key: 'room_number', label: 'Room number' }
		]);
	});

	test('keys must be valid, free and not shared by two ticked rows; names must be there', () => {
		const rows = conversionRows(groups);
		rows[1]!.key = 'customer';
		rows[0]!.label = ' ';
		let p = conversionProblems(rows, new Set(), LIMITS, 0);
		expect(p.keys).toEqual({ Customer: 'key_taken', room: 'key_taken' });
		expect(p.labels).toEqual({ Customer: 'label_required' });
		expect(hasProblems(p)).toBe(true);

		rows[1]!.key = 'Room';
		rows[0]!.label = 'Customer';
		p = conversionProblems(rows, new Set(['customer']), LIMITS, 0);
		expect(p.keys).toEqual({ Customer: 'key_taken', room: 'key_invalid' });

		rows[0]!.key = 'client';
		rows[1]!.key = 'room';
		p = conversionProblems(rows, new Set(['customer']), LIMITS, 0);
		expect(hasProblems(p)).toBe(false);
	});

	test('the ticked rows must fit in the fields the server may have, and one must be ticked', () => {
		const rows = conversionRows(groups);
		expect(conversionProblems(rows, new Set(), LIMITS, 49).full).toBe(true);
		expect(conversionProblems(rows, new Set(), LIMITS, 48).full).toBe(false);
		for (const r of rows) r.on = false;
		const p = conversionProblems(rows, new Set(), LIMITS, 0);
		expect(p.none).toBe(true);
		expect(hasProblems(p)).toBe(true);
	});
});
