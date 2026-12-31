/**
 * Lists the console's pages share: texts split into lists, a value out of
 * a fixed list, the rows a search leaves, and a row moved up or down.
 */

/** A comma list as its entries, trimmed, without empty ones */
export function splitCommas(text: unknown): string[] {
	return String(text ?? '')
		.split(',')
		.map((s) => s.trim())
		.filter(Boolean);
}

/** The entries of a text separated by spaces, line breaks, commas or semicolons */
export function splitList(text: unknown): string[] {
	return String(text ?? '')
		.split(/[\s,;]+/)
		.filter(Boolean);
}

/** The value when it is one of the list, else the fallback */
export function pick<T extends string, F extends string = T>(
	value: unknown,
	allowed: readonly T[],
	fallback: F
): T | F {
	return allowed.includes(value as T) ? (value as T) : fallback;
}

/** The rows whose text holds the search text, in any case; all of them without one */
export function filterBy<T>(list: readonly T[], query: string, text: (row: T) => string): T[] {
	const q = query.trim().toLowerCase();
	return list.filter((row) => text(row).toLowerCase().includes(q));
}

/** The list with the item at index moved by delta places (-1 up, 1 down); as it is at an end */
export function moved<T>(list: readonly T[], index: number, delta: number): T[] {
	const to = index + delta;
	const out = [...list];
	if (index < 0 || index >= list.length || to < 0 || to >= list.length) return out;
	out.splice(to, 0, ...out.splice(index, 1));
	return out;
}
