/**
 * Device fields without a DOM: the field editor's draft and its checks
 * (the server's rules, console/devicefields/types.go, so most mistakes show
 * before saving), the body a save sends, a value as a form holds it and as
 * the API takes it, and a value as text for the read-only views. Words are
 * in words.ts; the checks return problem codes.
 */

import { formatDate, formatNumber } from '#lib/i18n/format.ts';
import { fieldChoiceLabel, fieldLabel } from './words.ts';

export type FieldType = 'text' | 'longtext' | 'number' | 'date' | 'yesno' | 'link' | 'choice';

export const FIELD_TYPES: readonly FieldType[] = [
	'text',
	'longtext',
	'number',
	'date',
	'yesno',
	'link',
	'choice'
];

/** The separator of several choices in text; a choice label can't contain it */
export const CHOICE_SEPARATOR = ';';

export interface Limits {
	fields: number;
	key: number;
	label: number;
	help: number;
	text: number;
	value: number;
	choices: number;
}

export type Value = string | number | boolean | string[] | null;

/** What a field definition needs here */
export interface FieldLike {
	key: string;
	label: string;
	type: FieldType;
	multiple: boolean;
	choices: { id: number; label: string }[];
}

/**
 * A value as an input holds it: text for text, long text, link, number and
 * date (2026-12-31); 'yes', 'no' or '' for yes/no; the label for one
 * choice; the labels for several.
 */
export type ValueInput = string | string[];

/** Characters of a string as the server counts them (code points) */
export const chars = (s: string): number => [...s].length;

/* ── Values ── */

/** A stored value (JSON) as an input holds it */
export function inputOf(f: Pick<FieldLike, 'type' | 'multiple'>, value: Value): ValueInput {
	if (f.type === 'choice' && f.multiple) {
		if (Array.isArray(value)) return [...value];
		return typeof value === 'string' && value ? [value] : [];
	}
	if (value === null || value === undefined) return '';
	if (typeof value === 'boolean') return value ? 'yes' : 'no';
	if (Array.isArray(value)) return value[0] ?? '';
	// Written with the decimal mark normalNumber reads, so 1.234 does not come back as 1234
	if (typeof value === 'number') return String(value).replace('.', numberMarks().decimal);
	return String(value);
}

export function isEmptyInput(input: ValueInput): boolean {
	return Array.isArray(input) ? input.length === 0 : input.trim() === '';
}

/** An input as the API takes it; an empty input is null (clears the value) */
export function valueOf(f: Pick<FieldLike, 'type' | 'multiple'>, input: ValueInput): Value {
	if (isEmptyInput(input)) return null;
	if (Array.isArray(input)) return f.type === 'choice' && f.multiple ? [...input] : (input[0] ?? null);
	const s = input.trim();
	switch (f.type) {
		case 'number':
			return Number(normalNumber(s));
		case 'yesno':
			return s === 'yes';
		case 'choice':
			return f.multiple ? [s] : s;
		case 'longtext':
			return input.replace(/\r\n?/g, '\n').trim();
		default:
			return s;
	}
}

/** The marks of the reader's Formats: 1,234,567.5 (en) has a comma between thousands and a decimal point */
function numberMarks(): { thousands: string; decimal: ',' | '.' } {
	const marks = formatNumber(1234567.5).replace(/\p{Nd}/gu, '');
	return { thousands: marks.charAt(0), decimal: marks.endsWith(',') ? ',' : '.' };
}

/**
 * A number as people type it, as the server takes it: 1,5 and 1 000 are 1.5
 * and 1000, and 1,000 is 1000 where the reader's Formats write it so. ''
 * for 1,000 where the comma is neither the thousands nor the decimal mark.
 */
function normalNumber(s: string): string {
	const t = s.replace(/[\s\u00a0\u202f]/g, '');
	const { thousands, decimal } = numberMarks();
	// Groups of two before the last three digits: 12,34,567 in India
	const grouped = new RegExp(
		`^[+-]?[1-9]\\d{0,2}(?:[${thousands}]\\d{2,3})*[${thousands}]\\d{3}(?:[${decimal}]\\d*)?$`
	);
	if (grouped.test(t)) return t.replaceAll(thousands, '').replace(decimal, '.');
	const other = decimal === ',' ? '.' : ',';
	if (t.includes(other) && /^[+-]?[1-9]\d{0,2}[.,]\d{3}$/.test(t)) return '';
	return t.replace(',', '.');
}

const DATE = /^(\d{4})-(\d{2})-(\d{2})$/;

/** Whether text is a real day written 2026-12-31 */
export function isDate(s: string): boolean {
	const m = DATE.exec(s.trim());
	if (!m) return false;
	const [y, mo, d] = [Number(m[1]), Number(m[2]), Number(m[3])];
	const day = new Date(Date.UTC(y, mo - 1, d));
	return day.getUTCFullYear() === y && day.getUTCMonth() === mo - 1 && day.getUTCDate() === d;
}

/** Whether text is a link the server takes: http:// or https:// with a host */
export function isLink(s: string): boolean {
	try {
		const u = new URL(s.trim());
		return (u.protocol === 'http:' || u.protocol === 'https:') && !!u.hostname;
	} catch {
		return false;
	}
}

export type ValueProblem =
	'' | 'required' | 'too_long' | 'not_number' | 'not_date' | 'not_link' | 'not_choice';

/** What is wrong with an input for the field ('' when it fits); required only when asked */
export function valueProblem(
	f: Pick<FieldLike, 'type' | 'multiple' | 'choices'>,
	input: ValueInput,
	limits: Pick<Limits, 'text' | 'value'>,
	required = false
): ValueProblem {
	if (isEmptyInput(input)) return required ? 'required' : '';
	if (Array.isArray(input) || f.type === 'choice') {
		const list = Array.isArray(input) ? input : [input];
		const known = new Set(f.choices.map((c) => c.label.toLowerCase()));
		return list.every((l) => known.has(l.trim().toLowerCase())) ? '' : 'not_choice';
	}
	const s = input.trim();
	switch (f.type) {
		case 'text':
			return chars(s) > limits.text ? 'too_long' : '';
		case 'longtext':
			return chars(s) > limits.value ? 'too_long' : '';
		case 'link':
			if (chars(s) > limits.value) return 'too_long';
			return isLink(s) ? '' : 'not_link';
		case 'number': {
			const n = Number(normalNumber(s));
			return normalNumber(s) !== '' && Number.isFinite(n) ? '' : 'not_number';
		}
		case 'date':
			return isDate(s) ? '' : 'not_date';
		case 'yesno':
			return s === 'yes' || s === 'no' ? '' : 'not_choice';
	}
	return '';
}

export interface ValueWords {
	yes: string;
	no: string;
}

/** A value as text for reading: numbers and dates in the reader's Formats, several choices joined */
export function formatValue(f: Pick<FieldLike, 'type'>, value: Value, words: ValueWords): string {
	if (value === null || value === undefined || value === '') return '';
	if (Array.isArray(value)) return value.join(', ');
	if (typeof value === 'boolean') return value ? words.yes : words.no;
	if (f.type === 'number' && typeof value === 'number')
		return formatNumber(value, { maximumFractionDigits: 20 });
	if (f.type === 'date' && typeof value === 'string' && isDate(value))
		return formatDate(value, { empty: value });
	return String(value);
}

export interface ShownValue {
	key: string;
	label: string;
	text: string;
	/** A link field's address, to open in a new tab */
	href: string;
	restricted: boolean;
}

/**
 * The values of a device to read, in the order of the fields; empty ones are
 * left out. A kept Wazuh field is named in the reader's language (words.ts).
 */
export function shownValues(
	fields: readonly (FieldLike & { restricted?: boolean })[],
	values: Readonly<Record<string, Value>> | undefined,
	words: ValueWords
): ShownValue[] {
	if (!values) return [];
	const out: ShownValue[] = [];
	for (const f of fields) {
		const text = fieldChoiceLabel(f, formatValue(f, values[f.key] ?? null, words));
		if (!text) continue;
		const href = f.type === 'link' && typeof values[f.key] === 'string' && isLink(String(values[f.key]));
		out.push({
			key: f.key,
			label: fieldLabel(f),
			text,
			href: href ? String(values[f.key]) : '',
			restricted: !!f.restricted
		});
	}
	return out;
}

/* ── The field editor ── */

/** A value of a choice list in the editor; k is its row's own key, id 0 for a new value */
export interface ChoiceDraft {
	k: string;
	id: number;
	label: string;
}

export interface FieldDraft {
	orgId: string;
	key: string;
	/** The key was typed; until then it follows the label (new fields only) */
	keyTouched: boolean;
	label: string;
	type: FieldType;
	help: string;
	/** The default value for every type but choice */
	defaultText: string;
	/** The default value of a choice field: the k of its choices */
	defaultChoices: string[];
	required: boolean;
	restricted: boolean;
	personal: boolean;
	multiple: boolean;
	choices: ChoiceDraft[];
}

export interface FieldDefLike extends FieldLike {
	org_id: string;
	help: string;
	default: Value;
	required: boolean;
	restricted: boolean;
	personal: boolean;
}

let nextChoiceKey = 0;
/** A key for a new choice row */
export const newChoiceKey = (): string => `n${++nextChoiceKey}`;

/** The draft of a field to change, or of a new one in the scope orgId ('' for the server) */
export function draftOf(f: FieldDefLike | null, orgId = ''): FieldDraft {
	if (!f) {
		return {
			orgId,
			key: '',
			keyTouched: false,
			label: '',
			type: 'text',
			help: '',
			defaultText: '',
			defaultChoices: [],
			required: false,
			restricted: false,
			personal: false,
			multiple: false,
			choices: []
		};
	}
	const choices = f.choices.map((c) => ({ k: `c${c.id}`, id: c.id, label: c.label }));
	const defaults =
		f.type === 'choice' ? (inputOf({ type: 'choice', multiple: true }, f.default) as string[]) : [];
	const byLabel = new Map(choices.map((c) => [c.label.toLowerCase(), c.k]));
	return {
		orgId: f.org_id,
		key: f.key,
		keyTouched: true,
		label: f.label,
		type: f.type,
		help: f.help,
		defaultText: f.type === 'choice' ? '' : (inputOf(f, f.default) as string),
		defaultChoices: defaults.map((l) => byLabel.get(l.toLowerCase()) ?? '').filter(Boolean),
		required: f.required,
		restricted: f.restricted,
		personal: f.personal,
		multiple: f.multiple,
		choices
	};
}

/**
 * A tag or label as a key: lowercase ASCII letters and digits, German
 * umlauts written out, anything else an underscore, starting with a
 * letter, at most max long (the server proposes keys of tags the same way)
 */
export function keyFromLabel(label: string, max = 40): string {
	let key = '';
	for (const ch of label.toLowerCase()) {
		if (/[a-z0-9]/.test(ch)) key += ch;
		else if (ch === 'ä') key += 'ae';
		else if (ch === 'ö') key += 'oe';
		else if (ch === 'ü') key += 'ue';
		else if (ch === 'ß') key += 'ss';
		else key += '_';
	}
	key = key.replace(/_+/g, '_').replace(/^_+|_+$/g, '');
	if (!key) return '';
	if (!/^[a-z]/.test(key)) key = `f_${key}`;
	return key.length > max ? key.slice(0, max).replace(/_+$/, '') : key;
}

const KEY = /^[a-z][a-z0-9_]*$/;

export type DraftProblem =
	| 'key_required'
	| 'key_invalid'
	| 'key_too_long'
	| 'key_taken'
	| 'label_required'
	| 'label_too_long'
	| 'help_too_long'
	| 'choices_required'
	| 'too_many_choices'
	| 'choice_empty'
	| 'choice_too_long'
	| 'choice_separator'
	| 'choice_duplicate'
	| ValueProblem;

export interface DraftProblems {
	key?: DraftProblem;
	label?: DraftProblem;
	help?: DraftProblem;
	choices?: DraftProblem;
	/** The row of the choice list a choice problem is in */
	choiceIndex?: number;
	default?: DraftProblem;
}

/** The choices of a draft as a field has them, for checking values against the list being edited */
export function draftChoices(d: FieldDraft): { id: number; label: string }[] {
	return d.choices.map((c, i) => ({ id: c.id || -(i + 1), label: c.label.trim() }));
}

/** The default value of a draft as an input holds it */
export function draftDefault(d: FieldDraft): ValueInput {
	if (d.type !== 'choice') return d.defaultText;
	const labels = d.defaultChoices
		.map((k) => d.choices.find((c) => c.k === k)?.label.trim() ?? '')
		.filter(Boolean);
	return d.multiple ? labels : (labels[0] ?? '');
}

/**
 * What is wrong with a draft, by field. takenKeys are the keys of the other
 * fields that would meet this one on a device (checked for new fields;
 * the key of a field that exists never changes).
 */
export function draftProblems(
	d: FieldDraft,
	limits: Limits,
	takenKeys: ReadonlySet<string> = new Set(),
	creating = true
): DraftProblems | null {
	const out: DraftProblems = {};
	if (creating) {
		const key = d.key.trim();
		if (!key) out.key = 'key_required';
		else if (key.length > limits.key) out.key = 'key_too_long';
		else if (!KEY.test(key)) out.key = 'key_invalid';
		else if (takenKeys.has(key)) out.key = 'key_taken';
	}
	const label = d.label.trim();
	if (!label) out.label = 'label_required';
	else if (chars(label) > limits.label) out.label = 'label_too_long';
	if (chars(d.help.trim()) > limits.help) out.help = 'help_too_long';
	if (d.type === 'choice') {
		const p = choiceProblem(d.choices, limits);
		if (p) {
			out.choices = p.problem;
			if (p.index >= 0) out.choiceIndex = p.index;
		}
	}
	if (!out.choices) {
		const dp = valueProblem(
			{ type: d.type, multiple: d.multiple, choices: draftChoices(d) },
			draftDefault(d),
			limits
		);
		if (dp) out.default = dp;
	}
	return Object.keys(out).length ? out : null;
}

/** The first problem of a choice list, with the row it is in (-1 for the whole list) */
export function choiceProblem(
	choices: readonly ChoiceDraft[],
	limits: Pick<Limits, 'label' | 'choices'>
): { problem: DraftProblem; index: number } | null {
	if (!choices.length) return { problem: 'choices_required', index: -1 };
	if (choices.length > limits.choices) return { problem: 'too_many_choices', index: -1 };
	const seen = new Set<string>();
	for (const [i, c] of choices.entries()) {
		const label = c.label.trim();
		if (!label) return { problem: 'choice_empty', index: i };
		if (chars(label) > limits.label) return { problem: 'choice_too_long', index: i };
		if (label.includes(CHOICE_SEPARATOR)) return { problem: 'choice_separator', index: i };
		const low = label.toLowerCase();
		if (seen.has(low)) return { problem: 'choice_duplicate', index: i };
		seen.add(low);
	}
	return null;
}

export interface FieldBody {
	org_id?: string;
	key?: string;
	label?: string;
	type?: FieldType;
	help?: string;
	default?: Value;
	required?: boolean;
	restricted?: boolean;
	personal?: boolean;
	multiple?: boolean;
	choices?: { id?: number; label: string }[];
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/**
 * The body that saves a draft: everything for a new field; for a field
 * that exists only what changed. The default is compared in its JSON form,
 * so a renamed default choice or a new type (text 42 to number 42) sends
 * it again under its new name or type.
 */
export function draftBody(d: FieldDraft, before: FieldDefLike | null): FieldBody {
	const choices =
		d.type === 'choice'
			? d.choices.map((c) => (c.id ? { id: c.id, label: c.label.trim() } : { label: c.label.trim() }))
			: [];
	const multiple = d.type === 'choice' && d.multiple;
	const def = valueOf({ type: d.type, multiple }, draftDefault(d));
	const body: FieldBody = {
		label: d.label.trim(),
		type: d.type,
		help: d.help.trim(),
		required: d.required,
		restricted: d.restricted,
		personal: d.personal,
		multiple,
		default: def
	};
	if (d.type === 'choice') body.choices = choices;
	if (!before) {
		body.key = d.key.trim();
		if (d.orgId) body.org_id = d.orgId;
		return body;
	}
	const out: FieldBody = {};
	if (body.label !== before.label) out.label = body.label;
	if (body.type !== before.type) out.type = body.type;
	if (body.help !== before.help) out.help = body.help;
	if (body.required !== before.required) out.required = body.required;
	if (body.restricted !== before.restricted) out.restricted = body.restricted;
	if (body.personal !== before.personal) out.personal = body.personal;
	if (multiple !== before.multiple) out.multiple = multiple;
	const beforeChoices = before.choices.map((c) => ({ id: c.id, label: c.label }));
	if (d.type === 'choice' && !same(choices, beforeChoices)) out.choices = choices;
	if (!same(def, before.default ?? null)) out.default = def;
	return out;
}

/** Whether a body changes anything */
export const changesSomething = (b: FieldBody): boolean => Object.keys(b).length > 0;

/** The ids of a scope's fields after moving the one at index by delta (-1 up, 1 down) */
export function moved(ids: readonly number[], index: number, delta: number): number[] {
	const to = index + delta;
	if (index < 0 || index >= ids.length || to < 0 || to >= ids.length) return [...ids];
	const out = [...ids];
	const [one] = out.splice(index, 1);
	out.splice(to, 0, one as number);
	return out;
}

/** The keys a new field of the scope orgId can't take: its scope's, and for the server's every key */
export function takenKeys(fields: readonly { key: string; org_id: string }[], orgId: string): Set<string> {
	return new Set(fields.filter((f) => !orgId || !f.org_id || f.org_id === orgId).map((f) => f.key));
}
