/**
 * Device fields in the device list, without a DOM: which fields an account
 * can show, filter and sort by, field conditions (key:op:value, as the
 * server writes them), whether a device meets them, the value a field
 * column sorts by, the text the search finds, and the list's field state
 * in the address (?fc=, ?f=, ?sortBy=field.<key>&sortOrder=).
 *
 * The rules are the server's (console/devicefields, filter.go and
 * list.go): a condition that the server refuses is null here, and a device
 * meets a condition here exactly when GET /api/devices?f= keeps it. The
 * list's devices carry their values in `fields` (defaults applied; an
 * organization's field without a value is null on that organization's
 * devices and missing on others). Unit tested in
 * tests/unit/devices-fields.test.ts.
 */

import type { FieldDef } from '#lib/api/deviceFields.ts';
import { formatValue, parseDay, type Value, type ValueWords } from '#lib/devicefields/model.ts';
import type { SortState, SortValue } from '#lib/ui/table.ts';

export type FieldOp = 'eq' | 'contains' | 'min' | 'max' | 'empty' | 'notempty';
export const FIELD_OPS: readonly FieldOp[] = ['eq', 'contains', 'min', 'max', 'empty', 'notempty'];

/** One condition on a field: key:op:value (key:op for empty and notempty) */
export interface FieldCondition {
	key: string;
	op: FieldOp;
	value: string;
}

/** What a device of the list brings: its id and its values by key */
export interface FieldDevice {
	id: string;
	fields?: Record<string, unknown> | null;
}

/** The most conditions one filter has (devicefields.MaxConditions) */
export const MAX_CONDITIONS = 20;

/** Column ids of field columns, and sortBy of a field sort: field.<key> */
export const FIELD_PREFIX = 'field.';

export const fieldColumnId = (key: string) => FIELD_PREFIX + key;
export function fieldKeyOf(columnId: string | null | undefined): string | null {
	return columnId?.startsWith(FIELD_PREFIX) ? columnId.slice(FIELD_PREFIX.length) : null;
}

/** The fields whose values the account gets: a restricted field only with device.fields_restricted */
export function seenFields(fields: readonly FieldDef[], seesRestricted: boolean): FieldDef[] {
	return fields.filter((f) => !f.restricted || seesRestricted);
}

/** A remote target (RDP, VNC) has no fields and meets no field condition */
export const fieldless = (id: string) => id.startsWith('rt_');

const isText = (f: FieldDef) => f.type === 'text' || f.type === 'longtext' || f.type === 'link';

/** The operators a field type takes, in the order the filter offers them */
export function opsFor(f: FieldDef): FieldOp[] {
	if (isText(f)) return ['contains', 'eq', 'empty', 'notempty'];
	if (f.type === 'number' || f.type === 'date') return ['min', 'max', 'eq', 'empty', 'notempty'];
	return ['eq', 'empty', 'notempty'];
}

/* ── Conditions in text ── */

/** key:op:value as the server reads it (the value may hold colons); null for no condition */
export function parseCondition(text: string): FieldCondition | null {
	const item = text.trim();
	if (!item) return null;
	const first = item.indexOf(':');
	if (first < 0) return null;
	const second = item.indexOf(':', first + 1);
	const key = item.slice(0, first).trim();
	const op = (second < 0 ? item.slice(first + 1) : item.slice(first + 1, second)).trim().toLowerCase();
	const value = second < 0 ? '' : item.slice(second + 1);
	if (!key || !FIELD_OPS.includes(op as FieldOp)) return null;
	return { key, op: op as FieldOp, value };
}

export function conditionText(c: { key: string; op: string; value: string }): string {
	return c.op === 'empty' || c.op === 'notempty' ? `${c.key}:${c.op}` : `${c.key}:${c.op}:${c.value}`;
}

/* ── Values the server reads ── */

/** A number as Go's strconv.ParseFloat reads a decimal one; null for none */
export function parseNumber(text: string): number | null {
	const s = text.trim();
	if (!/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(s)) return null;
	const n = Number(s);
	return Number.isFinite(n) ? n : null;
}

/** yes or no as the server reads it; null for neither */
export function parseYesNo(text: string): boolean | null {
	const s = text.trim().toLowerCase();
	if (s === 'true' || s === 'yes' || s === '1' || s === 'y') return true;
	if (s === 'false' || s === 'no' || s === '0' || s === 'n') return false;
	return null;
}

/* ── Checking and meeting conditions ── */

/** A condition checked against its field: the field, and its value as a number or a choice label */
export interface CheckedCondition {
	cond: FieldCondition;
	field: FieldDef;
	/** min, max and eq on numbers and dates; eq on yes/no (1 or 0) */
	num: number;
	/** eq on a choice: the label of the choice, as the list has it */
	choice: string;
	/** contains and eq on text: the value trimmed, in lower case */
	text: string;
}

/**
 * The condition checked against the fields the account sees, as the
 * server checks it: null for a key it doesn't see, an operator the type
 * doesn't take, or a value that doesn't fit (the server answers 400).
 */
export function checkCondition(c: FieldCondition, fields: readonly FieldDef[]): CheckedCondition | null {
	const field = fields.find((f) => f.key === c.key);
	if (!field || !opsFor(field).includes(c.op)) return null;
	const out: CheckedCondition = { cond: c, field, num: 0, choice: '', text: c.value.trim().toLowerCase() };
	if (c.op === 'empty' || c.op === 'notempty' || isText(field)) return out;
	if (field.type === 'number') {
		const n = parseNumber(c.value);
		return n === null ? null : { ...out, num: n };
	}
	if (field.type === 'date') {
		const day = parseDay(c.value);
		return day === null ? null : { ...out, num: day };
	}
	if (field.type === 'yesno') {
		const b = parseYesNo(c.value);
		return b === null ? null : { ...out, num: b ? 1 : 0 };
	}
	const want = c.value.trim().toLowerCase();
	const choice = field.choices.find((x) => x.label.trim().toLowerCase() === want);
	return choice ? { ...out, choice: choice.label } : null;
}

function hasValue(v: unknown): boolean {
	if (v === null || v === undefined) return false;
	if (Array.isArray(v)) return v.length > 0;
	return !(typeof v === 'string' && v.trim() === '');
}

/** Whether the device meets the checked condition */
export function meets(d: FieldDevice, c: CheckedCondition): boolean {
	if (fieldless(d.id)) return false;
	const { field, cond } = c;
	const values = d.fields ?? {};
	// An organization's field meets nothing on another organization's device, not even empty
	if (field.org_id && !(field.key in values)) return false;
	const v = values[field.key];
	if (cond.op === 'empty') return !hasValue(v);
	if (cond.op === 'notempty') return hasValue(v);
	if (!hasValue(v)) return false;
	if (isText(field)) {
		const s = String(v).toLowerCase();
		return cond.op === 'contains' ? s.includes(c.text) : s === c.text;
	}
	if (field.type === 'choice') {
		const labels = Array.isArray(v) ? v.map(String) : [String(v)];
		return labels.includes(c.choice);
	}
	const n = numberOf(field, v);
	if (n === null) return false;
	if (cond.op === 'min') return n >= c.num;
	if (cond.op === 'max') return n <= c.num;
	return n === c.num;
}

/** A number, date or yes/no value as the number the server compares */
function numberOf(field: FieldDef, v: unknown): number | null {
	if (field.type === 'number') return typeof v === 'number' && Number.isFinite(v) ? v : null;
	if (field.type === 'date') return typeof v === 'string' ? parseDay(v) : null;
	if (field.type === 'yesno') return typeof v === 'boolean' ? (v ? 1 : 0) : null;
	return null;
}

/**
 * The devices that meet every condition, in their order. Conditions are
 * checked first; with one that doesn't check (null from checkCondition)
 * no device is kept, as the server keeps none (it refuses the filter).
 */
export function filterByFields<D extends FieldDevice>(
	devices: readonly D[],
	conds: readonly FieldCondition[],
	fields: readonly FieldDef[]
): D[] {
	if (!conds.length) return devices as D[];
	const checked: CheckedCondition[] = [];
	for (const c of conds) {
		const ok = checkCondition(c, fields);
		if (!ok) return [];
		checked.push(ok);
	}
	return devices.filter((d) => checked.every((c) => meets(d, c)));
}

/* ── Sorting and showing ── */

/**
 * What a field column sorts by, as the server sorts sortBy=field.<key>:
 * numbers; dates as days; yes 1, no 0; a choice by its place in the
 * field's list (the first of several); text as text. null (last in both
 * directions) for no value.
 */
export function fieldSortValue(field: FieldDef, v: unknown): SortValue {
	if (!hasValue(v)) return null;
	if (field.type === 'choice') {
		const first = String(Array.isArray(v) ? v[0] : v);
		const i = field.choices.findIndex((c) => c.label === first);
		return i < 0 ? null : i;
	}
	if (field.type === 'number' || field.type === 'date' || field.type === 'yesno') return numberOf(field, v);
	return String(v);
}

/** A value as a cell shows it: yes/no in words, several choices joined by "; " */
export function fieldValueText(field: FieldDef, v: unknown, words: ValueWords): string {
	if (!hasValue(v)) return '';
	if (field.type === 'yesno') return v === true ? words.yes : words.no;
	// Numbers and dates as the device panel writes them
	return formatValue(field, v as Value, words);
}

/** The text of a device's text, long text and link values, in lower case, for the search */
export function fieldSearchText(d: FieldDevice, fields: readonly FieldDef[]): string {
	const values = d.fields;
	if (!values) return '';
	const parts: string[] = [];
	for (const f of fields) {
		if (!isText(f)) continue;
		const v = values[f.key];
		if (typeof v === 'string' && v) parts.push(v);
	}
	return parts.join(' ').toLowerCase();
}

/* ── The address ── */

export const COLUMNS_PARAM = 'fc';
export const FILTER_PARAM = 'f';
export const SORT_PARAM = 'sortBy';
export const ORDER_PARAM = 'sortOrder';

export interface FieldUrlState {
	/** Keys of the field columns shown, in order */
	columns: string[];
	conditions: FieldCondition[];
	/** A sort by a field column (column field.<key>), else null */
	sort: SortState | null;
}

/** The field state of an address: ?fc=a,b&f=key:op:value&sortBy=field.key&sortOrder=desc */
export function readFieldUrl(params: Pick<URLSearchParams, 'get' | 'getAll'>): FieldUrlState {
	const columns: string[] = [];
	for (const part of (params.get(COLUMNS_PARAM) ?? '').split(',')) {
		const key = part.trim();
		if (key && !columns.includes(key)) columns.push(key);
	}
	const conditions: FieldCondition[] = [];
	for (const item of params.getAll(FILTER_PARAM)) {
		const c = parseCondition(item);
		if (!c || conditions.length >= MAX_CONDITIONS) continue;
		if (!conditions.some((other) => conditionText(other) === conditionText(c))) conditions.push(c);
	}
	const key = fieldKeyOf(params.get(SORT_PARAM));
	const sort: SortState | null = key
		? { column: fieldColumnId(key), dir: params.get(ORDER_PARAM)?.toLowerCase() === 'desc' ? 'desc' : 'asc' }
		: null;
	return { columns, conditions, sort };
}

/**
 * The address with the field state written in: every other parameter
 * kept, the field ones replaced (left out when empty). A sort by a column
 * that is not a field's takes ?sortBy= out.
 */
export function writeFieldUrl(url: { readonly href: string }, state: FieldUrlState): URL {
	const next = new URL(url.href);
	next.searchParams.delete(COLUMNS_PARAM);
	next.searchParams.delete(FILTER_PARAM);
	if (state.columns.length) next.searchParams.set(COLUMNS_PARAM, state.columns.join(','));
	for (const c of state.conditions) next.searchParams.append(FILTER_PARAM, conditionText(c));
	const key = fieldKeyOf(state.sort?.column);
	if (key && state.sort) {
		next.searchParams.set(SORT_PARAM, fieldColumnId(key));
		next.searchParams.set(ORDER_PARAM, state.sort.dir);
	} else if (fieldKeyOf(next.searchParams.get(SORT_PARAM))) {
		next.searchParams.delete(SORT_PARAM);
		next.searchParams.delete(ORDER_PARAM);
	}
	return next;
}

/**
 * The state kept to the fields the account sees, once they are known:
 * columns and a sort of fields it doesn't see go, and so do conditions
 * that don't check (the list would otherwise stay empty without a word).
 */
export function knownFieldState(state: FieldUrlState, fields: readonly FieldDef[]): FieldUrlState {
	const keys = new Set(fields.map((f) => f.key));
	const sortKey = fieldKeyOf(state.sort?.column);
	return {
		columns: state.columns.filter((k) => keys.has(k)),
		conditions: state.conditions.filter((c) => checkCondition(c, fields) !== null),
		sort: sortKey && !keys.has(sortKey) ? null : state.sort
	};
}
