/**
 * The conditions of a field filter, as the server writes them (key:op:value,
 * console/devicefields filter.go). Unit tested in
 * tests/unit/devicefields-filter.test.ts.
 */

/** Filter operators, in the order the console offers them */
export const OPERATORS = ['eq', 'contains', 'min', 'max', 'empty', 'notempty'] as const;
export type Operator = (typeof OPERATORS)[number];

/** The operators that work on a field type (console/devicefields filter.go) */
export function operatorsFor(type: string): Operator[] {
	switch (type) {
		case 'text':
		case 'longtext':
		case 'link':
			return ['eq', 'contains', 'empty', 'notempty'];
		case 'number':
		case 'date':
			return ['eq', 'min', 'max', 'empty', 'notempty'];
		default:
			return ['eq', 'empty', 'notempty'];
	}
}

/** Whether the operator takes a value */
export function takesValue(op: string): boolean {
	return op !== 'empty' && op !== 'notempty';
}

/** One condition of a field filter, written key:op:value */
export interface Condition {
	key: string;
	op: string;
	value: string;
}

/** Reads key:op:value; the value may hold colons */
export function parseCondition(text: string): Condition {
	const [key = '', op = '', ...rest] = text.split(':');
	return { key: key.trim(), op: op.trim().toLowerCase(), value: rest.join(':') };
}
