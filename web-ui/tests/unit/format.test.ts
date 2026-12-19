/**
 * The console's one formatting module (src/lib/i18n/format.ts): every
 * function in en-US, en-GB, de, ja and ar, on 12- and 24-hour clocks, in a
 * time zone that is not the test runner's. Expected texts are what the
 * standard's table (lead/formats/STANDARD.md section 2) gives.
 */
import { render } from '@testing-library/svelte';
import fs from 'node:fs';
import path from 'node:path';
import { flushSync } from 'svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import {
	collatorFor,
	compareText,
	dayKey,
	fileStamp,
	dayStart,
	formatAxisDay,
	formatAxisTime,
	formatFrameRate,
	formatMilliseconds,
	formatBitRate,
	formatByteRate,
	formatBytes,
	formatClock,
	formatDate,
	formatDateTime,
	formatDuration,
	formatList,
	formatLocale,
	formatMoney,
	formatMonth,
	formatNumber,
	formatPercent,
	formatRelative,
	formatsChoices,
	formatTime,
	formatWeekday,
	LANGUAGE_FORMATS,
	moneyInput,
	parseDate,
	parseMoney,
	resolveFormats,
	shiftDay,
	timeZones,
	zoneOffset
} from '#lib/i18n/format.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import Time from '#lib/ui/Time.svelte';

const STRINGS = { time: { just_now: 'just now' } };
/** 14:03:05 UTC is 09:03:05 in New York, 23:03:05 in Tokyo */
const AT = '2026-12-02T14:03:05Z';
const NBSP = ' ';

let languages: string[] = ['en-US', 'en'];

beforeEach(() => {
	languages = ['en-US', 'en'];
	vi.spyOn(navigator, 'languages', 'get').mockImplementation(() => languages);
	setStrings('en', 'ltr', STRINGS);
	// Not the runner's zone, whatever it is
	setFormatPrefs({
		formats: 'auto',
		clock: 'auto',
		timeZone: 'America/New_York',
		serverTimeZone: 'Asia/Tokyo'
	});
});

afterEach(() => {
	setFormatPrefs({ formats: 'auto', clock: 'auto', timeZone: '', serverTimeZone: 'UTC', offered: [] });
});

/** Run with Formats and Clock set */
function as(formats: string, clock = 'auto') {
	setFormatPrefs({ formats, clock });
}

describe('the Formats locale', () => {
	test('Automatic is the first browser language with a region', () => {
		expect(formatLocale()).toBe('en-US');
		languages = ['fr', 'pt-BR', 'en-US'];
		expect(formatLocale()).toBe('pt-BR');
	});
	test('without a region it is the console language default region; English is en-GB', () => {
		languages = ['en'];
		expect(formatLocale()).toBe('en-GB');
		languages = ['de', 'fr'];
		setStrings('de', 'ltr', STRINGS);
		expect(formatLocale()).toBe('de-DE');
		setStrings('zh-TW', 'ltr', STRINGS);
		expect(formatLocale()).toBe('zh-TW');
		expect(resolveFormats('auto', [], 'xx')).toBe('en-GB');
	});
	test('a Formats setting wins over the browser and the console language', () => {
		as('ja-JP');
		expect(formatLocale()).toBe('ja-JP');
		// The console language does not change it
		setStrings('de', 'ltr', STRINGS);
		expect(formatDate(AT)).toBe('2026/12/02');
	});
	test('the default regions are the server’s (humanize/locales.json)', () => {
		const file = path.resolve(__dirname, '../../../neodesk-server/humanize/locales.json');
		const list = JSON.parse(fs.readFileSync(file, 'utf8')) as { languages: Record<string, string> };
		expect(LANGUAGE_FORMATS).toEqual(list.languages);
	});
	test('a component re-renders when Formats or Clock change', () => {
		const { container } = render(Time, { value: AT, relative: false });
		const shown = () => container.querySelector('time')?.firstChild?.textContent;
		expect(shown()).toBe('Dec 2, 2026, 9:03 AM');
		as('de-DE');
		flushSync();
		expect(shown()).toBe('02.12.2026, 09:03');
		as('en-US', '24h');
		flushSync();
		expect(shown()).toBe('Dec 2, 2026, 09:03');
	});
});

describe('dates and times', () => {
	const table: [
		string,
		{ date: string; dateTime: string; time12: string; time24: string; seconds: string; month: string }
	][] = [
		[
			'en-US',
			{
				date: 'Dec 2, 2026',
				dateTime: 'Dec 2, 2026, 9:03 AM',
				time12: '9:03 AM',
				time24: '09:03',
				seconds: '9:03:05 AM',
				month: 'December 2026'
			}
		],
		[
			'en-GB',
			{
				date: '2 Dec 2026',
				dateTime: '2 Dec 2026, 09:03',
				time12: '09:03 am',
				time24: '09:03',
				seconds: '09:03:05',
				month: 'December 2026'
			}
		],
		[
			'de-DE',
			{
				date: '02.12.2026',
				dateTime: '02.12.2026, 09:03',
				time12: '09:03 AM',
				time24: '09:03',
				seconds: '09:03:05',
				month: 'Dezember 2026'
			}
		],
		[
			'ja-JP',
			{
				date: '2026/12/02',
				dateTime: '2026/12/02 9:03',
				time12: '午前9:03',
				time24: '9:03',
				seconds: '9:03:05',
				month: '2026年12月'
			}
		],
		[
			'ar-EG',
			{
				date: '٠٢‏/١٢‏/٢٠٢٦',
				dateTime: '٠٢‏/١٢‏/٢٠٢٦، ٩:٠٣ ص',
				time12: '٩:٠٣ ص',
				time24: '٠٩:٠٣',
				seconds: '٩:٠٣:٠٥ ص',
				month: 'ديسمبر ٢٠٢٦'
			}
		]
	];
	test.each(table)('%s in the reader’s zone', (locale, want) => {
		as(locale);
		expect(formatDate(AT)).toBe(want.date);
		expect(formatDateTime(AT)).toBe(want.dateTime);
		expect(formatTime(AT, { seconds: true })).toBe(want.seconds);
		expect(formatMonth(AT)).toBe(want.month);
		as(locale, '12h');
		expect(formatTime(AT)).toBe(want.time12);
		expect(formatDateTime(AT).endsWith(want.time12)).toBe(true);
		as(locale, '24h');
		expect(formatTime(AT)).toBe(want.time24);
		expect(formatDateTime(AT).endsWith(want.time24)).toBe(true);
	});
	test('the browser’s zone when the account has none', () => {
		setFormatPrefs({ timeZone: '' });
		const browser = new Intl.DateTimeFormat().resolvedOptions().timeZone;
		expect(formatDateTime(AT)).toBe(
			new Intl.DateTimeFormat('en-US', { dateStyle: 'medium', timeStyle: 'short', timeZone: browser }).format(
				new Date(AT)
			)
		);
	});
	test('a value in another zone carries the zone’s name', () => {
		as('en-GB');
		expect(formatDateTime(AT, { zone: 'server' })).toBe('2 Dec 2026, 23:03 Asia/Tokyo');
		expect(formatTime(AT, { timeZone: 'Europe/Berlin' })).toBe('15:03 Europe/Berlin');
		expect(formatDate('2026-12-02T23:30:00Z', { timeZone: 'Asia/Tokyo' })).toBe('3 Dec 2026 Asia/Tokyo');
		expect(formatDate('2026-12-02T23:30:00Z', { timeZone: 'Asia/Tokyo', label: false })).toBe('3 Dec 2026');
		// A zone the browser doesn't know: the reader's, without a name
		expect(formatTime(AT, { timeZone: 'Mars/Olympus' })).toBe('09:03');
	});
	test('wall clock values are no instants: 12-hour readers see 8:00 AM', () => {
		as('en-US');
		expect(formatTime('08:00')).toBe('8:00 AM');
		expect(formatTime('20:30', { zone: 'server' })).toBe('8:30 PM Asia/Tokyo');
		as('en-US', '24h');
		expect(formatTime('08:00')).toBe('08:00');
		as('de-DE');
		expect(formatTime('08:00')).toBe('08:00');
		as('ja-JP', '12h');
		expect(formatTime('08:00')).toBe('午前8:00');
		expect(formatTime('25:00')).toBe('-');
	});
	test('calendar days and months are shown as they are, in any zone', () => {
		setFormatPrefs({ timeZone: 'Pacific/Honolulu' });
		as('en-GB');
		expect(formatDate('2026-12-02')).toBe('2 Dec 2026');
		expect(formatMonth('2026-11')).toBe('November 2026');
		expect(formatMonth('garbage')).toBe('-');
		as('de-DE');
		expect(formatMonth('2026-03')).toBe('März 2026');
	});
	test('day keys in the zone the value is shown in', () => {
		// 03:00 UTC on 2 Dec is still 1 Dec in New York
		expect(dayKey('2026-12-02T03:00:00Z')).toBe('2026-12-01');
		expect(dayKey('2026-12-02T03:00:00Z', { zone: 'server' })).toBe('2026-12-02');
		expect(dayKey('2026-12-02T03:00:00Z', { timeZone: 'UTC' })).toBe('2026-12-02');
		expect(dayKey(null)).toBe('');
		as('ar-EG');
		expect(dayKey(AT)).toBe('2026-12-02');
	});
	test('file names take the time on the server clock, in Latin digits', () => {
		as('ar-EG');
		expect(fileStamp('2026-12-02T03:04:05Z')).toBe('2026-12-02-12-04-05');
		expect(fileStamp('2026-12-02T15:00:00Z')).toBe('2026-12-03-00-00-00');
		expect(fileStamp(null)).toBe('');
	});
	test('empty values', () => {
		expect(formatDate(null)).toBe('-');
		expect(formatDateTime('', { empty: 'Never' })).toBe('Never');
		expect(formatTime(undefined, { empty: '' })).toBe('');
	});
});

describe('parseDate reads RFC 3339 only', () => {
	test('times with a zone, numbers and Dates', () => {
		expect(parseDate('2026-11-08T17:05:28.123Z')?.toISOString()).toBe('2026-11-08T17:05:28.123Z');
		expect(parseDate('2026-11-08T18:05:28+01:00')?.toISOString()).toBe('2026-11-08T17:05:28.000Z');
		expect(parseDate(Date.UTC(2026, 10, 8))?.toISOString()).toBe('2026-11-08T00:00:00.000Z');
		expect(parseDate(new Date(AT))?.toISOString()).toBe('2026-12-02T14:03:05.000Z');
	});
	test('text without a zone, a date alone, empty and zero dates are none', () => {
		for (const v of [
			'2026-11-08',
			'2026-11-08 17:05:28',
			'2026-11-08T17:05:28',
			'',
			0,
			null,
			'0001-01-01T00:00:00Z',
			'garbage'
		]) {
			expect(parseDate(v)).toBeNull();
		}
	});
});

describe('relative times', () => {
	const now = Date.parse('2026-11-09T12:00:00Z');
	test.each([
		['en-US', '5 minutes ago', 'in 2 days'],
		['en-GB', '5 minutes ago', 'in 2 days'],
		['de-DE', 'vor 5 Minuten', 'in 2 Tagen'],
		['ja-JP', '5 分前', '2 日後'],
		['ar-EG', 'قبل ٥ دقائق', 'خلال يومين']
	])('%s', (locale, ago, ahead) => {
		setStrings(locale, 'ltr', STRINGS);
		as(locale);
		expect(formatRelative('2026-11-09T11:55:00Z', { now })).toBe(ago);
		expect(formatRelative('2026-11-11T12:00:00Z', { now })).toBe(ahead);
		expect(formatRelative('2026-11-09T11:59:30Z', { now })).toBe('just now');
		// A week or more: the date
		expect(formatRelative('2026-10-01T12:00:00Z', { now })).toBe(formatDate('2026-10-01T12:00:00Z'));
		expect(formatRelative(null, { now, empty: '' })).toBe('');
	});
	test('uses the console language for relative times even when Formats differs (#966)', () => {
		setStrings('de', 'ltr', STRINGS);
		as('en-US');
		expect(formatRelative('2026-11-09T11:55:00Z', { now })).toBe('vor 5 Minuten');
		expect(formatNumber(1234.5)).toBe('1,234.5');
	});
});

describe('numbers, percent, sizes and rates', () => {
	test.each([
		['en-US', '1,234,567.891', '62%', '1.5 MB', '742 kB', '12.5 Mbit/s', '742 kB/s'],
		['en-GB', '1,234,567.891', '62%', '1.5 MB', '742 kB', '12.5 Mbit/s', '742 kB/s'],
		['de-DE', '1.234.567,891', `62${NBSP}%`, '1,5 MB', '742 kB', '12,5 Mbit/s', '742 kB/s'],
		['ja-JP', '1,234,567.891', '62%', '1.5 MB', '742 KB', '12.5 Mbit/s', '742 kB/s'],
		['ar-EG', '١٬٢٣٤٬٥٦٧٫٨٩١', '٦٢٪؜', '١٫٥ م.ب', '٧٤٢ كيلوبايت', '١٢٫٥ Mbit/s', '٧٤٢ kB/s']
	])('%s', (locale, number, percent, mb, kb, bits, bytes) => {
		as(locale);
		expect(formatNumber(1234567.891, { maximumFractionDigits: 3 })).toBe(number);
		expect(formatPercent(62)).toBe(percent);
		expect(formatPercent(0.62, { fraction: true })).toBe(percent);
		expect(formatBytes(1_500_000)).toBe(mb);
		expect(formatBytes(742_400)).toBe(kb);
		expect(formatBitRate(12_500_000)).toBe(bits);
		expect(formatByteRate(742_000)).toBe(bytes);
	});
	test('sizes and rates are decimal and round like Intl', () => {
		as('en-GB');
		expect(formatBytes(999)).toBe('999 B');
		expect(formatBytes(999_999)).toBe('1 MB');
		expect(formatBytes(1_610_612_736)).toBe('1.6 GB');
		expect(formatBytes(25_000_000_000_000)).toBe('25 TB');
		expect(formatBytes(-1)).toBe('');
		expect(formatBitRate(999_500)).toBe('1 Mbit/s');
		expect(formatBitRate(850)).toBe('850 bit/s');
		expect(formatByteRate(1_200_000_000)).toBe('1.2 GB/s');
	});
	test('no number is no text', () => {
		expect(formatNumber('')).toBe('');
		expect(formatNumber(NaN)).toBe('');
		expect(formatPercent(null)).toBe('');
	});
});

describe('durations and clocks', () => {
	test.each([
		['en-US', '2 hr 5 min', '2 days', '0 sec', '26 hr 42 min'],
		['en-GB', '2 hrs 5 mins', '2 days', '0 secs', '26 hrs 42 mins'],
		['de-DE', '2 Std. 5 Min.', '2 Tg.', '0 Sek.', '26 Std. 42 Min.'],
		['ja-JP', '2 時間 5 分', '2 日', '0 秒', '26 時間 42 分'],
		['ar-EG', '٢ س ٥ د', 'يومان', '٠ ث', '٢٦ س ٤٢ د']
	])('%s', (locale, twoUnits, days, zero, hours) => {
		setStrings(locale, 'ltr', STRINGS);
		as(locale);
		expect(formatDuration(7500)).toBe(twoUnits);
		// The next unit only when it isn't zero
		expect(formatDuration(172800)).toBe(days);
		expect(formatDuration(0.4)).toBe(zero);
		expect(formatDuration(96120, { largest: 'hour' })).toBe(hours);
	});
	test('running clocks: H:MM:SS, or M:SS under an hour', () => {
		as('en-GB');
		expect(formatClock(3723)).toBe('1:02:03');
		expect(formatClock(247)).toBe('4:07');
		expect(formatClock(0)).toBe('0:00');
		expect(formatClock(360000)).toBe('100:00:00');
		expect(formatClock(-1)).toBe('');
		as('ar-EG');
		expect(formatClock(247)).toBe('٤:٠٧');
	});
});

describe('money', () => {
	test.each([
		['en-US', '€1,234.50', '¥1,235', '-$1,234.50'],
		['en-GB', '€1,234.50', 'JP¥1,235', '-US$1,234.50'],
		['de-DE', `1.234,50${NBSP}€`, `1.235${NBSP}¥`, `-1.234,50${NBSP}$`],
		['ja-JP', '€1,234.50', '￥1,235', '-$1,234.50'],
		['ar-EG', `\u200f١٬٢٣٤٫٥٠${NBSP}€`, `\u200f١٬٢٣٥${NBSP}JP¥`, `\u061c-\u200f١٬٢٣٤٫٥٠${NBSP}US$`]
	])('%s', (locale, eur, jpy, usd) => {
		as(locale);
		expect(formatMoney(123450, 'EUR')).toBe(eur);
		expect(formatMoney(1235, 'JPY')).toBe(jpy);
		expect(formatMoney(-123450, 'USD')).toBe(usd);
	});
	test('amounts typed in the reader’s format', () => {
		as('de-DE');
		expect(parseMoney('1.234,50', 'EUR')).toBe(123450);
		expect(parseMoney('12.50', 'EUR')).toBe(1250);
		expect(parseMoney('1.250', 'EUR')).toBe(125000);
		expect(moneyInput(1250, 'EUR')).toBe('12,50');
		as('en-US');
		expect(parseMoney('1,234.50', 'EUR')).toBe(123450);
		expect(parseMoney('12.5', 'JPY')).toBeNull();
		expect(parseMoney('-3', 'EUR')).toBeNull();
		expect(moneyInput(1250, 'EUR')).toBe('12.50');
	});
});

describe('lists', () => {
	test.each([
		['en-US', 'A, B, and C', 'A, B, or C'],
		['en-GB', 'A, B and C', 'A, B or C'],
		['de-DE', 'A, B und C', 'A, B oder C'],
		['ja-JP', 'A、B、C', 'A、B、またはC'],
		['ar-EG', 'A وB وC', 'A أو B أو C']
	])('%s', (locale, and, or) => {
		as(locale);
		expect(formatList(['A', 'B', 'C'])).toBe(and);
		expect(formatList(['A', 'B', 'C'], { type: 'or' })).toBe(or);
		expect(formatList([])).toBe('');
	});
});

describe('time zones', () => {
	test('one list: none first, UTC and names without a region, then by name', () => {
		const zones = timeZones({ none: 'Automatic', current: 'Mars/Olympus' });
		expect(zones[0]).toEqual({ value: '', label: 'Automatic' });
		expect(zones[1]?.value).toBe('UTC');
		expect(zones.find((z) => z.value === 'America/New_York')?.label).toBe('America/New York');
		// A saved name the browser lacks stays choosable
		expect(zones.some((z) => z.value === 'Mars/Olympus')).toBe(true);
		const regional = zones.filter((z) => z.value.includes('/')).map((z) => z.value);
		expect(regional).toEqual([...regional].sort());
	});
	test('with offsets where a picker shows them', () => {
		const winter = new Date('2026-01-15T12:00:00Z');
		const zones = timeZones({ offsets: true, at: winter });
		expect(zones.find((z) => z.value === 'Europe/Berlin')?.label).toBe('Europe/Berlin (UTC+01:00)');
		expect(zones.find((z) => z.value === 'Asia/Tokyo')?.label).toBe('Asia/Tokyo (UTC+09:00)');
		expect(zoneOffset('UTC', winter)).toBe('UTC');
		expect(zoneOffset('Mars/Olympus')).toBe('');
	});
});

describe('the Formats choices', () => {
	test('named in the console language, sorted, with an example in their own format', () => {
		as('en-US', '24h');
		const choices = formatsChoices(['de-DE', 'en-GB', 'en-US']);
		expect(choices.map((c) => c.label)).toEqual(['American English', 'British English', 'German (Germany)']);
		expect(choices.find((c) => c.value === 'de-DE')?.example).toBe('02.12.2026, 09:03, 1.234,5');
		setStrings('de', 'ltr', STRINGS);
		expect(formatsChoices(['en-GB'])[0]?.label).toBe('Englisch (Vereinigtes Königreich)');
	});
});

describe('formatter reuse (a long list formats thousands of values)', () => {
	test('one Intl formatter per locale and options', () => {
		as('en-GB');
		formatDateTime(AT);
		formatNumber(1, { minimumIntegerDigits: 3 });
		const dates = vi.spyOn(Intl, 'DateTimeFormat');
		const numbers = vi.spyOn(Intl, 'NumberFormat');
		for (let i = 0; i < 50; i++) {
			formatDateTime(AT);
			formatNumber(i, { minimumIntegerDigits: 3 });
		}
		expect(dates).not.toHaveBeenCalled();
		expect(numbers).not.toHaveBeenCalled();
	});
});

describe('days, axes and small units', () => {
	test('a day starts at midnight in the zone it is shown in, also across a clock change', () => {
		setFormatPrefs({ timeZone: 'Europe/Berlin' });
		expect(dayStart('2026-12-02')?.toISOString()).toBe('2026-12-01T23:00:00.000Z');
		// 29 March 2026: Berlin goes from +01:00 to +02:00 at 02:00
		expect(dayStart('2026-03-29', { hour: 1 })?.toISOString()).toBe('2026-03-29T00:00:00.000Z');
		expect(dayStart('2026-03-29', { hour: 3 })?.toISOString()).toBe('2026-03-29T01:00:00.000Z');
		expect(dayStart('2026-12-02', { zone: 'server' })?.toISOString()).toBe('2026-12-01T15:00:00.000Z');
		expect(dayStart('no day')).toBeNull();
		expect(dayKey(dayStart('2026-12-02'))).toBe('2026-12-02');
	});
	test('shifting a day is calendar arithmetic', () => {
		expect(shiftDay('2026-12-31', 1)).toBe('2027-01-01');
		expect(shiftDay('2026-03-01', -1)).toBe('2026-02-28');
		expect(shiftDay('2026-03-29', 1)).toBe('2026-03-30');
	});
	test('axis labels: the time, with the weekday when the chart spans days', () => {
		as('en-GB');
		expect(formatAxisTime(AT)).toBe('09:03');
		expect(formatAxisTime(AT, { acrossDays: true })).toBe('Wed 09:03');
		as('en-US', '12h');
		expect(formatAxisTime(AT)).toBe('9:03 AM');
		as('de-DE');
		expect(formatAxisTime(AT, { acrossDays: true })).toBe('Mi., 09:03');
	});
	test('a full date names the weekday', () => {
		as('en-GB');
		expect(formatDate('2026-12-02', { style: 'full' })).toBe('Wednesday, 2 December 2026');
		as('de-DE');
		expect(formatDate('2026-12-02', { style: 'full' })).toBe('Mittwoch, 2. Dezember 2026');
	});
	test('milliseconds and frame rates', () => {
		as('en-GB');
		expect(formatMilliseconds(41.6)).toBe('42 ms');
		expect(formatFrameRate(29.97)).toBe('30 fps');
		as('de-DE');
		expect(formatMilliseconds(1234)).toBe('1.234 ms');
		expect(formatMilliseconds(null)).toBe('');
	});
	test('text sorts in the console language, numbers inside in order', () => {
		expect(['PC10', 'PC2', 'Ärzte', 'zentrale'].sort((a, b) => compareText(a, b, { numeric: true }))).toEqual(
			['Ärzte', 'PC2', 'PC10', 'zentrale']
		);
		setStrings('sv', 'ltr', STRINGS);
		// Swedish sorts Ä after Z
		expect(['Ärzte', 'zentrale'].sort(collatorFor().compare)).toEqual(['zentrale', 'Ärzte']);
	});
});

describe('day charts and weekdays', () => {
	test('a day on a chart, short and for its tooltip', () => {
		as('en-GB');
		expect(formatAxisDay('2026-12-02')).toBe('2 Dec');
		expect(formatAxisDay('2026-12-02', { long: true })).toBe('Wednesday 2 December');
		as('en-US');
		expect(formatAxisDay('2026-12-02')).toBe('Dec 2');
		as('ja-JP');
		expect(formatAxisDay('2026-12-02')).toBe('12月2日');
		// An instant is the reader's day: 03:00 UTC is still 1 Dec in New York
		as('en-GB');
		expect(formatAxisDay('2026-12-02T03:00:00Z')).toBe('1 Dec');
	});
	test('weekday names, Sunday as 0', () => {
		as('en-GB');
		expect(formatWeekday(1)).toBe('Monday');
		expect(formatWeekday(0, { short: true })).toBe('Sun');
		as('de-DE');
		expect(formatWeekday(3)).toBe('Mittwoch');
	});
});
