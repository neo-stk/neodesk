/**
 * The Alerts tab writes what a rule saw in the reader's language and
 * formats (#583), with the strings of the alert mails; an alert without a
 * reading shows its stored message.
 */
import { afterEach, describe, expect, test } from 'vitest';
import { builtInRuleName, readingText } from '../../../src/lib/automation/reading.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';

const DE: Record<string, string> = {
	'security_alerts.message_new_device': 'Neue Geräte ({count}): {list}',
	'security_alerts.message_detection': 'Ungewöhnliche Aktivitäten ({count}): {list}',
	'channels.msg.security_session_sweep': '{subject} hat Sitzungen zu vielen Geräten geöffnet',
	'security_alerts.more': 'und {count} weitere',
	'security_alerts.rule_new_device': 'Neue Geräte',
	'automation.type_cpu_usage': 'CPU-Auslastung (%)',
	'automation.reading_gt': '{metric}: {value}, über {threshold}',
	'automation.reading_date_ahead': '{field}: {date} (noch {days})',
	'automation.reading_date_past': '{field}: {date} ({days} überfällig)',
	'automation.reading_date_today': '{field}: {date} (heute)',
	'automation.reading_date_restricted': '{field}: fällig in {days} (das Datum ist geschützt)',
	'automation.reading_date_restricted_today': '{field}: heute oder früher fällig (das Datum ist geschützt)'
};
const t = (key: string, params?: Record<string, string | number>) => {
	const text = DE[key];
	if (text === undefined) return key;
	return text.replace(/\{(\w+)\}/g, (m, name: string) => String(params?.[name] ?? m));
};

afterEach(() => {
	setStrings('en', 'ltr', {});
	setFormatPrefs({ formats: 'auto' });
});

describe('the reading of an alert', () => {
	test('a built-in alert and its rule: in the reader’s language, with what the list leaves out', () => {
		const r = { kind: 'security', about: 'new_device', count: 3, items: ['PC-07 (123456789)', '987654321'] };
		expect(readingText(r, t)).toBe('Neue Geräte (3): PC-07 (123456789), 987654321 und 1 weitere');
		expect(readingText({ ...r, count: 2 }, t)).toBe('Neue Geräte (2): PC-07 (123456789), 987654321');
		expect(
			readingText({ kind: 'security', about: 'detection', count: 1, items: ['session_sweep:olga'] }, t)
		).toBe('Ungewöhnliche Aktivitäten (1): olga hat Sitzungen zu vielen Geräten geöffnet');
		expect(builtInRuleName('security_new_device', t)).toBe('Neue Geräte');
		expect(builtInRuleName('cpu_usage', t)).toBe('');
	});

	test('a measure: its name, the value and the threshold in the reader’s numbers', () => {
		setFormatPrefs({ formats: 'de-DE' });
		expect(
			readingText({ kind: 'metric', metric: 'cpu_usage', op: 'gt', value: 1092.5, threshold: 90 }, t)
		).toBe('CPU-Auslastung (%): 1.092,5, über 90');
		// A measure the language doesn't name keeps its key; comparisons as rules store them
		expect(readingText({ kind: 'metric', metric: 'battery', op: '>', value: 3, threshold: 2 }, t)).toBe(
			'battery: 3, über 2'
		);
	});

	// The same words as the alert mail's ("33 Tg.", humanize on the server)
	test('a date field: the date and the days in the reader’s formats', () => {
		setStrings('de', 'ltr', {});
		setFormatPrefs({ formats: 'de-DE' });
		const r = { kind: 'date', field: 'Garantieende', date: '2027-01-05', days: 60 };
		expect(readingText({ ...r, left: 33 }, t)).toBe('Garantieende: 05.01.2027 (noch 33 Tg.)');
		expect(readingText({ ...r, left: -2 }, t)).toBe('Garantieende: 05.01.2027 (2 Tg. überfällig)');
		expect(readingText({ ...r, left: 0 }, t)).toBe('Garantieende: 05.01.2027 (heute)');
		expect(readingText({ kind: 'date', field: 'Garantieende', date: '', left: 0, days: 60 }, t)).toBe(
			'Garantieende: fällig in 60 Tg. (das Datum ist geschützt)'
		);
	});

	test('nothing to read leaves the stored message', () => {
		expect(readingText(null, t)).toBe('');
		expect(
			readingText({ kind: 'metric', metric: 'cpu_usage', op: 'between', value: 1, threshold: 2 }, t)
		).toBe('');
		expect(readingText({ kind: 'metric', metric: 'cpu_usage', op: 'lt', value: 1, threshold: 2 }, t)).toBe(
			''
		);
		expect(readingText({ kind: 'other' }, t)).toBe('');
	});
});
