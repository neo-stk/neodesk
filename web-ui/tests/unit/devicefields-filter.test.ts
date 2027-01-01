// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { operatorsFor, parseCondition, takesValue } from '#lib/devicefields/conditions.ts';
import { conditionText } from '#lib/devices/fields.ts';

describe('field filter conditions', () => {
	it('reads key:op:value with colons in the value', () => {
		expect(parseCondition('site:eq:Hall 2: east')).toEqual({ key: 'site', op: 'eq', value: 'Hall 2: east' });
		expect(parseCondition('customer:NotEmpty')).toEqual({ key: 'customer', op: 'notempty', value: '' });
	});

	it('writes empty and notempty without a value', () => {
		expect(conditionText({ key: 'customer', op: 'notempty', value: 'x' })).toBe('customer:notempty');
		expect(conditionText({ key: 'seats', op: 'min', value: '10' })).toBe('seats:min:10');
		expect(takesValue('empty')).toBe(false);
	});

	it('offers the operators the server takes for each type', () => {
		expect(operatorsFor('text')).toContain('contains');
		expect(operatorsFor('number')).not.toContain('contains');
		expect(operatorsFor('date')).toEqual(['eq', 'min', 'max', 'empty', 'notempty']);
		expect(operatorsFor('choice')).toEqual(['eq', 'empty', 'notempty']);
		expect(operatorsFor('yesno')).not.toContain('min');
	});
});
