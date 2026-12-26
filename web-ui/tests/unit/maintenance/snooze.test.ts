// @vitest-environment node
import { afterEach, describe, expect, test } from 'vitest';
import { snoozeUntil } from '../../../src/lib/maintenance/snooze.ts';
import { localInputValue } from '../../../src/lib/maintenance/rule-snooze.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';

describe('pause a rule until a time', () => {
	const now = new Date(2026, 10, 30, 22, 15, 0);
	test('one hour, four hours and tomorrow 08:00', () => {
		expect(snoozeUntil('1h', now)).toBe(now.getTime() + 3600_000);
		expect(snoozeUntil('4h', now)).toBe(now.getTime() + 4 * 3600_000);
		expect(new Date(snoozeUntil('tomorrow', now)!)).toEqual(new Date(2026, 11, 1, 8, 0, 0));
	});
	test('a date picked has to be in the future', () => {
		expect(snoozeUntil('custom', now, '2026-12-24T09:00')).toBe(new Date(2026, 11, 24, 9, 0).getTime());
		expect(snoozeUntil('custom', now, '2026-11-01T09:00')).toBeNull();
		expect(snoozeUntil('custom', now, '')).toBeNull();
	});
});

describe("ends in the reader's zone, not the browser's", () => {
	afterEach(() => setFormatPrefs({ timeZone: '' }));
	// 22:15 on 30 November in Tokyo, whatever zone the browser is in
	const now = new Date('2026-11-30T13:15:00Z');
	test("tomorrow 08:00 is 08:00 on the reader's clock", () => {
		setFormatPrefs({ timeZone: 'Asia/Tokyo' });
		expect(new Date(snoozeUntil('tomorrow', now)!).toISOString()).toBe('2026-11-30T23:00:00.000Z');
	});
	test("a date picked is read, and the earliest offered, on the reader's clock", () => {
		setFormatPrefs({ timeZone: 'Asia/Tokyo' });
		expect(new Date(snoozeUntil('custom', now, '2026-12-24T09:00')!).toISOString()).toBe(
			'2026-12-24T00:00:00.000Z'
		);
		expect(localInputValue(now.getTime())).toBe('2026-11-30T22:15');
	});
});
