// @vitest-environment node
import { afterEach, describe, expect, test } from 'vitest';
import type { Contract } from '../../../src/lib/api/billing.ts';
import {
	amountFromMinutes,
	billingTab,
	contractPatch,
	contractValues,
	datesInOrder,
	filterByDevice,
	filterContracts,
	filterPackages,
	formatMinutes,
	mergeEnded,
	minutesFromAmount,
	newContractBody,
	rateValid,
	opensSettings,
	roundingChoice,
	roundingMinutes,
	sameDay,
	serverMonth,
	thisMonth,
	usageRows,
	type AssignValues
} from '../../../src/lib/serverarea/billing.ts';
import { formatDate, formatMoney, formatMonth, moneyInput, parseMoney } from '#lib/i18n/format.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { CURRENCY_CODES, MINOR_DIGITS } from '../../../src/lib/serverarea/currencies.ts';

const contract = (over: Partial<Contract> = {}): Contract => ({
	id: 'c1',
	target_type: 'device_group',
	target_key: 'g1',
	target_name: 'Harbor',
	package_id: 'p1',
	package_name: 'Basic',
	status: 'active',
	remaining_minutes: 100,
	hourly_rate_minor: 0,
	overage_rate_minor: null,
	currency: 'EUR',
	valid_from: '',
	valid_until: '',
	current_period_ym: '2026-11',
	...over
});

describe('money in minor units', () => {
	afterEach(() => {
		setFormatPrefs({ formats: 'en-US' });
	});
	const plain = (s: string) => s.replace(/[\u00a0\u202f]/g, ' ');
	test("amounts take the currency's minor digits from the ISO 4217 table", () => {
		expect(MINOR_DIGITS.EUR).toBe(2);
		expect(MINOR_DIGITS.JPY).toBe(0);
		expect(MINOR_DIGITS.BHD).toBe(3);
		expect(CURRENCY_CODES).toContain('PLN');
		expect(CURRENCY_CODES).not.toContain('XAU');
	});
	test("formatMoney shows minor units in the reader's format", () => {
		setFormatPrefs({ formats: 'en-US' });
		expect(formatMoney(123450, 'EUR')).toBe('€1,234.50');
		expect(formatMoney(1235, 'JPY')).toBe('¥1,235');
		expect(plain(formatMoney(1234, 'BHD'))).toBe('BHD 1.234');
		expect(formatMoney(5, 'EUR')).toBe('€0.05');
		expect(formatMoney(null, 'EUR')).toBe('€0.00');
		setFormatPrefs({ formats: 'de-DE' });
		expect(plain(formatMoney(123450, 'EUR'))).toBe('1.234,50 €');
		expect(plain(formatMoney(1235, 'JPY'))).toBe('1.235 ¥');
	});
	test("a code Intl refuses shows the number with the table's digits", () => {
		setFormatPrefs({ formats: 'en-US' });
		expect(formatMoney(150, 'NOT-A-CODE')).toBe('1.50 NOT-A-CODE');
	});
	test("parseMoney reads the reader's format into minor units", () => {
		setFormatPrefs({ formats: 'en-US' });
		expect(parseMoney('1,234.50', 'EUR')).toBe(123450);
		expect(parseMoney('12.5', 'EUR')).toBe(1250);
		expect(parseMoney('12', 'EUR')).toBe(1200);
		expect(parseMoney('0', 'EUR')).toBe(0);
		expect(parseMoney('1235', 'JPY')).toBe(1235);
		expect(parseMoney('1.234', 'BHD')).toBe(1234);
		expect(parseMoney('0.1', 'BHD')).toBe(100);
		// More decimals than the currency has, negative, not a number, empty
		expect(parseMoney('12.5', 'JPY')).toBeNull();
		expect(parseMoney('1.005', 'EUR')).toBeNull();
		expect(parseMoney('-1', 'EUR')).toBeNull();
		expect(parseMoney('12.', 'EUR')).toBeNull();
		expect(parseMoney('abc', 'EUR')).toBeNull();
		expect(parseMoney('1,23,4', 'EUR')).toBeNull();
		expect(parseMoney('', 'EUR')).toBeNull();
		// A comma that can't be grouping is the decimal sign
		expect(parseMoney('12,50', 'EUR')).toBe(1250);
		setFormatPrefs({ formats: 'de-DE' });
		expect(parseMoney('1.234,50', 'EUR')).toBe(123450);
		expect(parseMoney('12,5', 'EUR')).toBe(1250);
		expect(parseMoney('12.50', 'EUR')).toBe(1250);
		expect(parseMoney('1.250', 'JPY')).toBe(1250);
		expect(parseMoney('12,505', 'EUR')).toBeNull();
	});
	test('moneyInput gives the field its text back', () => {
		setFormatPrefs({ formats: 'en-US' });
		expect(moneyInput(123450, 'EUR')).toBe('1234.50');
		expect(moneyInput(1235, 'JPY')).toBe('1235');
		expect(moneyInput(null, 'EUR')).toBe('');
		setFormatPrefs({ formats: 'de-DE' });
		expect(moneyInput(123450, 'EUR')).toBe('1234,50');
		expect(parseMoney(moneyInput(123450, 'EUR'), 'EUR')).toBe(123450);
		expect(rateValid('', 'EUR')).toBe(true);
		expect(rateValid('1,5', 'JPY')).toBe(false);
	});
});

describe('billing URL', () => {
	test('tabs and the old ones mapped onto them', () => {
		expect(billingTab('sessions')).toBe('sessions');
		expect(billingTab('reports')).toBe('reports');
		expect(billingTab('packages')).toBe('packages');
		expect(billingTab('overview')).toBe('packages');
		expect(billingTab('settings')).toBe('packages');
		expect(billingTab(null)).toBe('packages');
	});
	test('?settings=1 and ?tab=settings open the billing settings', () => {
		expect(opensSettings(new URLSearchParams('settings=1'))).toBe(true);
		expect(opensSettings(new URLSearchParams('tab=settings'))).toBe(true);
		expect(opensSettings(new URLSearchParams('tab=packages'))).toBe(false);
	});
});

describe('values', () => {
	test('minutes as hours and minutes', () => {
		expect(formatMinutes(260)).toBe('4 hr 20 min');
		expect(formatMinutes(1680)).toBe('28 hr');
		expect(formatMinutes(0)).toBe('0 min');
		expect(formatMinutes(null)).toBe('0 min');
	});
	test('months', () => {
		expect(formatMonth('2026-11')).toBe('November 2026');
		expect(formatMonth('garbage')).toBe('-');
		expect(thisMonth(new Date(2026, 0, 5))).toBe('2026-01');
	});
	test('an end on the start day', () => {
		expect(sameDay('2026-11-07T10:00:00Z', '2026-11-07T12:00:00Z')).toBe(true);
		expect(sameDay('2026-11-07T10:00:00Z', '2026-11-09T09:00:00Z')).toBe(false);
		expect(sameDay('2026-11-07T10:00:00Z', '')).toBe(false);
	});
	test("the day turns at midnight in the account's time zone", () => {
		setFormatPrefs({ timeZone: 'Asia/Tokyo' });
		expect(sameDay('2026-11-07T14:30:00Z', '2026-11-07T15:30:00Z')).toBe(false);
		setFormatPrefs({ timeZone: 'America/New_York' });
		expect(sameDay('2026-11-07T14:30:00Z', '2026-11-07T15:30:00Z')).toBe(true);
		setFormatPrefs({ timeZone: '' });
	});
});

describe('package sheet', () => {
	test('included time in hours when it divides evenly', () => {
		expect(amountFromMinutes(600)).toEqual({ amount: '10', unit: 'hours' });
		expect(amountFromMinutes(90)).toEqual({ amount: '90', unit: 'minutes' });
		expect(minutesFromAmount('1.5', 'hours')).toBe(90);
		expect(minutesFromAmount('45', 'minutes')).toBe(45);
		expect(minutesFromAmount('-3', 'hours')).toBe(0);
	});
	test('rounding: a listed step or a custom one', () => {
		expect(roundingChoice(15)).toEqual({ choice: '15', custom: '15' });
		expect(roundingChoice(7)).toEqual({ choice: 'custom', custom: '7' });
		expect(roundingChoice(null).choice).toBe('1');
		expect(roundingChoice(1)).toEqual({ choice: '1', custom: '15' });
		expect(roundingMinutes('', '')).toBe(1);
		expect(roundingMinutes('custom', '7')).toBe(7);
		expect(roundingMinutes('custom', '')).toBe(15);
		expect(roundingMinutes('30', '7')).toBe(30);
	});
	test('search', () => {
		const list = [
			{ name: 'Basic', description: '5 hours' },
			{ name: 'Business', description: 'small offices' }
		];
		expect(filterPackages(list, 'OFFICE').map((p) => p.name)).toEqual(['Business']);
	});
});

describe('assignments', () => {
	const values = (over: Partial<AssignValues> = {}): AssignValues => ({
		targetKey: 'g1',
		packageId: 'p1',
		remaining: '',
		hourlyRate: '',
		overageRate: '',
		validFrom: '',
		validUntil: '',
		...over
	});

	test('a new assignment leaves out empty optional fields', () => {
		expect(newContractBody(values(), { currency: 'CHF' })).toEqual({
			target_type: 'device_group',
			target_key: 'g1',
			package_id: 'p1'
		});
		expect(
			newContractBody(
				values({
					remaining: '30',
					hourlyRate: '0',
					overageRate: '12.5',
					validFrom: '2026-11-01',
					validUntil: '2026-12-31'
				}),
				undefined
			)
		).toEqual({
			target_type: 'device_group',
			target_key: 'g1',
			package_id: 'p1',
			remaining_minutes: 30,
			hourly_rate_minor: 0,
			overage_rate_minor: 1250,
			valid_from: '2026-11-01T00:00:00Z',
			valid_until: '2026-12-31T23:59:59Z'
		});
	});
	test('an edit sends the numbers that changed and clears empty dates', () => {
		const before = values({ remaining: '600', hourlyRate: '0', overageRate: '9' });
		expect(
			contractPatch(values({ remaining: '5', hourlyRate: '0', overageRate: '9' }), before, 'EUR')
		).toEqual({
			remaining_minutes: 5,
			valid_from: null,
			valid_until: null
		});
	});
	test('an edit of the end date alone leaves the remaining minutes and rates the list loaded alone', () => {
		const loaded = contractValues(
			contract({ remaining_minutes: 600, hourly_rate_minor: 5000, overage_rate_minor: 900 })
		);
		expect(contractPatch({ ...loaded, validUntil: '2026-12-31' }, loaded, 'EUR')).toEqual({
			valid_from: null,
			valid_until: '2026-12-31T23:59:59Z'
		});
		// A cleared overage rate is sent as null, so the package's rate applies again
		expect(contractPatch({ ...loaded, overageRate: '' }, loaded, 'EUR')).toMatchObject({
			overage_rate_minor: null
		});
		// A changed rate is sent in minor units of the assignment's currency
		expect(contractPatch({ ...loaded, hourlyRate: '1500' }, loaded, 'JPY')).toMatchObject({
			hourly_rate_minor: 1500
		});
	});
	test('an assignment as sheet values', () => {
		expect(
			contractValues(contract({ valid_from: '2026-11-01T00:00:00Z', overage_rate_minor: 900 }))
		).toMatchObject({
			remaining: '100',
			hourlyRate: '0.00',
			overageRate: '9.00',
			validFrom: '2026-11-01',
			validUntil: ''
		});
		expect(contractValues(contract()).overageRate).toBe('');
	});
	test('dates in order', () => {
		expect(datesInOrder('2026-11-02', '2026-11-01')).toBe(false);
		expect(datesInOrder('2026-11-01', '2026-11-01')).toBe(true);
		expect(datesInOrder('', '2026-11-01')).toBe(true);
	});
	test('search by target, key and package', () => {
		const list = [contract(), contract({ id: 'c2', target_name: 'Clinic', package_name: 'Care' })];
		expect(filterContracts(list, 'care').map((c) => c.id)).toEqual(['c2']);
		expect(filterContracts(list, 'g1')).toHaveLength(2);
	});
});

describe('included time this month', () => {
	const packages = [
		{ id: 'p1', name: 'Basic', included_minutes: 300 },
		{ id: 'p2', name: 'Pay as you go', included_minutes: 0 }
	];
	test('used = included minus remaining, fullest first, no included time last', () => {
		const rows = usageRows(
			[
				contract({ id: 'a', remaining_minutes: 250 }),
				contract({ id: 'b', remaining_minutes: 0 }),
				contract({ id: 'c', package_id: 'p2', package_name: '' })
			],
			packages,
			'2026-11'
		);
		expect(rows.map((r) => [r.contract.id, r.used, r.included])).toEqual([
			['b', 300, 300],
			['a', 50, 300],
			['c', 0, 0]
		]);
		expect(rows[2]?.packageName).toBe('Pay as you go');
	});
	test('a period from an earlier month counts as unused (the server resets it)', () => {
		const rows = usageRows(
			[contract({ remaining_minutes: 0, current_period_ym: '2026-10' })],
			packages,
			'2026-11'
		);
		expect(rows[0]?.used).toBe(0);
	});
});

describe('sessions', () => {
	test('device filter by ID and name', () => {
		const list = [
			{ device_id: '900100001', device_name: 'reception' },
			{ device_id: '900100017', device_name: 'sales-laptop' }
		];
		expect(filterByDevice(list, 'SALES').map((s) => s.device_id)).toEqual(['900100017']);
		expect(filterByDevice(list, '0001')).toHaveLength(2);
	});
	test('ended sessions from two lists, newest first', () => {
		const merged = mergeEnded([
			[{ started_at: '2026-11-01T10:00:00Z' }],
			[{ started_at: '2026-11-05T10:00:00Z' }, { started_at: '2026-11-03T10:00:00Z' }]
		]);
		expect(merged.map((s) => s.started_at.slice(8, 10))).toEqual(['05', '03', '01']);
	});
});

describe('validity dates', () => {
	afterEach(() => setFormatPrefs({ timeZone: '' }));

	test('an assignment from 1 to 30 Nov reads so east and west of UTC', () => {
		// The list shows them as <Time kind="date" timeZone="UTC" label={false}>
		for (const zone of ['Europe/Berlin', 'America/New_York']) {
			setFormatPrefs({ timeZone: zone });
			expect(formatDate('2026-11-01T00:00:00Z', { timeZone: 'UTC', label: false })).toBe('Nov 1, 2026');
			expect(formatDate('2026-11-30T23:59:59Z', { timeZone: 'UTC', label: false })).toBe('Nov 30, 2026');
		}
	});
});

describe('the month of included time', () => {
	test("the server's billing month counts, not the browser's", async () => {
		const browserInDecember = new Date(2026, 11, 1, 0, 30);
		const month = await serverMonth(
			[{ id: 'p1' }],
			async () => ({ period_ym: '2026-11' }),
			browserInDecember
		);
		expect(month).toBe('2026-11');
		const [row] = usageRows(
			[contract({ package_id: 'p1', remaining_minutes: 100, current_period_ym: '2026-11' })],
			[{ id: 'p1', name: 'Basic', included_minutes: 600 }],
			month
		);
		expect(row?.used).toBe(500);
	});

	test("without a package or a preview, the month on the server's clock", async () => {
		// 1 December, 01:00 in Tokyo; still November in UTC and in Europe
		setFormatPrefs({ serverTimeZone: 'Asia/Tokyo', timeZone: 'Europe/Berlin' });
		const now = new Date('2026-11-30T16:00:00Z');
		try {
			expect(await serverMonth([], async () => ({ period_ym: '2026-11' }), now)).toBe('2026-12');
			expect(await serverMonth([{ id: 'p1' }], () => Promise.reject(new Error('x')), now)).toBe('2026-12');
		} finally {
			setFormatPrefs({ serverTimeZone: 'UTC', timeZone: '' });
		}
	});
});
