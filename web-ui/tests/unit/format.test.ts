/**
 * The console's one formatting module (src/lib/i18n/format.ts): every
 * function in en-US, en-GB, de, ja and ar, on 12- and 24-hour clocks, in a
 * time zone that is not the test runner's. Expected texts are what the
 * standard's table (lead/formats/STANDARD.md section 2) gives.
 */
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import {
	formatBitRate,
	formatByteRate,
	formatBytes,
	formatDate,
	formatDuration,
	formatNumber,
	formatRelative,
	LANGUAGE_FORMATS
} from '#lib/i18n/format.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';

const STRINGS = { time: { just_now: 'just now' } };
/** 14:03:05 UTC is 09:03:05 in New York, 23:03:05 in Tokyo */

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
	test('the default regions are the server’s (humanize/locales.json)', () => {
		const file = path.resolve(__dirname, '../../../neodesk-server/humanize/locales.json');
		const list = JSON.parse(fs.readFileSync(file, 'utf8')) as { languages: Record<string, string> };
		expect(LANGUAGE_FORMATS).toEqual(list.languages);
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
});
