// @vitest-environment node
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import {
	dayRanges,
	quietBody,
	quietForm,
	quietSummary,
	sameQuiet
} from '../../../src/lib/maintenance/quiet-hours.ts';

// Quiet hours read on en-GB's 24-hour clock
beforeAll(() => setFormatPrefs({ formats: 'en-GB' }));
afterAll(() => setFormatPrefs({ formats: 'auto' }));

const t = (key: string, values?: Record<string, string | number>) => {
	if (key.startsWith('days.')) return key.slice(5, 6).toUpperCase() + key.slice(6);
	if (key === 'maintenance.rule_quiet_every_day') return 'every day';
	if (key === 'maintenance.rule_quiet_summary') return `Quiet ${values!.days} ${values!.from}–${values!.to}`;
	return key;
};

describe('the quiet hours form and its body', () => {
	test('a rule without quiet hours starts with them off, weeknights 22:00 to 07:00, summary sent', () => {
		expect(quietForm(null)).toEqual({
			on: false,
			days: ['mon', 'tue', 'wed', 'thu', 'fri'],
			start: '22:00',
			end: '07:00',
			zone: '',
			summary: 'send',
			bypass: 'critical'
		});
	});

	test('the body from the form and back says the same', () => {
		const stored = {
			days: ['sat', 'sun'],
			start_time: '20:00',
			end_time: '08:00',
			time_zone: 'Europe/Berlin',
			summary: 'drop',
			bypass_severity: 'warning'
		};
		const form = quietForm(stored);
		expect(form).toMatchObject({
			on: true,
			days: ['sat', 'sun'],
			zone: 'Europe/Berlin',
			summary: 'drop',
			bypass: 'warning'
		});
		const check = quietBody(form);
		expect(check).toEqual({ ok: true, body: stored });
		expect(sameQuiet(check.ok ? check.body : null, stored as never)).toBe(true);
	});

	test('days go in week order, times with two-digit hours, the zone trimmed; "never" sends no severity', () => {
		const check = quietBody({
			on: true,
			days: ['fri', 'mon'],
			start: '7:30',
			end: '18:05',
			zone: ' UTC ',
			summary: 'send',
			bypass: ''
		});
		expect(check).toEqual({
			ok: true,
			body: {
				days: ['mon', 'fri'],
				start_time: '07:30',
				end_time: '18:05',
				time_zone: 'UTC',
				summary: 'send',
				bypass_severity: ''
			}
		});
	});

	test('no day, a time that is none, or the same start and end are refused by field', () => {
		const base = quietForm(null);
		expect(quietBody({ ...base, days: [] })).toEqual({ ok: false, field: 'days' });
		expect(quietBody({ ...base, start: '24:00' })).toEqual({ ok: false, field: 'start' });
		expect(quietBody({ ...base, end: '' })).toEqual({ ok: false, field: 'end' });
		expect(quietBody({ ...base, start: '22:00', end: '22:00' })).toEqual({ ok: false, field: 'same' });
	});

	test('info set through the API stays info', () => {
		const form = quietForm({
			days: ['mon'],
			start_time: '22:00',
			end_time: '06:00',
			time_zone: '',
			summary: 'send',
			bypass_severity: 'info'
		});
		expect(form.bypass).toBe('info');
		expect(quietBody(form)).toMatchObject({ ok: true, body: { bypass_severity: 'info' } });
	});
});

describe('the rules list line', () => {
	test('weeknights as a range, the weekend one by one', () => {
		expect(
			quietSummary({ days: ['mon', 'tue', 'wed', 'thu', 'fri'], start_time: '22:00', end_time: '07:00' }, t)
		).toBe('Quiet Mon–Fri 22:00–07:00');
		expect(quietSummary({ days: ['sat', 'sun'], start_time: '00:00', end_time: '23:59' }, t)).toBe(
			'Quiet Sat, Sun 00:00–23:59'
		);
	});
	test('all seven days say every day; gaps split the ranges', () => {
		expect(
			quietSummary(
				{ days: ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'], start_time: '22:00', end_time: '07:00' },
				t
			)
		).toBe('Quiet every day 22:00–07:00');
		expect(dayRanges(['mon', 'tue', 'wed', 'fri', 'sun'], (d) => d)).toBe('mon–wed, fri, sun');
	});
});
