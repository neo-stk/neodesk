// @vitest-environment node
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { alertsQuery } from '../../../src/lib/api/automation.ts';
import type { MaintenanceWindow } from '../../../src/lib/api/maintenance.ts';
import {
	canEnd,
	canExtend,
	devicesText,
	heldFor,
	heldText,
	listed,
	refusalText,
	runText,
	scheduleText,
	scopeSummary,
	startBody,
	stateTone,
	windowBody,
	windowValues,
	zonedLocal,
	zonedMs,
	type Fmt,
	type WindowValues
} from '../../../src/lib/maintenance/model.ts';
import { tabFrom, urlForTab } from '../../../src/lib/rules/automation.ts';

// Times and days read in en-GB, on its 24-hour clock
beforeAll(() => setFormatPrefs({ formats: 'en-GB' }));
afterAll(() => setFormatPrefs({ formats: 'auto' }));

/** Shows the key and its parameters, so a test sees which string and which values */
const t = (key: string, params?: Record<string, string | number>) =>
	params ? `${key} ${JSON.stringify(params)}` : key;
/** Times as "T<ms>" (or "t<ms>" for the time of day only), independent of the test machine's zone */
const fmt: Fmt = (ms, timeOnly) => `${timeOnly ? 't' : 'T'}${ms}`;

const HOUR = 3_600_000;
const NOW = Date.UTC(2026, 11, 1, 12, 0);

const win = (over: Partial<MaintenanceWindow> = {}): MaintenanceWindow => ({
	id: 'w1',
	name: 'Patch night',
	note: '',
	scope: 'dev-1\ndev-2',
	schedule: 'once',
	starts_at: NOW - HOUR,
	ends_at: NOW + HOUR,
	days: [],
	start_time: '',
	duration_minutes: 0,
	cron: '',
	time_zone: '',
	grace_minutes: 15,
	source: '',
	created_by: 'admin',
	zone: 'Europe/Berlin',
	state: 'running',
	run_starts_at: NOW - HOUR,
	run_ends_at: NOW + HOUR,
	devices: 2,
	held: 0,
	can_edit: true,
	...over
});

const values = (over: Partial<WindowValues> = {}): WindowValues => ({
	...windowValues(null, 'Europe/Berlin', NOW),
	name: 'Patch night',
	scope: 'dev-1, dev-2',
	...over
});

describe('the run of a window in the list', () => {
	test('a running window says until when, the time of day only on the same day', () => {
		expect(runText(win(), t, NOW, fmt)).toBe(`maintenance.run_until {"time":"t${NOW + HOUR}"}`);
		const later = win({ run_ends_at: NOW + 48 * HOUR });
		expect(runText(later, t, NOW, fmt)).toBe(`maintenance.run_until {"time":"T${NOW + 48 * HOUR}"}`);
	});

	test('in the grace time it counts the grace minutes after the end', () => {
		const w = win({ state: 'grace', run_ends_at: NOW - 5 * 60_000, grace_minutes: 15 });
		expect(runText(w, t, NOW, fmt)).toBe(`maintenance.run_grace_until {"time":"t${NOW + 10 * 60_000}"}`);
	});

	test('an upcoming window shows its start and end', () => {
		const w = win({ state: 'upcoming', run_starts_at: NOW + HOUR, run_ends_at: NOW + 2 * HOUR });
		expect(runText(w, t, NOW, fmt)).toBe(
			`maintenance.run_from_to {"start":"T${NOW + HOUR}","end":"t${NOW + 2 * HOUR}"}`
		);
	});

	test("a fleet task's open window has no end", () => {
		expect(runText(win({ run_ends_at: 0 }), t, NOW, fmt)).toBe('maintenance.run_open');
	});

	test('states have tones: running stands out, grace waits, the rest is neutral', () => {
		expect(stateTone('running')).toBe('warning');
		expect(stateTone('grace')).toBe('waiting');
		expect(stateTone('upcoming')).toBe('neutral');
		expect(stateTone('over')).toBe('neutral');
	});

	test('repeating windows say how they repeat, in the console language', () => {
		const weekly = win({
			schedule: 'weekly',
			days: ['mon', 'sat'],
			start_time: '22:00',
			duration_minutes: 90
		});
		expect(scheduleText(weekly, t, 'Europe/Berlin')).toBe(
			'maintenance.schedule_weekly {"days":"Mon and Sat","time":"22:00","length":"1 hr 30 mins"}'
		);
		setFormatPrefs({ formats: 'de-DE' });
		expect(scheduleText(weekly, t, 'Europe/Berlin')).toMatch(/"days":"Mo\.? und Sa\.?"/);
		setFormatPrefs({ formats: 'en-GB' });
		const cron = win({ schedule: 'cron', cron: '0 22 * * 6', duration_minutes: 120 });
		expect(scheduleText(cron, t, 'Europe/Berlin')).toBe(
			'maintenance.schedule_cron {"cron":"0 22 * * 6","length":"2 hrs"}'
		);
		expect(scheduleText(win(), t)).toBe('');
	});

	test('a repeating window in another zone than the viewer names its zone after the time', () => {
		const weekly = win({
			schedule: 'weekly',
			days: ['sat'],
			start_time: '22:00',
			duration_minutes: 60,
			zone: 'Europe/Berlin'
		});
		expect(scheduleText(weekly, t, 'UTC')).toBe(
			'maintenance.schedule_weekly {"days":"Sat","time":"22:00 Europe/Berlin","length":"1 hr"}'
		);
		expect(scheduleText(weekly, t, 'Europe/Berlin')).toBe(
			'maintenance.schedule_weekly {"days":"Sat","time":"22:00","length":"1 hr"}'
		);
		const cron = win({
			schedule: 'cron',
			cron: '30 2 * * *',
			duration_minutes: 30,
			zone: 'America/New_York'
		});
		expect(scheduleText(cron, t, 'Europe/Berlin')).toBe(
			'maintenance.schedule_cron {"cron":"30 2 * * * America/New_York","length":"30 mins"}'
		);
	});

	test('devices: the whole server, or a count with the first targets', () => {
		expect(devicesText(win({ devices: -1 }), t)).toBe('maintenance.whole_server');
		expect(devicesText(win({ devices: 1 }), t)).toBe('maintenance.devices_one {"count":"1"}');
		expect(devicesText(win({ devices: 7 }), t)).toBe('maintenance.devices_many {"count":"7"}');
		expect(scopeSummary('a\nb\nc\nd\ne')).toBe('a, b, c +2');
		expect(scopeSummary('tag:linux')).toBe('tag:linux');
	});

	test('the list keeps running, grace and upcoming windows, upcoming ones by start', () => {
		const out = listed([
			win({ id: 'late', state: 'upcoming', run_starts_at: NOW + 5 * HOUR }),
			win({ id: 'old', state: 'over' }),
			win({ id: 'soon', state: 'upcoming', run_starts_at: NOW + HOUR }),
			win({ id: 'grace', state: 'grace' }),
			win({ id: 'run', state: 'running' })
		]);
		expect(out.map((w) => w.id)).toEqual(['run', 'grace', 'soon', 'late']);
	});

	test('End now while it runs; Extend also in the grace time, never for an open fleet window', () => {
		expect(canEnd(win())).toBe(true);
		expect(canEnd(win({ state: 'grace' }))).toBe(false);
		expect(canEnd(win({ can_edit: false }))).toBe(false);
		expect(canExtend(win({ state: 'grace' }))).toBe(true);
		expect(canExtend(win({ state: 'upcoming' }))).toBe(false);
		expect(canExtend(win({ ends_at: 0, source: 'fleet_task' }))).toBe(false);
		expect(canExtend(win({ schedule: 'weekly', ends_at: 0 }))).toBe(true);
	});
});

describe('wall-clock times in a zone', () => {
	test('a Berlin time in winter is an hour ahead of UTC, in summer two', () => {
		expect(zonedMs('2026-12-01T22:00', 'Europe/Berlin')).toBe(Date.UTC(2026, 11, 1, 21, 0));
		expect(zonedMs('2026-07-01T22:00', 'Europe/Berlin')).toBe(Date.UTC(2026, 6, 1, 20, 0));
		expect(zonedMs('2026-12-01T22:00', 'America/New_York')).toBe(Date.UTC(2026, 11, 2, 3, 0));
		expect(zonedMs('2026-12-01T22:00', 'UTC')).toBe(Date.UTC(2026, 11, 1, 22, 0));
	});

	test('the field text comes back for the same zone', () => {
		const ms = Date.UTC(2026, 2, 29, 9, 30);
		expect(zonedLocal(ms, 'Europe/Berlin')).toBe('2026-03-29T11:30');
		expect(zonedMs(zonedLocal(ms, 'Asia/Kolkata'), 'Asia/Kolkata')).toBe(ms);
	});

	test('no time or an unknown zone is null', () => {
		expect(zonedMs('', 'Europe/Berlin')).toBeNull();
		expect(zonedMs('2026-12-01T22:00', 'Mars/Olympus')).toBeNull();
	});
});

describe('the body of the window sheet', () => {
	test('a new window starts now for its minutes, in the server zone', () => {
		const check = windowBody(values({ minutes: 45, note: '  kernel  ' }), { serverZone: 'Europe/Berlin' });
		expect(check).toEqual({
			ok: true,
			body: {
				name: 'Patch night',
				note: 'kernel',
				scope: 'dev-1\ndev-2',
				grace_minutes: 15,
				time_zone: '',
				minutes: 45
			}
		});
	});

	test('once sends start and end read in the chosen zone', () => {
		const check = windowBody(
			values({
				kind: 'once',
				start: '2026-12-05T22:00',
				end: '2026-12-06T02:00',
				time_zone: 'America/New_York'
			}),
			{ serverZone: 'Europe/Berlin' }
		);
		expect(check.ok && check.body).toMatchObject({
			schedule: 'once',
			starts_at: '2026-12-06T03:00:00.000Z',
			ends_at: '2026-12-06T07:00:00.000Z',
			time_zone: 'America/New_York'
		});
		expect(check.ok && 'minutes' in check.body).toBe(false);
	});

	test('weekly sends the days in week order with the time and length', () => {
		const check = windowBody(
			values({ kind: 'weekly', days: ['sun', 'mon'], start_time: '22:30', duration_minutes: 240 }),
			{ serverZone: 'Europe/Berlin' }
		);
		expect(check.ok && check.body).toMatchObject({
			schedule: 'weekly',
			days: ['mon', 'sun'],
			start_time: '22:30',
			duration_minutes: 240
		});
	});

	test('cron sends its expression and length', () => {
		const check = windowBody(values({ kind: 'cron', cron: ' 0 3 * * 0 ', duration_minutes: 60 }), {
			serverZone: 'UTC'
		});
		expect(check.ok && check.body).toMatchObject({
			schedule: 'cron',
			cron: '0 3 * * 0',
			duration_minutes: 60
		});
	});

	test.each([
		[{ name: ' ' }, 'name', 'required'],
		[{ scope: ' , ' }, 'scope', 'required'],
		[{ minutes: 0 }, 'minutes', 'range'],
		[{ minutes: 10081 }, 'minutes', 'range'],
		[{ grace_minutes: 1441 }, 'grace_minutes', 'range'],
		[{ kind: 'once', end: '' }, 'end', 'required'],
		[{ kind: 'once', start: '2026-12-05T22:00', end: '2026-12-05T21:00' }, 'end', 'order'],
		[{ kind: 'once', start: '2026-12-01T00:00', end: '2027-01-05T00:00' }, 'end', 'range'],
		[{ kind: 'weekly', days: [] }, 'days', 'required'],
		[{ kind: 'weekly', start_time: '25:00' }, 'start_time', 'invalid'],
		[{ kind: 'cron', cron: '0 22 * *' }, 'cron', 'invalid'],
		[{ kind: 'cron', duration_minutes: null }, 'duration_minutes', 'range'],
		[{ time_zone: 'Mars/Olympus' }, 'time_zone', 'invalid']
	] as [Partial<WindowValues>, string, string][])('%o is refused on %s', (over, field, reason) => {
		expect(windowBody(values(over), { serverZone: 'Europe/Berlin' })).toEqual({ ok: false, field, reason });
	});

	test("a fleet task's window keeps its times: only name, note, devices and grace go", () => {
		const check = windowBody(values({ kind: 'once', end: '' }), { serverZone: 'UTC', keepTimes: true });
		expect(check).toEqual({
			ok: true,
			body: { name: 'Patch night', note: '', scope: 'dev-1\ndev-2', grace_minutes: 15 }
		});
	});

	test('editing a weekly window fills its schedule and zone', () => {
		const v = windowValues(
			win({ schedule: 'weekly', days: ['tue'], start_time: '01:00', duration_minutes: 30, time_zone: 'UTC' }),
			'Europe/Berlin',
			NOW
		);
		expect(v).toMatchObject({
			kind: 'weekly',
			days: ['tue'],
			start_time: '01:00',
			duration_minutes: 30,
			time_zone: 'UTC'
		});
		expect(windowValues(win({ time_zone: '' }), 'Europe/Berlin', NOW).time_zone).toBe('Europe/Berlin');
	});
});

describe('the device list', () => {
	const held = {
		devices: {
			'dev-1': {
				window_id: 'w1',
				window_name: 'Patch night',
				ends_at: NOW + HOUR,
				grace: false,
				grace_minutes: 15,
				can_end: false,
				can_extend: false
			}
		},
		all: null
	};

	test('only devices a window holds get the icon', () => {
		expect(heldFor('dev-1', held)?.window_name).toBe('Patch night');
		expect(heldFor('dev-2', held)).toBeNull();
		expect(heldFor('dev-1', null)).toBeNull();
	});

	test('a window for the whole server marks every row, a device window first', () => {
		const all = {
			window_id: 'w9',
			window_name: 'Datacenter move',
			ends_at: NOW,
			grace: true,
			grace_minutes: 15,
			can_end: false,
			can_extend: false
		};
		expect(heldFor('dev-2', { ...held, all })?.window_name).toBe('Datacenter move');
		expect(heldFor('dev-1', { ...held, all })?.window_name).toBe('Patch night');
	});

	test('the tooltip names the window and until when, or that its grace time runs', () => {
		const h = held.devices['dev-1'];
		expect(heldText(h, t, NOW, fmt)).toBe(
			`maintenance.held_until {"name":"Patch night","time":"t${NOW + HOUR}"}`
		);
		expect(heldText({ ...h, grace: true }, t, NOW, fmt)).toBe(
			`maintenance.held_grace {"name":"Patch night","time":"t${NOW + HOUR}"}`
		);
	});

	test('Start maintenance sends the devices, the minutes and source devices', () => {
		expect(startBody(['a', 'b'], { name: ' Update ', preset: 120, custom: 5, note: 'x' })).toEqual({
			ok: true,
			body: { devices: ['a', 'b'], minutes: 120, name: 'Update', note: 'x', source: 'devices' }
		});
		expect(startBody(['a'], { name: 'U', preset: 0, custom: 75, note: '' })).toMatchObject({
			ok: true,
			body: { minutes: 75 }
		});
		expect(startBody(['a'], { name: 'U', preset: 0, custom: 0, note: '' })).toEqual({
			ok: false,
			field: 'custom',
			reason: 'range'
		});
		expect(startBody(['a'], { name: '', preset: 30, custom: null, note: '' })).toMatchObject({
			field: 'name'
		});
	});
});

describe('alerts and errors', () => {
	test('held alerts are asked for only with the toggle on', () => {
		expect(alertsQuery('')).toEqual({ severity: '' });
		expect(alertsQuery('critical', true)).toEqual({ severity: 'critical', held: 'include' });
	});

	test('refusals with a code get their own text, the unknown targets named', () => {
		expect(refusalText({ code: 'maintenance_scope', message: 'x' }, t, 'F')).toBe('maintenance.error_scope');
		expect(
			refusalText(
				{ code: 'maintenance_unknown_targets', message: 'Unknown devices or groups: foo, bar' },
				t,
				'F'
			)
		).toBe('maintenance.error_unknown_targets {"names":"foo, bar"}');
		expect(refusalText(new Error('Boom'), t, 'Failed.')).toBe('Failed. Boom');
		expect(refusalText(null, t, 'Failed.')).toBe('Failed.');
	});

	test('?tab=maintenance opens the tab when the account sees devices', () => {
		expect(tabFrom('maintenance')).toBe('maintenance');
		expect(tabFrom('maintenance', true, false)).toBe('rules');
		expect(urlForTab(new URL('http://x/app/automation'), 'maintenance').searchParams.get('tab')).toBe(
			'maintenance'
		);
	});
});
