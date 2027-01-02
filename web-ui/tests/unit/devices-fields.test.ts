// @vitest-environment node
/**
 * Device fields in the device list (lib/devices/fields.ts). The devices
 * and the expected results are those of the server's route test
 * (console/routes/devices/fields_test.go), so both sides keep the same
 * devices for the same filter and order them the same way.
 */
import { parseDay } from '#lib/devicefields/model.ts';
import { describe, expect, test } from 'vitest';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import type { FieldDef } from '../../src/lib/api/deviceFields.ts';
import {
	checkCondition,
	fieldSearchText,
	fieldSortValue,
	fieldValueText,
	filterByFields,
	knownFieldState,
	parseCondition,
	parseNumber,
	readFieldUrl,
	seenFields,
	writeFieldUrl,
	type FieldCondition,
	type FieldDevice
} from '../../src/lib/devices/fields.ts';
import { sortRows } from '#lib/ui/table.ts';

function def(key: string, type: FieldDef['type'], more: Partial<FieldDef> = {}): FieldDef {
	return {
		id: 0,
		org_id: '',
		key,
		label: key,
		type,
		help: '',
		default: null,
		required: false,
		restricted: false,
		personal: false,
		multiple: false,
		choices: [],
		position: 0,
		kept_by: '',
		can_manage: false,
		...more
	};
}

const FIELDS: FieldDef[] = [
	def('customer', 'text'),
	def('seats', 'number'),
	def('until', 'date'),
	def('managed', 'yesno'),
	def('tier', 'choice', {
		choices: [
			{ id: 1, label: 'Gold' },
			{ id: 2, label: 'Silver' },
			{ id: 3, label: 'Bronze' }
		]
	}),
	def('secret', 'text', { restricted: true }),
	def('acme_site', 'text', { org_id: 'acme' }),
	def('region', 'text', { default: 'Nordwest' })
];

// As GET /api/devices gives them to super_admin: PC1 and PC4 in Acme
const DEVICES: FieldDevice[] = [
	{
		id: 'PC1',
		fields: {
			customer: 'Acme Berlin',
			seats: 120,
			until: '2027-01-01',
			managed: true,
			tier: 'Silver',
			secret: 'zebra-77',
			acme_site: 'Kreuzberg',
			region: 'Ost'
		}
	},
	{
		id: 'PC2',
		fields: {
			customer: 'Initech',
			seats: 9,
			until: '2026-12-01',
			managed: false,
			tier: 'Gold',
			secret: 'apple-12',
			region: 'Nordwest'
		}
	},
	{
		id: 'PC3',
		fields: { customer: 'Globex', seats: 10, until: '2026-09-30', tier: 'Bronze', region: 'Nordwest' }
	},
	{ id: 'PC4', fields: { acme_site: null, region: 'Nordwest' } },
	{ id: 'rt_1', fields: {} }
];

const ids = (list: FieldDevice[]) => list.map((d) => d.id);
const conds = (...texts: string[]) => texts.map((t) => parseCondition(t) as FieldCondition);

describe('filterByFields', () => {
	test.each([
		[['seats:min:10'], ['PC1', 'PC3']],
		[['seats:max:10'], ['PC2', 'PC3']],
		[
			['until:min:2026-12-01', 'until:max:2027-01-31'],
			['PC1', 'PC2']
		],
		[['customer:contains:ACME'], ['PC1']],
		[['customer:eq:globex'], ['PC3']],
		[['managed:eq:no'], ['PC2']],
		[['tier:eq:gold'], ['PC2']],
		[['managed:empty'], ['PC3', 'PC4']],
		[['customer:notempty', 'seats:min:10', 'tier:eq:Bronze'], ['PC3']],
		[['region:eq:nordwest'], ['PC2', 'PC3', 'PC4']],
		[['acme_site:empty'], ['PC4']]
	])('%j keeps %j, as the server does', (filters, want) => {
		expect(ids(filterByFields(DEVICES, conds(...filters), FIELDS))).toEqual(want);
	});

	test('numbers compare as numbers, not as text', () => {
		// As text "9" > "10"; as numbers 9 < 10
		expect(ids(filterByFields(DEVICES, conds('seats:min:9.5'), FIELDS))).toEqual(['PC1', 'PC3']);
		expect(ids(filterByFields(DEVICES, conds('seats:eq:1.2e2'), FIELDS))).toEqual(['PC1']);
	});

	test('a remote target meets no condition, not even empty', () => {
		expect(ids(filterByFields(DEVICES, conds('customer:empty'), FIELDS))).toEqual(['PC4']);
	});

	test('no conditions keep the list as it is', () => {
		expect(filterByFields(DEVICES, [], FIELDS)).toBe(DEVICES);
	});

	test('a condition the server refuses keeps no device', () => {
		for (const bad of [
			'nosuch:eq:x',
			'seats:contains:1',
			'seats:min:many',
			'tier:eq:Platinum',
			'managed:eq:maybe'
		]) {
			expect(filterByFields(DEVICES, conds(bad), FIELDS), bad).toEqual([]);
		}
		// A restricted field the account doesn't see is a key that doesn't exist
		const viewer = seenFields(FIELDS, false);
		expect(viewer.some((f) => f.key === 'secret')).toBe(false);
		expect(filterByFields(DEVICES, conds('secret:notempty'), viewer)).toEqual([]);
		expect(ids(filterByFields(DEVICES, conds('secret:notempty'), seenFields(FIELDS, true)))).toEqual([
			'PC1',
			'PC2'
		]);
	});

	test('a choice field with several values meets eq on any of them', () => {
		const tags = def('tags', 'choice', {
			multiple: true,
			choices: [
				{ id: 1, label: 'Lab' },
				{ id: 2, label: 'Office' }
			]
		});
		const list: FieldDevice[] = [
			{ id: 'A', fields: { tags: ['Lab', 'Office'] } },
			{ id: 'B', fields: { tags: ['Office'] } },
			{ id: 'C', fields: {} }
		];
		expect(ids(filterByFields(list, conds('tags:eq:lab'), [tags]))).toEqual(['A']);
		expect(ids(filterByFields(list, conds('tags:eq: OFFICE '), [tags]))).toEqual(['A', 'B']);
		expect(ids(filterByFields(list, conds('tags:empty'), [tags]))).toEqual(['C']);
	});
});

describe('values the server reads', () => {
	test('checkCondition takes the operators of each type', () => {
		const ok = (t: string) => checkCondition(parseCondition(t) as FieldCondition, FIELDS) !== null;
		expect(ok('customer:contains:a')).toBe(true);
		expect(ok('customer:min:a')).toBe(false);
		expect(ok('seats:contains:1')).toBe(false);
		expect(ok('until:max:2026-02-30')).toBe(false);
		expect(ok('until:max:2026-02-28')).toBe(true);
		expect(ok('managed:min:1')).toBe(false);
		expect(ok('tier:empty')).toBe(true);
	});

	test('parseNumber reads what strconv.ParseFloat reads', () => {
		expect(parseNumber(' 12.5 ')).toBe(12.5);
		expect(parseNumber('-3')).toBe(-3);
		expect(parseNumber('.5')).toBe(0.5);
		expect(parseNumber('1e3')).toBe(1000);
		expect(parseNumber('')).toBeNull();
		expect(parseNumber('12a')).toBeNull();
		expect(parseNumber('Infinity')).toBeNull();
		expect(parseNumber('NaN')).toBeNull();
	});

	test('parseDay counts days since 1970 and refuses dates that do not exist', () => {
		expect(parseDay('1970-01-01')).toBe(0);
		expect(parseDay('1970-01-02')).toBe(1);
		expect(parseDay('1969-12-31')).toBe(-1);
		expect(parseDay('2026-12-31')).toBe(20818);
		expect(parseDay('0099-01-01')).toBe(-683368);
		expect(parseDay('2026-13-01')).toBeNull();
		expect(parseDay('2026-1-01')).toBeNull();
		expect(parseDay('31.12.2026')).toBeNull();
	});

	test('parseCondition reads key:op:value with colons in the value', () => {
		expect(parseCondition('link:contains:https://x')).toEqual({
			key: 'link',
			op: 'contains',
			value: 'https://x'
		});
		expect(parseCondition(' seats:MIN:3 ')).toEqual({ key: 'seats', op: 'min', value: '3' });
		expect(parseCondition('tier:empty')).toEqual({ key: 'tier', op: 'empty', value: '' });
		expect(parseCondition('broken')).toBeNull();
		expect(parseCondition('seats:between:3')).toBeNull();
	});
});

describe('sorting a field column', () => {
	const order = (key: string, dir: 'asc' | 'desc') => {
		const field = FIELDS.find((f) => f.key === key) as FieldDef;
		return ids(
			sortRows(DEVICES, { sortValue: (d) => fieldSortValue(field, d.fields?.[key]), dir, locale: 'en' })
		);
	};

	test.each([
		['seats', 'asc', ['PC2', 'PC3', 'PC1', 'PC4', 'rt_1']],
		['seats', 'desc', ['PC1', 'PC3', 'PC2', 'PC4', 'rt_1']],
		['until', 'asc', ['PC3', 'PC2', 'PC1', 'PC4', 'rt_1']],
		['customer', 'asc', ['PC1', 'PC3', 'PC2', 'PC4', 'rt_1']],
		['tier', 'asc', ['PC2', 'PC1', 'PC3', 'PC4', 'rt_1']],
		['managed', 'desc', ['PC1', 'PC2', 'PC3', 'PC4', 'rt_1']]
	] as const)('%s %s gives %j, as the server does', (key, dir, want) => {
		expect(order(key, dir)).toEqual(want);
	});
});

describe('showing and searching values', () => {
	test('fieldValueText', () => {
		const yesNo = { yes: 'Yes', no: 'No' };
		expect(fieldValueText(def('m', 'yesno'), false, yesNo)).toBe('No');
		expect(fieldValueText(def('m', 'yesno'), true, yesNo)).toBe('Yes');
		expect(fieldValueText(def('t', 'choice', { multiple: true }), ['A', 'B'], yesNo)).toBe('A, B');
		// Dates and numbers as the device panel writes them
		expect(fieldValueText(def('d', 'date'), '2027-01-13', yesNo)).toBe('Jan 13, 2027');
		setFormatPrefs({ formats: 'de-DE' });
		expect(fieldValueText(def('d', 'date'), '2027-01-13', yesNo)).toBe('13.01.2027');
		setFormatPrefs({ formats: 'auto' });
		expect(fieldValueText(def('n', 'number'), 1234.5, yesNo)).toBe('1,234.5');
		expect(fieldValueText(def('n', 'number'), 0, yesNo)).toBe('0');
		expect(fieldValueText(def('n', 'number'), null, yesNo)).toBe('');
	});

	test('the search looks through text, long text and link values only', () => {
		const fields = [
			def('a', 'text'),
			def('b', 'longtext'),
			def('c', 'link'),
			def('d', 'choice'),
			def('e', 'date')
		];
		const d = {
			id: 'X',
			fields: { a: 'Acme', b: 'Second Floor', c: 'https://wiki/X', d: 'Gold', e: '2026-01-01' }
		};
		const text = fieldSearchText(d, fields);
		expect(text).toContain('acme');
		expect(text).toContain('second floor');
		expect(text).toContain('https://wiki/x');
		expect(text).not.toContain('gold');
		expect(text).not.toContain('2026');
	});
});

describe('the address', () => {
	test('reads columns, conditions and a field sort', () => {
		const state = readFieldUrl(
			new URLSearchParams(
				'fc=customer,seats,customer&f=seats:min:10&f=link:contains:a:b&f=seats:min:10&sortBy=field.until&sortOrder=DESC&search=x'
			)
		);
		expect(state.columns).toEqual(['customer', 'seats']);
		expect(state.conditions).toEqual([
			{ key: 'seats', op: 'min', value: '10' },
			{ key: 'link', op: 'contains', value: 'a:b' }
		]);
		expect(state.sort).toEqual({ column: 'field.until', dir: 'desc' });
		expect(readFieldUrl(new URLSearchParams('sortBy=hostname')).sort).toBeNull();
	});

	test('writes them back, keeps the other parameters and reads the same state again', () => {
		const state = {
			columns: ['customer', 'tier'],
			conditions: conds('seats:min:10', 'managed:empty', 'customer:contains:a&b'),
			sort: { column: 'field.seats', dir: 'desc' as const }
		};
		const url = writeFieldUrl(new URL('https://h/devices?search=x&open=PC1&f=old:empty'), state);
		expect(url.searchParams.get('search')).toBe('x');
		expect(url.searchParams.get('open')).toBe('PC1');
		expect(url.searchParams.getAll('f')).toEqual(['seats:min:10', 'managed:empty', 'customer:contains:a&b']);
		expect(readFieldUrl(url.searchParams)).toEqual(state);
	});

	test('an empty state leaves no field parameters, and a sort by another column takes the field sort out', () => {
		const url = writeFieldUrl(
			new URL('https://h/devices?fc=a&f=a:empty&sortBy=field.a&sortOrder=asc&status=online'),
			{
				columns: [],
				conditions: [],
				sort: { column: 'hostname', dir: 'asc' }
			}
		);
		expect(url.search).toBe('?status=online');
	});

	test('knownFieldState drops what the account does not see', () => {
		const state = readFieldUrl(
			new URLSearchParams('fc=customer,secret&f=secret:empty&f=seats:min:1&sortBy=field.secret')
		);
		const known = knownFieldState(state, seenFields(FIELDS, false));
		expect(known.columns).toEqual(['customer']);
		expect(known.conditions).toEqual(conds('seats:min:1'));
		expect(known.sort).toBeNull();
	});
});
