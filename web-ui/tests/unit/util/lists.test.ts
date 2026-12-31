import { expect, test } from 'vitest';
import { filterBy, moved, pick, splitCommas, splitList } from '#lib/util/lists.ts';

test('a comma list as its entries', () => {
	expect(splitCommas('a, b ,,c ')).toEqual(['a', 'b', 'c']);
	expect(splitCommas('two words, x')).toEqual(['two words', 'x']);
	expect(splitCommas(null)).toEqual([]);
});

test('entries by line, space, comma or semicolon', () => {
	expect(splitList(' 192.0.2.10\n198.51.100.0/24, 2001:db8::/32  ;10.0.0.1 ')).toEqual([
		'192.0.2.10',
		'198.51.100.0/24',
		'2001:db8::/32',
		'10.0.0.1'
	]);
	expect(splitList('   ')).toEqual([]);
});

test('a value out of a fixed list, else the fallback', () => {
	expect(pick('b', ['a', 'b'], 'a')).toBe('b');
	expect(pick('x', ['a', 'b'], 'a')).toBe('a');
	expect(pick(null, ['a', 'b'], '')).toBe('');
});

test('a search finds the text in any case; without one every row stays', () => {
	const rows = ['Berlin', 'Paris'];
	expect(filterBy(rows, ' PAR ', (r) => r)).toEqual(['Paris']);
	expect(filterBy(rows, '  ', (r) => r)).toEqual(rows);
});

test('moving an item up and down, never past the ends', () => {
	expect(moved([1, 2, 3], 1, -1)).toEqual([2, 1, 3]);
	expect(moved([1, 2, 3], 1, 1)).toEqual([1, 3, 2]);
	expect(moved([1, 2, 3], 0, -1)).toEqual([1, 2, 3]);
	expect(moved([1, 2, 3], 2, 1)).toEqual([1, 2, 3]);
});
