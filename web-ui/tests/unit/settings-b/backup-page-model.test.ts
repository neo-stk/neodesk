// @vitest-environment node
/**
 * Server › Backups as one settings page: the schedule and "Keep update
 * backups" in one draft saved by one bar, the update backups' "keep all"
 * as a switch instead of 0, a time of day for daily and weekly backups,
 * and the restore as three steps.
 */
import { describe, expect, test } from 'vitest';

import {
	backupErrors,
	backupValues,
	lastBackupProblem,
	nextBackup,
	pruneCount,
	restoreStep,
	savePlan,
	scheduleBody,
	takesTimeOfDay,
	timeOfDayOptions,
	updateKeepFromStored,
	updateKeepToStored,
	withInterval
} from '../../../src/lib/settings-b/backup.ts';

const say = (key: string) => key;

const stored = {
	enabled: true,
	interval_hours: 24,
	retention_count: 14,
	destination_type: 'path' as const,
	destination_path: '/mnt/backups',
	time_of_day: '02:00'
};

describe('keep update backups', () => {
	test('the stored 0 is "keep all", a number is that number', () => {
		expect(updateKeepFromStored(0)).toEqual({ all: true, count: 5 });
		expect(updateKeepFromStored(null)).toEqual({ all: true, count: 5 });
		expect(updateKeepFromStored(12)).toEqual({ all: false, count: 12 });
		expect(updateKeepToStored({ all: true, count: 12 })).toBe(0);
		expect(updateKeepToStored({ all: false, count: 12 })).toBe(12);
	});

	test('a number to keep is 1 to 1000; keep all needs none', () => {
		const v = backupValues(stored, 0);
		expect(backupErrors(v, say)).toEqual({});
		expect(backupErrors({ ...v, updateKeep: { all: false, count: 0 } }, say).updateKeep).toBeTruthy();
		expect(backupErrors({ ...v, updateKeep: { all: false, count: 1001 } }, say).updateKeep).toBeTruthy();
		expect(backupErrors({ ...v, updateKeep: { all: false, count: 2.5 } }, say).updateKeep).toBeTruthy();
		expect(backupErrors({ ...v, updateKeep: { all: true, count: Number.NaN } }, say)).toEqual({});
	});

	test('"Delete older update backups now" deletes what is over the saved number', () => {
		const many = (n: number) => Array.from({ length: n }, () => ({}));
		expect(pruneCount(many(9), { all: false, count: 5 })).toBe(4);
		expect(pruneCount(many(3), { all: false, count: 5 })).toBe(0);
		expect(pruneCount(many(9), { all: true, count: 5 })).toBe(0);
		// one with the last rows of a table stays, among the newest it changes nothing
		expect(pruneCount([...many(6), { holds_lost_rows: true }], { all: false, count: 5 })).toBe(1);
		expect(pruneCount([{ holds_lost_rows: true }, ...many(6)], { all: false, count: 5 })).toBe(2);
	});
});

describe('one draft for the page', () => {
	test('loads the schedule and the update backups count as one set of values', () => {
		expect(backupValues(stored, 3)).toEqual({
			enabled: true,
			interval_hours: 24,
			time_of_day: '02:00',
			retention_count: 14,
			destination_type: 'path',
			destination_path: '/mnt/backups',
			updateKeep: { all: false, count: 3 }
		});
		// Nothing stored yet: off, every 24 hours, no time of day, keep 7, keep all update backups
		expect(backupValues(null, undefined)).toEqual({
			enabled: false,
			interval_hours: 24,
			time_of_day: '',
			retention_count: 7,
			destination_type: 'local',
			destination_path: '',
			updateKeep: { all: true, count: 5 }
		});
	});

	test('saves only what changed: the schedule, the update backups count, or both', () => {
		expect(savePlan(['retention_count'])).toEqual({ schedule: true, updateKeep: false });
		expect(savePlan(['updateKeep'])).toEqual({ schedule: false, updateKeep: true });
		expect(savePlan(['time_of_day', 'updateKeep'])).toEqual({ schedule: true, updateKeep: true });
	});

	test('the schedule body carries the time of day only for whole days', () => {
		const v = backupValues(stored, 0);
		expect(scheduleBody(v)).toEqual({
			enabled: true,
			interval_hours: 24,
			time_of_day: '02:00',
			retention_count: 14,
			destination_type: 'path',
			destination_path: '/mnt/backups'
		});
		expect(scheduleBody({ ...v, interval_hours: 6 }).time_of_day).toBe('');
	});

	test('scheduled backups to keep is 1 to 365; a folder needs its path', () => {
		const v = backupValues(stored, 0);
		expect(backupErrors({ ...v, retention_count: 0 }, say).retention_count).toBeTruthy();
		expect(backupErrors({ ...v, retention_count: 366 }, say).retention_count).toBeTruthy();
		expect(backupErrors({ ...v, retention_count: null }, say).retention_count).toBeTruthy();
		expect(backupErrors({ ...v, destination_path: '  ' }, say).destination_path).toBeTruthy();
		expect(backupErrors({ ...v, destination_type: 'local', destination_path: '' }, say)).toEqual({});
		// A schedule that is off is not checked
		expect(backupErrors({ ...v, enabled: false, retention_count: 0 }, say)).toEqual({});
	});
});

describe('time of day', () => {
	test('only daily and weekly backups have one', () => {
		expect(takesTimeOfDay(24)).toBe(true);
		expect(takesTimeOfDay(168)).toBe(true);
		expect(takesTimeOfDay(6)).toBe(false);
		expect(takesTimeOfDay(1)).toBe(false);
	});

	test('choosing an interval without days clears the time; with days it stays', () => {
		expect(withInterval('02:00', 6)).toEqual({ interval_hours: 6, time_of_day: '' });
		expect(withInterval('02:00', 168)).toEqual({ interval_hours: 168, time_of_day: '02:00' });
	});

	test('every hour of the day, and a stored time that is not on the hour', () => {
		const hours = timeOfDayOptions('');
		expect(hours).toHaveLength(24);
		expect(hours[0]).toBe('00:00');
		expect(hours[2]).toBe('02:00');
		const odd = timeOfDayOptions('02:30');
		expect(odd).toHaveLength(25);
		expect(odd.indexOf('02:30')).toBe(3);
	});

	test('the next backup is the time the server names', () => {
		const now = Date.parse('2026-11-10T10:00:00Z');
		const s = { ...stored, destination_path: '' };
		expect(nextBackup(s, '2026-11-11T02:00:00.000Z', now)).toEqual({
			kind: 'at',
			at: new Date('2026-11-11T02:00:00.000Z')
		});
		expect(nextBackup(s, '2026-11-10T10:00:20.000Z', now)).toEqual({ kind: 'soon' });
		expect(nextBackup({ ...s, enabled: false }, null, now)).toEqual({ kind: 'off' });
		expect(nextBackup(null, null, now)).toEqual({ kind: 'unknown' });
	});
});

describe('restore steps', () => {
	test('choose a file, then what to restore, then confirm', () => {
		expect(restoreStep('', false)).toBe('file');
		expect(restoreStep('invalid', false)).toBe('file');
		expect(restoreStep('archive', false)).toBe('parts');
		expect(restoreStep('json', false)).toBe('parts');
		expect(restoreStep('archive', true)).toBe('confirm');
		// No confirmation without a file the server reads
		expect(restoreStep('invalid', true)).toBe('file');
	});
});

test('the last backup: when it failed or was incomplete, and why', () => {
	const t = (key: string, params?: Record<string, string | number>) =>
		[key, ...Object.values(params ?? {})].join('|');
	const status = { last_attempt_at: '02:00', last_success_at: null, last_file: null, last_error: null };
	const when = (at: string) => `at ${at}`;
	expect(lastBackupProblem(null, t, when)).toBe('');
	expect(lastBackupProblem(status, t, when)).toBe('');
	expect(lastBackupProblem({ ...status, last_error: 'disk full' }, t, when)).toBe(
		'backups_page.last_failed|at 02:00|disk full'
	);
	const missing = [
		{ name: 'peers', reason: 'malformed' },
		{ name: 'chat_messages', reason: 'locked' }
	];
	expect(lastBackupProblem({ ...status, last_error: 'x', last_validation: { missing } }, t, when)).toBe(
		'backups_page.last_incomplete|at 02:00|nav.devices (peers): malformed; chat_messages: locked'
	);
});
