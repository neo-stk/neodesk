/**
 * Device fields (console/routes/devicefields): the fields the account
 * sees, for pages that pick fields, like the field filter of a device
 * group. Restricted fields and other organizations' fields are not in the
 * list for an account that may not see them.
 */

import * as v from 'valibot';
import { api, wrapped, Text } from './client.ts';
import { List } from './lists.ts';

export const DeviceFieldChoice = v.looseObject({ id: v.number(), label: Text });

export const DeviceField = v.looseObject({
	id: v.number(),
	key: v.string(),
	label: Text,
	type: Text,
	org_id: Text,
	restricted: v.optional(v.boolean(), false),
	multiple: v.optional(v.boolean(), false),
	choices: List(DeviceFieldChoice)
});
export type DeviceField = v.InferOutput<typeof DeviceField>;

const FieldList = v.looseObject({
	fields: List(DeviceField)
});

/** Needs device.view */
export async function listDeviceFields(signal?: AbortSignal): Promise<DeviceField[]> {
	const out = await api(wrapped(FieldList), '/api/device-fields', { signal });
	return out.fields;
}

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

/** A condition as the server reads it */
export function conditionText(c: Condition): string {
	return takesValue(c.op) ? `${c.key}:${c.op}:${c.value}` : `${c.key}:${c.op}`;
}
