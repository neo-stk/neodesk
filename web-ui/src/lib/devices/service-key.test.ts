import { expect, test } from 'vitest';
import { doubts, pickedAtFirst } from './service-key.ts';

test('one click approves only the keys that nobody has to look at first', () => {
	const key = (device_id: string, more = {}) => ({ device_id, changed: false, replaces: false, ...more });
	const keys = [key('1'), key('2', { changed: true }), key('3', { replaces: true }), key('4')];
	expect([...pickedAtFirst(keys)]).toEqual(['1', '4']);
	expect(doubts(keys[1]!)).toEqual(['service_key.changed']);
	expect(doubts(keys[2]!)).toEqual(['service_key.replaces']);
	expect(doubts(keys[0]!)).toEqual([]);
});
