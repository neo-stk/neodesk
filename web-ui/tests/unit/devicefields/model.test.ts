// @vitest-environment node
/**
 * Device fields without a DOM (lib/devicefields/model.ts): values between
 * inputs and the API, the checks of a value, the text of a value, the
 * field editor's draft, its checks and the body it saves.
 */
import { describe, expect, test } from 'vitest';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import {
	choiceProblem,
	draftBody,
	draftDefault,
	draftOf,
	draftProblems,
	formatValue,
	inputOf,
	isDate,
	keyFromLabel,
	moved,
	newChoiceKey,
	shownValues,
	takenKeys,
	valueOf,
	valueProblem,
	type FieldDefLike,
	type Limits
} from '../../../src/lib/devicefields/model.ts';

const LIMITS: Limits = { fields: 50, key: 40, label: 80, help: 300, text: 200, value: 2000, choices: 100 };
const WORDS = { yes: 'Yes', no: 'No' };

const field = (over: Partial<FieldDefLike> = {}): FieldDefLike => ({
	key: 'customer',
	label: 'Customer',
	type: 'text',
	multiple: false,
	choices: [],
	org_id: '',
	help: '',
	default: null,
	required: false,
	restricted: false,
	personal: false,
	...over
});

const tier = field({
	key: 'tier',
	label: 'Tier',
	type: 'choice',
	choices: [
		{ id: 1, label: 'Gold' },
		{ id: 2, label: 'Silver' }
	]
});

describe('values between inputs and the API', () => {
	test('each type round-trips', () => {
		expect(valueOf(field({ type: 'number' }), ' 1,5 ')).toBe(1.5);
		expect(valueOf(field({ type: 'number' }), '1 000')).toBe(1000);
		expect(valueOf(field({ type: 'yesno' }), 'no')).toBe(false);
		expect(valueOf(field({ type: 'yesno' }), 'yes')).toBe(true);
		expect(valueOf(field({ type: 'date' }), '2027-03-31')).toBe('2027-03-31');
		expect(valueOf({ ...tier, multiple: true }, ['Gold', 'Silver'])).toEqual(['Gold', 'Silver']);
		expect(valueOf(tier, 'Gold')).toBe('Gold');
		expect(valueOf(field({ type: 'longtext' }), 'a\r\nb ')).toBe('a\nb');
		expect(inputOf(field({ type: 'yesno' }), false)).toBe('no');
		expect(inputOf(field({ type: 'number' }), 42)).toBe('42');
		expect(inputOf({ ...tier, multiple: true }, 'Gold')).toEqual(['Gold']);
	});

	test("a number is read with the marks of the reader's Formats", () => {
		const f = field({ type: 'number' });
		const read = (formats: string, text: string) => {
			setFormatPrefs({ formats });
			return valueProblem(f, text, LIMITS) || valueOf(f, text);
		};
		expect(read('en-US', '1,000')).toBe(1000);
		expect(read('en-US', '1,234,567.5')).toBe(1234567.5);
		expect(read('en-US', '1.234')).toBe(1.234);
		expect(read('en-US', '0,125')).toBe(0.125);
		expect(read('en-IN', '12,34,567')).toBe(1234567);
		expect(read('de-DE', '1.000')).toBe(1000);
		expect(read('de-DE', '1.234,5')).toBe(1234.5);
		expect(read('de-DE', '1,234')).toBe(1.234);
		expect(read('de-DE', '1.5')).toBe(1.5);
		// French writes neither mark between thousands
		expect(read('fr-FR', '1.000')).toBe('not_number');
		expect(read('fr-FR', '1 000,5')).toBe(1000.5);
		// A stored value goes into the input and back unchanged
		for (const formats of ['en-US', 'de-DE', 'fr-FR', 'ar-EG']) {
			setFormatPrefs({ formats });
			expect(read(formats, inputOf(f, 1.234) as string)).toBe(1.234);
		}
		setFormatPrefs({ formats: 'auto' });
	});

	test('an empty input clears the value', () => {
		expect(valueOf(field(), '  ')).toBeNull();
		expect(valueOf({ ...tier, multiple: true }, [])).toBeNull();
		expect(valueOf(field({ type: 'yesno' }), '')).toBeNull();
		expect(inputOf(field(), null)).toBe('');
	});
});

describe('the checks of a value', () => {
	test('a value that does not fit its type says why', () => {
		expect(valueProblem(field({ type: 'number' }), 'many', LIMITS)).toBe('not_number');
		expect(valueProblem(field({ type: 'number' }), '-3.25', LIMITS)).toBe('');
		expect(valueProblem(field({ type: 'date' }), '2027-02-30', LIMITS)).toBe('not_date');
		expect(valueProblem(field({ type: 'date' }), '31.03.2027', LIMITS)).toBe('not_date');
		expect(valueProblem(field({ type: 'link' }), 'ftp://x.example', LIMITS)).toBe('not_link');
		expect(valueProblem(field({ type: 'link' }), 'https://x.example/a', LIMITS)).toBe('');
		expect(valueProblem(field(), 'x'.repeat(201), LIMITS)).toBe('too_long');
		expect(valueProblem(field(), 'x'.repeat(200), LIMITS)).toBe('');
		expect(valueProblem(field({ type: 'longtext' }), 'x'.repeat(201), LIMITS)).toBe('');
		expect(valueProblem(tier, 'Bronze', LIMITS)).toBe('not_choice');
		expect(valueProblem(tier, 'gold', LIMITS)).toBe('');
	});

	test('required only refuses an empty value when asked', () => {
		expect(valueProblem(field(), '', LIMITS, true)).toBe('required');
		expect(valueProblem(field(), '', LIMITS)).toBe('');
	});

	test('dates are real days', () => {
		expect(isDate('2028-02-29')).toBe(true);
		expect(isDate('2027-02-29')).toBe(false);
		expect(isDate('2027-13-01')).toBe(false);
	});
});

describe('values as text', () => {
	test("numbers and dates in the reader's Formats, yes/no in words, several choices joined", () => {
		setFormatPrefs({ formats: 'de-DE' });
		expect(formatValue(field({ type: 'number' }), 1234.5, WORDS)).toBe('1.234,5');
		setFormatPrefs({ formats: 'en-US' });
		expect(formatValue(field({ type: 'number' }), 1234.5, WORDS)).toBe('1,234.5');
		expect(formatValue(field({ type: 'date' }), '2027-03-31', WORDS)).toBe('Mar 31, 2027');
		expect(formatValue(field({ type: 'yesno' }), false, WORDS)).toBe('No');
		expect(formatValue(tier, ['Gold', 'Silver'], WORDS)).toBe('Gold, Silver');
		expect(formatValue(field(), null, WORDS)).toBe('');
		setFormatPrefs({ formats: 'auto' });
	});

	test('the read-only list keeps the order of the fields, leaves out empty ones and links links', () => {
		const fields = [
			field({ key: 'site', label: 'Site', type: 'link' }),
			field({ key: 'customer', label: 'Customer' }),
			field({ key: 'price', label: 'Price', type: 'number', restricted: true }),
			field({ key: 'room', label: 'Room' })
		];
		const shown = shownValues(
			fields,
			{ customer: 'Acme', site: 'https://wiki.example/pc1', price: 80 },
			WORDS
		);
		expect(shown.map((s) => s.key)).toEqual(['site', 'customer', 'price']);
		expect(shown[0]?.href).toBe('https://wiki.example/pc1');
		expect(shown[1]?.href).toBe('');
		expect(shown[2]?.restricted).toBe(true);
		expect(shownValues(fields, undefined, WORDS)).toEqual([]);
	});

	test('a link that is no web address is shown as text, not linked', () => {
		const shown = shownValues([field({ type: 'link' })], { customer: 'javascript:alert(1)' }, WORDS);
		expect(shown[0]?.href).toBe('');
	});
});

describe('the field editor', () => {
	test('a key follows the label as the server proposes it', () => {
		expect(keyFromLabel('Warranty until')).toBe('warranty_until');
		expect(keyFromLabel('Gerät-Größe')).toBe('geraet_groesse');
		expect(keyFromLabel('2nd site')).toBe('f_2nd_site');
		expect(keyFromLabel('???')).toBe('');
		expect(keyFromLabel('a'.repeat(50))).toHaveLength(40);
	});

	test('a new field needs a valid key no other field of its scope has', () => {
		const d = { ...draftOf(null), label: 'Customer', key: 'Customer' };
		expect(draftProblems(d, LIMITS)?.key).toBe('key_invalid');
		expect(draftProblems({ ...d, key: '' }, LIMITS)?.key).toBe('key_required');
		expect(draftProblems({ ...d, key: 'a'.repeat(41) }, LIMITS)?.key).toBe('key_too_long');
		expect(draftProblems({ ...d, key: 'customer' }, LIMITS, new Set(['customer']))?.key).toBe('key_taken');
		expect(draftProblems({ ...d, key: 'customer' }, LIMITS)).toBeNull();
		// The key of a field that exists is not checked: it can't change
		expect(draftProblems({ ...d, key: 'customer' }, LIMITS, new Set(['customer']), false)).toBeNull();
	});

	test('label and help have their limits', () => {
		const d = { ...draftOf(null), key: 'x' };
		expect(draftProblems(d, LIMITS)?.label).toBe('label_required');
		expect(draftProblems({ ...d, label: 'x'.repeat(81) }, LIMITS)?.label).toBe('label_too_long');
		expect(draftProblems({ ...d, label: 'X', help: 'h'.repeat(301) }, LIMITS)?.help).toBe('help_too_long');
	});

	test('a choice list needs values, each once, without a semicolon, and names the row', () => {
		const row = (label: string, id = 0) => ({ k: newChoiceKey(), id, label });
		expect(choiceProblem([], LIMITS)).toEqual({ problem: 'choices_required', index: -1 });
		expect(choiceProblem([row('Gold'), row(' ')], LIMITS)).toEqual({ problem: 'choice_empty', index: 1 });
		expect(choiceProblem([row('Gold'), row('gold')], LIMITS)).toEqual({
			problem: 'choice_duplicate',
			index: 1
		});
		expect(choiceProblem([row('A;B')], LIMITS)).toEqual({ problem: 'choice_separator', index: 0 });
		expect(choiceProblem([row('x'.repeat(81))], LIMITS)).toEqual({ problem: 'choice_too_long', index: 0 });
		expect(
			choiceProblem(
				Array.from({ length: 101 }, (_, i) => row(`v${i}`)),
				LIMITS
			)?.problem
		).toBe('too_many_choices');
		expect(choiceProblem([row('Gold'), row('Silver')], LIMITS)).toBeNull();
	});

	test('a default value must fit the type', () => {
		const d = { ...draftOf(null), key: 'n', label: 'N', type: 'number' as const, defaultText: 'ten' };
		expect(draftProblems(d, LIMITS)?.default).toBe('not_number');
		expect(draftProblems({ ...d, defaultText: '10' }, LIMITS)).toBeNull();
	});

	test('a new field sends everything, with its key and organization', () => {
		const d = { ...draftOf(null, 'acme'), key: 'room', label: ' Room ', help: 'Floor and room' };
		expect(draftBody(d, null)).toEqual({
			key: 'room',
			org_id: 'acme',
			label: 'Room',
			type: 'text',
			help: 'Floor and room',
			required: false,
			restricted: false,
			personal: false,
			multiple: false,
			default: null
		});
	});

	test('a change sends only what changed', () => {
		const before = field({ help: 'Who pays' });
		const d = draftOf(before);
		expect(draftBody(d, before)).toEqual({});
		expect(draftBody({ ...d, label: 'Client', required: true }, before)).toEqual({
			label: 'Client',
			required: true
		});
	});

	test('a renamed choice keeps its id, and the default goes along with its new name', () => {
		const before = { ...tier, default: 'Gold' };
		const d = draftOf(before);
		expect(draftDefault(d)).toBe('Gold');
		d.choices = d.choices.map((c) => (c.id === 1 ? { ...c, label: 'Platinum' } : c));
		d.choices.push({ k: newChoiceKey(), id: 0, label: 'Bronze' });
		expect(draftBody(d, before)).toEqual({
			choices: [{ id: 1, label: 'Platinum' }, { id: 2, label: 'Silver' }, { label: 'Bronze' }],
			default: 'Platinum'
		});
	});

	test('a type change sends the default again', () => {
		const before = field({ type: 'text', default: '42' });
		const d = { ...draftOf(before), type: 'number' as const };
		expect(draftBody(d, before)).toEqual({ type: 'number', default: 42 });
	});

	test('several choices as default', () => {
		const before = { ...tier, multiple: true, default: ['Gold', 'Silver'] };
		const d = draftOf(before);
		expect(draftDefault(d)).toEqual(['Gold', 'Silver']);
		expect(draftBody({ ...d, multiple: false }, before)).toEqual({ multiple: false, default: 'Gold' });
	});
});

describe('order and keys', () => {
	test('moving a field up and down, never past the ends', () => {
		expect(moved([1, 2, 3], 1, -1)).toEqual([2, 1, 3]);
		expect(moved([1, 2, 3], 1, 1)).toEqual([1, 3, 2]);
		expect(moved([1, 2, 3], 0, -1)).toEqual([1, 2, 3]);
		expect(moved([1, 2, 3], 2, 1)).toEqual([1, 2, 3]);
	});

	test('a server field meets every key; an organization field its own and the server keys', () => {
		const fields = [
			{ key: 'customer', org_id: '' },
			{ key: 'room', org_id: 'acme' },
			{ key: 'desk', org_id: 'globex' }
		];
		expect([...takenKeys(fields, '')].sort()).toEqual(['customer', 'desk', 'room']);
		expect([...takenKeys(fields, 'acme')].sort()).toEqual(['customer', 'room']);
	});
});
