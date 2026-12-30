/**
 * The Fleet page's logic without a DOM (old public/js/fleet.js): tabs in
 * the URL, filters, the compliance summary and score levels, schedule
 * text, and the resource form's address label and example.
 */

import type { ComplianceRow, Resource, Task } from '#lib/api/fleet.ts';
import { parseDate, wallClockInstant, wallClockText } from '#lib/i18n/format.ts';

export const FLEET_TABS = ['resources', 'tasks', 'builder', 'compliance'] as const;
export type FleetTab = (typeof FLEET_TABS)[number];

/**
 * The Tasks tab with the new-task form open and this device as its target:
 * the device list's Create task item links here.
 */
export function newTaskUrl(deviceId: string): string {
	return `/fleet?tab=tasks&task_for=${encodeURIComponent(deviceId)}`;
}

/** The device a new task is for (?task_for=), or '' */
export function taskForFrom(url: { searchParams: { get(name: string): string | null } }): string {
	return (url.searchParams.get('task_for') ?? '').trim();
}

/** The URL without ?task_for=, once the form it asked for is open */
export function withoutTaskFor(url: URL): URL {
	const next = new URL(url);
	next.searchParams.delete('task_for');
	return next;
}

export function tabFrom(param: string | null): FleetTab {
	return (FLEET_TABS as readonly string[]).includes(param ?? '') ? (param as FleetTab) : 'resources';
}

/** The URL for a tab, keeping other parameters (the old page always wrote ?tab=) */
export function urlForTab(url: URL, tab: FleetTab): URL {
	const next = new URL(url);
	next.searchParams.set('tab', tab);
	return next;
}

/* ── Resources ── */

const RES_TYPES = ['printer', 'network_drive', 'dns', 'vpn', 'proxy'];
const SCOPES = ['org', 'group', 'device'];

/** fleet.type_<type> for known types, else null (the raw type is shown) */
export function resourceTypeKey(type: string): string | null {
	return RES_TYPES.includes(type) ? 'fleet.type_' + type : null;
}

/** fleet.scope_<scope>; no scope means the organization */
export function scopeKey(scope: string): string | null {
	if (!scope) return 'fleet.scope_org';
	return SCOPES.includes(scope) ? 'fleet.scope_' + scope : null;
}

export function resourceActive(r: Pick<Resource, 'active'>): boolean {
	return r.active !== false && r.active !== 0 && r.active !== '0' && r.active !== 'false';
}

export function filterResources(list: readonly Resource[], type: string): Resource[] {
	return type ? list.filter((r) => r.type === type) : [...list];
}

/** What the address field is called and an example, per resource type */
export function addressFor(type: string): { labelKey: string; example: string } {
	const examples: Record<string, string> = {
		printer: '\\\\server\\printer',
		network_drive: '\\\\server\\share',
		dns: '8.8.8.8, 1.1.1.1',
		vpn: 'vpn.example.com',
		proxy: 'http://proxy:8080'
	};
	const labelKey =
		type === 'dns' ? 'fleet.address_dns' : type === 'vpn' ? 'fleet.address_vpn' : 'fleet.address';
	return { labelKey, example: examples[type] ?? '' };
}

/* ── Tasks ── */

export function taskType(t: Pick<Task, 'type' | 'task_type'>): string {
	return t.type || t.task_type;
}

/** The devices a task runs on, as entered */
export function taskTargets(t: Pick<Task, 'targets' | 'device_id'>): string {
	return t.targets || t.device_id;
}

/**
 * Whether Retry has something to run again: a failed task with a device
 * that failed or timed out. A device that answered "unsupported" can't do
 * it on a second try either, and the server refuses a retry with only
 * those. Without counts (an older API server) every failed task offers it.
 */
export function canRetry(t: Pick<Task, 'status' | 'counts'>): boolean {
	if (t.status !== 'failed') return false;
	if (!t.counts) return true;
	return (t.counts.failed ?? 0) + (t.counts.timeout ?? 0) > 0;
}

/**
 * Whether the task's last run is still open: it is running, or it waits
 * for its devices (pending after it ran). A task that never ran is
 * pending without a last run.
 */
export function runOpen(t: Pick<Task, 'status' | 'last_run'>): boolean {
	return t.status === 'running' || (t.status === 'pending' && !!t.last_run);
}

/** Run now starts a run only when the last one is done; Cancel stops an open one */
export function canRunNow(t: Pick<Task, 'status' | 'last_run'>): boolean {
	return !runOpen(t);
}

/** Search in the task's name and devices (case-insensitive) */
export function filterTasks(list: readonly Task[], query: string): Task[] {
	const q = query.trim().toLowerCase();
	if (!q) return [...list];
	return list.filter((t) => t.name.toLowerCase().includes(q) || taskTargets(t).toLowerCase().includes(q));
}

export type Schedule =
	| { kind: 'immediate' }
	| { kind: 'cron'; value: string }
	| { kind: 'once'; value: string; date: Date | null };

/** When a task runs: right away, on a cron expression, or once at a time */
export function taskSchedule(t: Pick<Task, 'schedule_type' | 'schedule_value' | 'cron'>): Schedule {
	if (t.schedule_type === 'cron') return { kind: 'cron', value: t.schedule_value || t.cron };
	if (t.schedule_type === 'once') {
		const d = t.schedule_value ? new Date(t.schedule_value) : null;
		return { kind: 'once', value: t.schedule_value, date: d && !Number.isNaN(d.getTime()) ? d : null };
	}
	return { kind: 'immediate' };
}

/** The task form's check: the first missing field and its message key, or null */
export function taskProblem(body: {
	name: string;
	targets: string;
	schedule_type: string;
	schedule_value: string;
}): {
	field: 'name' | 'targets' | 'schedule';
	key: string;
} | null {
	if (!body.name) return { field: 'name', key: 'fleet.name_required' };
	if (!body.targets) return { field: 'targets', key: 'fleet.targets_required' };
	if (body.schedule_type !== 'immediate' && !body.schedule_value)
		return { field: 'schedule', key: 'fleet.schedule_required' };
	return null;
}

/**
 * A date and time field's value ("2026-11-27T14:30"), read on the reader's
 * clock, as the server gets it: that moment in UTC, or the text as it is
 * when it is no time
 */
export function onceToServer(local: string): string {
	const at = wallClockInstant(local);
	return at === null ? local : new Date(at).toISOString();
}

/** A stored time back in a date and time field, on the reader's clock, to the minute ('' when it is no time) */
export function onceToInput(value: string): string {
	const d = parseDate(value);
	return d ? wallClockText(d.getTime()) : '';
}

/** Retries 0-3 and a time limit of 30-3600 s as the server gets them (empty or invalid: 0 and 300, as before) */
export function taskNumbers(
	retries: unknown,
	timeout: unknown
): { retries: number; timeout_seconds: number } {
	return {
		retries: parseInt(String(retries), 10) || 0,
		timeout_seconds: parseInt(String(timeout), 10) || 300
	};
}

const RUN_STATES = ['running', 'success', 'failed', 'timeout', 'unsupported', 'cancelled'];

/**
 * The label of a device's run: a pending run waits for its device. A
 * skipped device was outside the device scope of the task's account (the
 * run's output says why).
 */
export function runStatusKey(status: string): string {
	if (RUN_STATES.includes(status)) return 'fleet.status_' + status;
	if (status === 'skipped') return 'updates.step_skipped';
	return 'fleet.run_waiting';
}

/** The tone of a device's run */
export function runTone(status: string): string {
	if (status === 'timeout') return 'failed';
	if (status === 'unsupported' || status === 'skipped') return 'warning';
	return status || 'pending';
}

/* ── Compliance ── */

const CHECKS = ['firewall', 'disk_encryption', 'os_updates', 'antivirus', 'screen_lock'];

/** fleet.check_<key> for the checks the client knows, else null (the key is shown) */
export function checkKey(key: string): string | null {
	return CHECKS.includes(key) ? 'fleet.check_' + key : null;
}

export function deviceOf(row: Pick<ComplianceRow, 'device_id' | 'id'>): string {
	return row.device_id || row.id;
}

/** A score as a whole percentage 0-100 */
export function score(row: Pick<ComplianceRow, 'score'>): number {
	const n = Number(row.score ?? 0);
	return Math.max(0, Math.min(100, Number.isFinite(n) ? n : 0));
}

/** 80 and more meets the rules, 50 and more is a warning, less is critical */
export function scoreLevel(value: number): 'good' | 'warning' | 'danger' {
	return value >= 80 ? 'good' : value >= 50 ? 'warning' : 'danger';
}

/** A device that was never scanned has no score */
export function scanned(row: Pick<ComplianceRow, 'score'>): boolean {
	return row.score !== null && row.score !== undefined && row.score !== '';
}

/** The summary of the scanned devices; unscanned counts devices never scanned (failed scans are excluded from both) */
export function complianceSummary(list: readonly (Pick<ComplianceRow, 'score'> & { status?: string })[]): {
	count: number;
	compliant: number;
	warning: number;
	critical: number;
	score: number;
	unscanned: number;
} {
	let compliant = 0;
	let warning = 0;
	let critical = 0;
	let total = 0;
	const done = list.filter((d) => d.status !== 'error' && scanned(d));
	for (const d of done) {
		const s = Number(d.score ?? 0) || 0;
		total += s;
		if (s >= 80) compliant++;
		else if (s >= 50) warning++;
		else critical++;
	}
	return {
		count: done.length,
		compliant,
		warning,
		critical,
		score: done.length ? Math.round(total / done.length) : 0,
		unscanned: list.filter((d) => d.status !== 'error' && !scanned(d)).length
	};
}
