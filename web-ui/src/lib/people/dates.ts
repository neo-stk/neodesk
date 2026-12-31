/**
 * Calendar days in the reader's time zone (account, else browser): the
 * range fields of the activity and reports pages, and counts per day for
 * their charts. Day keys come from the format module (dayKey).
 */

import { dayKey, dayStart, parseDate, shiftDay } from '#lib/i18n/format.ts';

/** The last `n` days up to today, each at noon in the reader's zone */
export function lastDays(n: number, now: Date = new Date()): Date[] {
	const today = dayKey(now);
	const out: Date[] = [];
	for (let i = n - 1; i >= 0; i--) {
		const noon = dayStart(shiftDay(today, -i), { hour: 12 });
		if (noon) out.push(noon);
	}
	return out;
}

/** How many of `times` fall on each of `days` */
export function countPerDay(
	times: readonly (Date | number | string | null | undefined)[],
	days: readonly Date[]
): number[] {
	const keys = days.map((d) => dayKey(d));
	const counts = keys.map(() => 0);
	for (const t of times) {
		const d = parseDate(t);
		if (!d) continue;
		const i = keys.indexOf(dayKey(d));
		if (i >= 0) counts[i] = (counts[i] ?? 0) + 1;
	}
	return counts;
}

/**
 * The chart covers the last `days` days only when the loaded events reach
 * back to the first of them (the server keeps events since it started).
 */
export function coversDays(oldest: Date, days: readonly Date[]): boolean {
	const first = days[0] ? dayStart(dayKey(days[0])) : null;
	return !!first && oldest.getTime() <= first.getTime();
}

/** Whether two times are on the same calendar day in the reader's zone; never without a time */
export function sameDay(a: unknown, b: unknown): boolean {
	const day = dayKey(a);
	return day !== '' && day === dayKey(b);
}
