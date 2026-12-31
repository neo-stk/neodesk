/**
 * Numbers as typed into a field, and shares in percent.
 */

/**
 * A whole number from min to max as typed into a number field, or null:
 * the save refuses anything else with a message at the field instead of
 * turning it into the default or the limit.
 */
export function wholeInRange(value: unknown, min: number, max: number): number | null {
	if (value === '' || value === null || value === undefined) return null;
	const n = Number(value);
	return Number.isInteger(n) && n >= min && n <= max ? n : null;
}

/** The value of a number field from its input event, null when it is empty */
export function numberFrom(e: Event): number | null {
	const raw = (e.currentTarget as HTMLInputElement).value;
	return raw === '' ? null : Number(raw);
}

/** 0 to 100, or null without both numbers */
export function percent(used: number | null, total: number | null): number | null {
	if (!total || total <= 0 || used === null) return null;
	return Math.max(0, Math.min(100, Math.round((used / total) * 100)));
}
