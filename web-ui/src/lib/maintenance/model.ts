/**
 * Maintenance windows without a DOM: how a window's state, run, schedule
 * and devices read in the list, the body the window sheet and the device
 * list's Start maintenance dialog send, which devices a window holds, and
 * wall-clock times in a time zone (a window that runs once is entered as
 * a date and time in its zone, the server stores milliseconds).
 */

import type {
	HeldDevice,
	HeldDevices,
	MaintenanceWindow,
	WindowBody,
	WindowState
} from '#lib/api/maintenance.ts';
import {
	formatDateTime,
	formatDuration,
	dayKey,
	formatList,
	formatNumber,
	formatTime,
	formatWeekday,
	knownZone as zoneKnown,
	readerTimeZone,
	wallClockInstant,
	wallClockText
} from '#lib/i18n/format.ts';
import { pluralKey } from '#lib/i18n/i18n.svelte.ts';
import type { Tone } from '#lib/util/display.ts';

type T = (key: string, params?: Record<string, string | number>) => string;

/** Limits the server checks, in minutes */
export const MAX_MINUTES = 7 * 24 * 60;
export const MAX_GRACE = 24 * 60;
export const DEFAULT_GRACE = 15;
/** A window that runs once lasts at most 31 days */
export const MAX_ONCE_MS = 31 * 24 * 60 * 60 * 1000;
export const MAX_NAME = 120;
export const MAX_NOTE = 2000;

/** The lengths offered for Extend, in minutes */
export const EXTEND_MINUTES = [30, 60, 120] as const;
/** The lengths offered when starting maintenance from the device list; 0 is "custom" */
export const START_MINUTES = [30, 60, 120, 240] as const;

/** Weekday names as the server takes them, Monday first */
export const DAYS = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'] as const;

/* ── The list ── */

export function stateTone(state: WindowState): Tone {
	if (state === 'running') return 'warning';
	if (state === 'grace') return 'waiting';
	return 'neutral';
}

export function stateKey(state: WindowState): string {
	return `maintenance.state_${state}`;
}

/** Formats a time: in full, or only the time of day */
export type Fmt = (ms: number, timeOnly?: boolean) => string;

export const fmtTime: Fmt = (ms, timeOnly) => (timeOnly ? formatTime(ms) : formatDateTime(ms));

function sameDay(a: number, b: number): boolean {
	return dayKey(a) === dayKey(b);
}

/**
 * The run as one line: "Until 18:30" while it runs, "Grace time until
 * 18:45" after it, "1 Dec 22:00 – 2 Dec 06:00" (the end's date left out on
 * the same day) before it, "Over" when no run is left.
 */
export function runText(
	w: Pick<MaintenanceWindow, 'state' | 'run_starts_at' | 'run_ends_at' | 'grace_minutes'>,
	t: T,
	now = Date.now(),
	fmt: Fmt = fmtTime
): string {
	switch (w.state) {
		case 'running':
			if (!w.run_ends_at) return t('maintenance.run_open');
			return t('maintenance.run_until', { time: fmt(w.run_ends_at, sameDay(now, w.run_ends_at)) });
		case 'grace': {
			const end = w.run_ends_at + w.grace_minutes * 60_000;
			return t('maintenance.run_grace_until', { time: fmt(end, sameDay(now, end)) });
		}
		case 'upcoming':
			return t('maintenance.run_from_to', {
				start: fmt(w.run_starts_at),
				end: fmt(w.run_ends_at, sameDay(w.run_starts_at, w.run_ends_at))
			});
		default:
			return t('maintenance.run_over');
	}
}

/** A length in minutes: "30m", "2h", "1h 30m" in the console language */
export function lengthText(minutes: number): string {
	return formatDuration(minutes * 60);
}

/** A weekday's short name in the reader's Formats ("Mon") */
export function dayName(day: string): string {
	const i = DAYS.indexOf(day as (typeof DAYS)[number]);
	// DAYS start on Monday, formatWeekday on Sunday
	return i < 0 ? day : formatWeekday((i + 1) % 7, { short: true });
}

/**
 * How a repeating window repeats; '' for one that runs once. Its time of
 * day is in the window's zone: when that is not the zone the list shows
 * times in (viewerZone), the zone follows the time, so "at 22:00" next to
 * a run shown as 21:00 doesn't read as a mistake.
 */
export function scheduleText(
	w: Pick<MaintenanceWindow, 'schedule' | 'days' | 'start_time' | 'duration_minutes' | 'cron'> &
		Partial<Pick<MaintenanceWindow, 'zone'>>,
	t: T,
	viewerZone = readerTimeZone()
): string {
	const other = !!w.zone && !!viewerZone && w.zone !== viewerZone;
	const inZone = (text: string) => (other ? `${text} ${w.zone}` : text);
	if (w.schedule === 'weekly')
		return t('maintenance.schedule_weekly', {
			days: formatList((w.days ?? []).map((d) => dayName(d))),
			// A wall clock in the window's zone, on the reader's clock, named when it isn't theirs
			time: formatTime(w.start_time, other ? { timeZone: w.zone } : {}),
			length: lengthText(w.duration_minutes)
		});
	if (w.schedule === 'cron')
		return t('maintenance.schedule_cron', { cron: inZone(w.cron), length: lengthText(w.duration_minutes) });
	return '';
}

/** The window's targets, one per line in scope */
export function scopeTargets(scope: string): string[] {
	return scope
		.split(/[\n,;]/)
		.map((s) => s.trim())
		.filter(Boolean);
}

/** "Whole server", or "3 devices" */
export function devicesText(w: Pick<MaintenanceWindow, 'devices'>, t: T): string {
	if (w.devices < 0) return t('maintenance.whole_server');
	return t(pluralKey('maintenance.devices_one', 'maintenance.devices_many', w.devices), {
		count: formatNumber(w.devices)
	});
}

/** Up to `max` targets, then "+N" */
export function scopeSummary(scope: string, max = 3): string {
	const all = scopeTargets(scope);
	const shown = all.slice(0, max).join(', ');
	return all.length > max ? `${shown} +${all.length - max}` : shown;
}

/** The list shows windows that run, are in their grace time, or come; over ones are left out */
export function listed(windows: readonly MaintenanceWindow[]): MaintenanceWindow[] {
	const rank: Record<WindowState, number> = { running: 0, grace: 1, upcoming: 2, over: 3 };
	return windows
		.filter((w) => w.state !== 'over')
		.slice()
		.sort(
			(a, b) =>
				rank[a.state] - rank[b.state] || (a.state === 'upcoming' ? a.run_starts_at - b.run_starts_at : 0)
		);
}

/** End now applies while a run is on; Extend also in the grace time (not for a fleet task's open window) */
export function canEnd(w: Pick<MaintenanceWindow, 'state' | 'can_edit'>): boolean {
	return w.can_edit && w.state === 'running';
}

export function canExtend(
	w: Pick<MaintenanceWindow, 'state' | 'can_edit' | 'schedule' | 'ends_at'>
): boolean {
	if (!w.can_edit || (w.state !== 'running' && w.state !== 'grace')) return false;
	return !(w.schedule === 'once' && w.ends_at === 0);
}

/* ── Time zones ── */

/** A time zone name the browser knows; '' (the reader's own) counts as known */
export function knownZone(zone: string): boolean {
	return !zone || zoneKnown(zone);
}

/**
 * A date and time as a datetime-local field writes it ("2026-12-01T22:00")
 * read as wall-clock time in the zone ('' for the reader's); null when
 * the text is no such time.
 */
export function zonedMs(local: string, zone: string): number | null {
	return wallClockInstant(local, zone);
}

/** ms as the zone's wall clock, the way a datetime-local field takes it */
export function zonedLocal(ms: number, zone: string): string {
	return wallClockText(ms, zone);
}

/* ── The window sheet ── */

/** now: starts now for `minutes`; once: from start to end; weekly and cron repeat */
export type WindowKind = 'now' | 'once' | 'weekly' | 'cron';

export interface WindowValues {
	name: string;
	/** Targets as typed: device IDs, group names, org:, group:, tag:, site:, or all; commas or lines */
	scope: string;
	note: string;
	kind: WindowKind;
	minutes: number | null;
	/** datetime-local texts in the window's zone */
	start: string;
	end: string;
	days: string[];
	/** HH:MM */
	start_time: string;
	duration_minutes: number | null;
	cron: string;
	time_zone: string;
	grace_minutes: number | null;
}

/** The form for a new window (starts now for an hour) or for one to change */
export function windowValues(
	w: MaintenanceWindow | null,
	serverZone: string,
	now = Date.now()
): WindowValues {
	const zone = w ? w.time_zone || serverZone : serverZone;
	const hour = 3_600_000;
	const nextHour = Math.ceil(now / hour) * hour;
	const kind: WindowKind = !w
		? 'now'
		: w.schedule === 'weekly'
			? 'weekly'
			: w.schedule === 'cron'
				? 'cron'
				: 'once';
	return {
		name: w?.name ?? '',
		scope: w ? scopeTargets(w.scope).join('\n') : '',
		note: w?.note ?? '',
		kind,
		minutes: 60,
		start: zonedLocal(w?.schedule === 'once' && w.starts_at ? w.starts_at : nextHour, zone),
		end: zonedLocal(w?.schedule === 'once' && w.ends_at ? w.ends_at : nextHour + 2 * hour, zone),
		days: w?.schedule === 'weekly' ? [...(w.days ?? [])] : ['sat'],
		start_time: w?.schedule === 'weekly' && w.start_time ? w.start_time : '22:00',
		duration_minutes: w && w.schedule !== 'once' && w.duration_minutes ? w.duration_minutes : 120,
		cron: w?.schedule === 'cron' ? w.cron : '0 22 * * 6',
		time_zone: zone,
		grace_minutes: w ? w.grace_minutes : DEFAULT_GRACE
	};
}

export type WindowField =
	| 'name'
	| 'scope'
	| 'note'
	| 'minutes'
	| 'start'
	| 'end'
	| 'days'
	| 'start_time'
	| 'duration_minutes'
	| 'cron'
	| 'time_zone'
	| 'grace_minutes';

export type WindowCheck = { ok: true; body: WindowBody } | { ok: false; field: WindowField; reason: string };

const whole = (n: number | null): n is number => typeof n === 'number' && Number.isInteger(n);

/**
 * The body to send, or the field to fix with the reason (a string key's
 * last part: "required", "range", "order", "too_long", "invalid").
 * The zone goes as '' when it is the server's, so the window follows it.
 * A fleet task's window keeps its times: only name, note, devices and
 * grace time are sent for it (keepTimes).
 */
export function windowBody(v: WindowValues, opts: { serverZone: string; keepTimes?: boolean }): WindowCheck {
	const fail = (field: WindowField, reason: string): WindowCheck => ({ ok: false, field, reason });
	const name = v.name.trim();
	if (!name) return fail('name', 'required');
	if ([...name].length > MAX_NAME) return fail('name', 'too_long');
	const targets = scopeTargets(v.scope);
	if (!targets.length) return fail('scope', 'required');
	const note = v.note.trim();
	if ([...note].length > MAX_NOTE) return fail('note', 'too_long');
	const grace = v.grace_minutes ?? DEFAULT_GRACE;
	if (!whole(grace) || grace < 0 || grace > MAX_GRACE) return fail('grace_minutes', 'range');
	const zone = v.time_zone.trim();
	if (!knownZone(zone)) return fail('time_zone', 'invalid');
	const body: WindowBody = { name, note, scope: targets.join('\n'), grace_minutes: grace };
	if (opts.keepTimes) return { ok: true, body };
	body.time_zone = zone === opts.serverZone ? '' : zone;
	const zoneOf = zone || opts.serverZone;
	const length = (n: number | null): n is number => whole(n) && n >= 1 && n <= MAX_MINUTES;
	switch (v.kind) {
		case 'now':
			if (!length(v.minutes)) return fail('minutes', 'range');
			body.minutes = v.minutes;
			break;
		case 'once': {
			const start = zonedMs(v.start, zoneOf);
			if (start === null) return fail('start', 'required');
			const end = zonedMs(v.end, zoneOf);
			if (end === null) return fail('end', 'required');
			if (end <= start) return fail('end', 'order');
			if (end - start > MAX_ONCE_MS) return fail('end', 'range');
			Object.assign(body, {
				schedule: 'once',
				starts_at: new Date(start).toISOString(),
				ends_at: new Date(end).toISOString()
			});
			break;
		}
		case 'weekly':
			if (!v.days.length) return fail('days', 'required');
			if (!/^([01]?\d|2[0-3]):[0-5]\d$/.test(v.start_time.trim())) return fail('start_time', 'invalid');
			if (!length(v.duration_minutes)) return fail('duration_minutes', 'range');
			Object.assign(body, {
				schedule: 'weekly',
				days: DAYS.filter((d) => v.days.includes(d)),
				start_time: v.start_time.trim(),
				duration_minutes: v.duration_minutes
			});
			break;
		case 'cron':
			if (v.cron.trim().split(/\s+/).length !== 5) return fail('cron', 'invalid');
			if (!length(v.duration_minutes)) return fail('duration_minutes', 'range');
			Object.assign(body, { schedule: 'cron', cron: v.cron.trim(), duration_minutes: v.duration_minutes });
			break;
	}
	return { ok: true, body };
}

/* ── The device list ── */

/** The window that holds the device now: its own, else a window for the whole server, else null */
export function heldFor(id: string, held: HeldDevices | null): HeldDevice | null {
	if (!held) return null;
	return held.devices[id] ?? held.all ?? null;
}

/** The tooltip of the icon and the banner on the device: which window holds its alerts, until when */
export function heldText(h: HeldDevice, t: T, now = Date.now(), fmt: Fmt = fmtTime): string {
	const time = fmt(h.ends_at, sameDay(now, h.ends_at));
	return h.grace
		? t('maintenance.held_grace', { name: h.window_name, time })
		: t('maintenance.held_until', { name: h.window_name, time });
}

export interface StartValues {
	name: string;
	/** One of START_MINUTES, or 0 for custom */
	preset: number;
	/** The custom length */
	custom: number | null;
	note: string;
}

export type StartCheck =
	{ ok: true; body: WindowBody } | { ok: false; field: 'name' | 'custom' | 'note'; reason: string };

/** The body of Start maintenance from the device list: a window from now for these devices */
export function startBody(ids: readonly string[], v: StartValues): StartCheck {
	const name = v.name.trim();
	if (!name) return { ok: false, field: 'name', reason: 'required' };
	if ([...name].length > MAX_NAME) return { ok: false, field: 'name', reason: 'too_long' };
	const minutes = v.preset || v.custom;
	if (!whole(minutes) || minutes < 1 || minutes > MAX_MINUTES)
		return { ok: false, field: 'custom', reason: 'range' };
	const note = v.note.trim();
	if ([...note].length > MAX_NOTE) return { ok: false, field: 'note', reason: 'too_long' };
	return { ok: true, body: { devices: [...ids], minutes, name, note, source: 'devices' } };
}

/**
 * The message for an error: the translated refusal for the codes the
 * server gives (the unknown targets named, as the server lists them after
 * the colon), else the server's own message, else the fallback.
 */
export function refusalText(err: unknown, t: T, fallback: string): string {
	const e = err && typeof err === 'object' ? (err as { code?: unknown; message?: unknown }) : {};
	const message = typeof e.message === 'string' ? e.message : '';
	switch (e.code) {
		case 'maintenance_scope':
		case 'maintenance_whole_server':
		case 'maintenance_not_running':
			return t(`maintenance.error_${e.code.slice('maintenance_'.length)}`);
		case 'maintenance_unknown_targets': {
			const names = message.includes(':') ? message.slice(message.indexOf(':') + 1).trim() : message;
			return t('maintenance.error_unknown_targets', { names });
		}
		default:
			return message ? `${fallback} ${message}` : fallback;
	}
}
