/**
 * Reports without a DOM: each report type's data as blocks (a sentence,
 * facts, tables) that ReportView draws, the period sentence, the list the
 * CSV export takes, and the trend charts' numbers. Values are text or
 * marks (time, tag, status, mono value, person); nothing here is markup.
 */

import {
	dayKey,
	formatBytes,
	formatDate,
	formatDuration,
	formatNumber,
	formatWeekday
} from '#lib/i18n/format.ts';
import { fieldLabel as keptFieldLabel } from '#lib/devicefields/words.ts';
import { countPerDay } from './dates.ts';
import { pick } from '#lib/util/lists.ts';

type T = (key: string, params?: Record<string, string | number>) => string;

export const REPORT_TYPES = [
	'devices',
	'activity',
	'security',
	'tickets',
	'network',
	'inventory',
	'alerts'
] as const;

/** Saving and deleting a saved report: the server's role check */
export function canManageReports(role: string | null | undefined): boolean {
	return ['admin', 'super_admin', 'global_admin'].includes(String(role ?? ''));
}

export type Cell =
	| { kind: 'text'; text: string }
	| { kind: 'value'; text: string }
	| { kind: 'time'; value: unknown; relative?: boolean }
	| { kind: 'tag'; text: string }
	| { kind: 'status'; tone: string; text: string }
	| { kind: 'user'; text: string }
	| { kind: 'empty' };

export interface TableBlock {
	kind: 'table';
	columns: { label: string; num?: boolean }[];
	rows: Cell[][];
}

export type Block =
	| { kind: 'lead'; text: string }
	| { kind: 'facts'; items: [string, string][] }
	| { kind: 'state'; text: string }
	| { kind: 'note'; text: string; link?: { href: string; text: string } }
	| TableBlock
	| { kind: 'section'; title: string; blocks: Block[] };

const has = (t: T, key: string) => t(key) !== key;

export function humanize(key: string): string {
	const words = String(key).replace(/_/g, ' ').trim();
	return words.charAt(0).toUpperCase() + words.slice(1);
}

export function fieldLabel(key: string, t: T): string {
	return has(t, `reports.field_${key}`) ? t(`reports.field_${key}`) : humanize(key);
}

export function typeLabel(type: string, t: T): string {
	return has(t, `reports.type_${type}`) ? t(`reports.type_${type}`) : humanize(type || '');
}

const levelLabel = (t: T, prefix: string) => (v: string) =>
	has(t, prefix + v) ? t(prefix + v) : humanize(v);

function num(v: unknown): string {
	const n = Number(v);
	if (v === null || v === undefined || v === '' || Number.isNaN(n)) return '';
	return formatNumber(n);
}

function text(v: unknown): Cell {
	if (v === null || v === undefined || v === '' || v === '—') return { kind: 'empty' };
	return { kind: 'text', text: typeof v === 'object' ? JSON.stringify(v) : String(v) };
}

function value(v: unknown): Cell {
	return v === null || v === undefined || v === '' ? { kind: 'empty' } : { kind: 'value', text: String(v) };
}

function duration(seconds: unknown, t: T): string {
	const s = Number(seconds) || 0;
	return s <= 0 ? t('reports.none_time') : formatDuration(s, { largest: 'hour' });
}

const obj = (v: unknown): Record<string, unknown> =>
	v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {};
const arr = (v: unknown): Record<string, unknown>[] => (Array.isArray(v) ? v.map(obj) : []);

function countTable(
	o: unknown,
	nameLabel: string,
	countLabel: string,
	t: T,
	translate?: (v: string) => string
): Block {
	const entries = Object.entries(obj(o))
		.map(([k, v]) => [k, Number(v) || 0] as const)
		.sort((a, b) => b[1] - a[1]);
	if (!entries.length) return { kind: 'state', text: t('reports.no_rows') };
	return {
		kind: 'table',
		columns: [{ label: nameLabel }, { label: countLabel, num: true }],
		rows: entries.map(([k, n]) => [
			text(translate ? translate(k) : k),
			{ kind: 'text', text: formatNumber(n) }
		])
	};
}

function genericTable(rows: Record<string, unknown>[], t: T): Block {
	const first = rows[0];
	if (!first) return { kind: 'state', text: t('reports.no_rows') };
	const cols = Object.keys(first);
	return {
		kind: 'table',
		columns: cols.map((c) => ({ label: fieldLabel(c, t) })),
		rows: rows.map((r) =>
			cols.map((c): Cell => {
				const v = r[c];
				if (v === null || v === undefined || v === '') return { kind: 'empty' };
				if (typeof v === 'object') return { kind: 'text', text: JSON.stringify(v) };
				if (/_at$/.test(c)) return { kind: 'time', value: v, relative: false };
				return { kind: 'text', text: String(v) };
			})
		)
	};
}

const section = (title: string, ...blocks: Block[]): Block => ({ kind: 'section', title, blocks });

/* ── Device fields in the device lists ── */

/** A device field column of a report: data.device_fields */
export interface FieldColumn {
	key: string;
	label: string;
	type: string;
	/** The member of a device row that holds the value */
	column: string;
	/** The field the Devices report groups by */
	group: boolean;
}

export function fieldColumns(d: Record<string, unknown>): FieldColumn[] {
	return arr(d.device_fields)
		.filter((c) => typeof c.key === 'string' && c.key)
		.map((c) => ({
			key: String(c.key),
			label: String(c.label ?? c.key),
			type: String(c.type ?? ''),
			column: typeof c.column === 'string' && c.column ? c.column : `field_${String(c.key)}`,
			group: c.group === true
		}));
}

/**
 * A device field's value as text: several choices joined by "; ", yes/no
 * in words, numbers and dates in the viewer's format. The values of a
 * group come as the server's text ("true", "120", "2026-11-30").
 */
export function fieldValueText(v: unknown, type: string, t: T): string {
	if (v === null || v === undefined || v === '') return '';
	if (Array.isArray(v)) return v.map(String).join('; ');
	if (type === 'yesno' && (v === true || v === 'true')) return t('common.yes');
	if (type === 'yesno' && (v === false || v === 'false')) return t('common.no');
	if (type === 'number' && !Number.isNaN(Number(v))) return formatNumber(Number(v));
	if (type === 'date' && typeof v === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(v)) return formatDay(v);
	return typeof v === 'object' ? JSON.stringify(v) : String(v);
}

function fieldCells(row: Record<string, unknown>, cols: FieldColumn[], t: T): Cell[] {
	return cols.map((c) => text(fieldValueText(row[c.column], c.type, t)));
}

function deviceState(row: Record<string, unknown>, t: T): Cell {
	if (row.banned === true) return { kind: 'status', tone: 'danger', text: t('reports.banned') };
	return row.online === true
		? { kind: 'status', tone: 'good', text: t('reports.online') }
		: { kind: 'status', tone: 'neutral', text: t('reports.offline') };
}

/** The Devices report's device list and its groups, when it shows device fields */
function deviceFieldBlocks(d: Record<string, unknown>, t: T): Block[] {
	if (!Array.isArray(d.devices)) return [];
	const cols = fieldColumns(d);
	const devices = arr(d.devices);
	const out: Block[] = [];
	const by = cols.find((c) => c.group);
	if (by && Array.isArray(d.groups)) {
		const groups = arr(d.groups);
		out.push(
			section(
				t('customfields.report_groups_title', { field: by.label }),
				groups.length
					? {
							kind: 'table',
							columns: [
								{ label: by.label },
								{ label: t('reports.devices'), num: true },
								{ label: t('reports.online'), num: true },
								{ label: t('reports.offline'), num: true },
								{ label: t('reports.banned'), num: true }
							],
							rows: groups.map((g) => [
								g.value === null || g.value === undefined || g.value === ''
									? { kind: 'text', text: t('customfields.report_no_value') }
									: text(fieldValueText(g.value, by.type, t)),
								text(num(g.devices)),
								text(num(g.online)),
								text(num(g.offline)),
								text(num(g.banned))
							])
						}
					: { kind: 'state', text: t('reports.no_rows') }
			)
		);
	}
	out.push(
		section(
			t('customfields.report_devices_title'),
			devices.length
				? {
						kind: 'table',
						columns: [
							{ label: t('reports.device_id') },
							{ label: t('reports.device_name') },
							{ label: t('reports.platform') },
							{ label: t('reports.status') },
							...cols.map((c) => ({ label: c.label, num: c.type === 'number' }))
						],
						rows: devices.map((r) => [
							value(r.id),
							text(r.hostname),
							text(r.platform),
							deviceState(r, t),
							...fieldCells(r, cols, t)
						])
					}
				: { kind: 'state', text: t('reports.no_rows') }
		)
	);
	return out;
}

type Renderer = (d: Record<string, unknown>, t: T, auditHref: string) => Block[];

const RENDERERS: Record<string, Renderer> = {
	devices: (d, t) => [
		{
			kind: 'lead',
			text: t('reports.devices_sentence', {
				total: num(d.total_devices),
				online: num(d.online),
				offline: num(d.offline),
				banned: num(d.banned)
			})
		},
		section(
			t('reports.platforms'),
			countTable(d.platform_distribution, t('reports.platform'), t('reports.devices'), t)
		),
		...deviceFieldBlocks(d, t)
	],
	activity: (d, t) => {
		// Reports saved before a field fix carry *_ms fields
		const ms = (k: string) => (Number(d[k]) ? Number(d[k]) / 1000 : 0);
		const active = d.total_active_seconds ?? ms('total_active_ms');
		const idle = d.total_idle_seconds ?? ms('total_idle_ms');
		const facts: [string, string][] = [];
		if (d.devices_with_activity !== undefined)
			facts.push([t('reports.field_devices_with_activity'), num(d.devices_with_activity)]);
		facts.push([t('reports.field_daily_reports'), num(d.daily_reports ?? d.total_devices_with_activity)]);
		facts.push([t('reports.total_active'), duration(active, t)]);
		facts.push([t('reports.total_idle'), duration(idle, t)]);
		const apps = arr(d.top_applications);
		const category = levelLabel(t, 'activity.category_');
		return [
			{ kind: 'facts', items: facts },
			section(
				t('reports.top_applications'),
				apps.length
					? {
							kind: 'table',
							columns: [
								{ label: t('reports.app') },
								{ label: t('reports.category') },
								{ label: t('reports.time_used'), num: true },
								{ label: t('reports.app_sessions'), num: true },
								{ label: t('reports.devices'), num: true }
							],
							rows: apps.map((a) => [
								text(a.name),
								a.category ? { kind: 'tag', text: category(String(a.category)) } : { kind: 'empty' },
								{
									kind: 'text',
									text: duration(a.total_seconds ?? (Number(a.total_ms) ? Number(a.total_ms) / 1000 : 0), t)
								},
								text(num(a.sessions)),
								text(num(a.devices))
							])
						}
					: { kind: 'state', text: t('reports.no_apps') }
			)
		];
	},
	security: (d, t, auditHref) => {
		const dlp = obj(obj(d.dlp).stats);
		const banned = arr(d.banned_devices);
		const cols = fieldColumns(d);
		const audit = arr(d.recent_audit);
		const dlpEvents = arr(obj(d.dlp).recent_events);
		const out: Block[] = [
			{
				kind: 'facts',
				items: [
					[t('reports.field_dlp_total'), num(dlp.total ?? 0)],
					[t('reports.field_dlp_blocked'), num(dlp.blocked ?? 0)],
					[t('reports.field_dlp_logged'), num(dlp.logged ?? 0)]
				]
			},
			section(
				t('reports.banned_devices'),
				banned.length
					? {
							kind: 'table',
							columns: [
								{ label: t('reports.device_id') },
								{ label: t('reports.device_name') },
								{ label: t('reports.ip_address') },
								{ label: t('reports.ban_reason') },
								...cols.map((c) => ({ label: c.label, num: c.type === 'number' }))
							],
							rows: banned.map((b) => [
								value(b.id),
								text(b.hostname),
								value(b.ip),
								text(b.ban_reason),
								...fieldCells(b, cols, t)
							])
						}
					: { kind: 'state', text: t('reports.no_banned') }
			),
			audit.length
				? section(
						t('reports.recent_audit'),
						{
							kind: 'note',
							text: t('reports.recent_audit_note', {
								shown: formatNumber(audit.length),
								total: formatNumber(Number(d.audit_log_count ?? audit.length))
							}),
							link: { href: auditHref, text: t('reports.open_audit_log') }
						},
						{
							kind: 'table',
							columns: [
								{ label: t('reports.when') },
								{ label: t('reports.who') },
								{ label: t('reports.action') },
								{ label: t('reports.details') }
							],
							rows: audit.map((a) => [
								{ kind: 'time', value: a.created_at, relative: false },
								a.username ? { kind: 'user', text: String(a.username) } : { kind: 'empty' },
								a.action
									? {
											kind: 'tag',
											text: has(t, `audit.action_${String(a.action)}`)
												? t(`audit.action_${String(a.action)}`)
												: humanize(String(a.action))
										}
									: { kind: 'empty' },
								text(a.details)
							])
						}
					)
				: section(t('reports.recent_audit'), { kind: 'state', text: t('reports.no_rows') })
		];
		if (dlpEvents.length) out.push(section(t('reports.dlp_events'), genericTable(dlpEvents, t)));
		return out;
	},
	tickets: (d, t) => {
		const s = obj(d.stats);
		return [
			{
				kind: 'lead',
				text: t('reports.tickets_sentence', {
					total: num(s.total ?? d.total_tickets),
					open: num(s.open ?? 0),
					in_progress: num(s.in_progress ?? 0),
					resolved: num(s.resolved ?? 0),
					closed: num(s.closed ?? 0)
				})
			},
			section(
				t('reports.category_distribution'),
				countTable(
					d.category_distribution,
					t('reports.category'),
					t('reports.tickets'),
					t,
					levelLabel(t, 'tickets.category_')
				)
			),
			section(
				t('reports.priority_distribution'),
				countTable(
					d.priority_distribution,
					t('reports.priority'),
					t('reports.tickets'),
					t,
					levelLabel(t, 'tickets.priority_')
				)
			)
		];
	},
	network: (d, t) => {
		const targets = arr(d.targets);
		const status = (s: string) => (has(t, `network.status_${s}`) ? t(`network.status_${s}`) : humanize(s));
		return [
			{
				kind: 'lead',
				text: t('reports.network_sentence', {
					total: num(d.total_targets),
					up: num(d.up),
					down: num(d.down),
					unknown: num(d.unknown)
				})
			},
			section(
				t('reports.targets_status'),
				targets.length
					? {
							kind: 'table',
							columns: [
								{ label: t('reports.target_name') },
								{ label: t('reports.target_host') },
								{ label: t('reports.check_type') },
								{ label: t('reports.status') },
								{ label: t('reports.response_time'), num: true },
								{ label: t('reports.last_check') }
							],
							rows: targets.map((x) => [
								text(x.name),
								value(x.host),
								x.check_type ? { kind: 'tag', text: String(x.check_type) } : { kind: 'empty' },
								x.last_status
									? {
											kind: 'status',
											tone: x.last_status === 'up' ? 'good' : String(x.last_status),
											text: status(String(x.last_status))
										}
									: { kind: 'empty' },
								x.last_rtt_ms !== null && x.last_rtt_ms !== undefined
									? { kind: 'text', text: t('reports.ms', { ms: num(x.last_rtt_ms) }) }
									: { kind: 'empty' },
								{ kind: 'time', value: x.last_check_at }
							])
						}
					: { kind: 'state', text: t('reports.no_targets') }
			)
		];
	},
	inventory: (d, t) => {
		const avg = Number(d.avg_ram_bytes) || 0;
		return [
			{
				kind: 'facts',
				items: [
					[t('reports.field_total_inventoried'), num(d.total_inventoried)],
					[
						t('reports.avg_ram'),
						// The average memory in bytes
						avg ? formatBytes(avg) : ''
					]
				]
			},
			section(
				t('reports.os_distribution'),
				countTable(d.os_distribution, t('reports.operating_system'), t('reports.devices'), t)
			)
		];
	},
	alerts: (d, t) => {
		const facts: [string, string][] = [
			[t('reports.field_total_rules'), num(d.total_rules)],
			[t('reports.field_active_rules'), num(d.active_rules)],
			[t('reports.field_total_alerts'), num(d.total_alerts)]
		];
		// Alerts a maintenance window held or quiet hours kept back, counted apart
		if (d.held_alerts !== undefined) facts.push([t('maintenance.col_held'), num(d.held_alerts)]);
		if (d.quiet_alerts !== undefined) facts.push([t('maintenance.quiet_badge'), num(d.quiet_alerts)]);
		return [
			{ kind: 'facts', items: facts },
			section(
				t('reports.alerts_per_rule'),
				countTable(d.alerts_per_rule, t('reports.rule'), t('reports.alerts'), t)
			),
			section(t('reports.recent_alerts'), alertTable(arr(d.recent_alerts), t))
		];
	}
};

/** The recent alerts: the alert's columns, and after its severity a status
 *  naming the maintenance window that held an alert or its quiet hours, as
 *  Automation marks them */
function alertTable(rows: Record<string, unknown>[], t: T): Block {
	const marks = ['held_by', 'held_window_id', 'quiet'];
	const marked = rows.some((r) => r.held_by !== undefined || r.quiet !== undefined);
	const plain = rows.map((r) => Object.fromEntries(Object.entries(r).filter(([k]) => !marks.includes(k))));
	const table = genericTable(plain, t);
	if (!marked || table.kind !== 'table') return table;
	const keys = Object.keys(plain[0] ?? {});
	const at = keys.includes('severity') ? keys.indexOf('severity') + 1 : keys.length;
	const status = (r: Record<string, unknown>): Cell => {
		if (r.held_by !== undefined)
			return { kind: 'tag', text: t('maintenance.held_by', { name: String(r.held_by ?? '') }) };
		if (r.quiet) return { kind: 'tag', text: t('maintenance.quiet_badge') };
		return { kind: 'empty' };
	};
	return {
		...table,
		columns: [...table.columns.slice(0, at), { label: t('reports.status') }, ...table.columns.slice(at)],
		rows: table.rows.map((cells, i) => [...cells.slice(0, at), status(rows[i] ?? {}), ...cells.slice(at)])
	};
}

/** Any other report: its scalars as facts, lists as tables, objects as facts */
export function genericBlocks(data: Record<string, unknown>, t: T): Block[] {
	const facts: [string, string][] = [];
	const blocks: Block[] = [];
	for (const [k, v] of Object.entries(data)) {
		if (v === null || v === undefined) continue;
		if (Array.isArray(v)) {
			blocks.push(
				section(
					fieldLabel(k, t),
					v.length && typeof v[0] === 'object'
						? genericTable(arr(v), t)
						: { kind: 'lead', text: v.join(', ') || '-' }
				)
			);
		} else if (typeof v === 'object') {
			blocks.push(
				section(fieldLabel(k, t), {
					kind: 'facts',
					items: Object.entries(v as Record<string, unknown>).map(([sk, sv]) => [
						fieldLabel(sk, t),
						typeof sv === 'object' ? JSON.stringify(sv) : String(sv)
					])
				})
			);
		} else {
			facts.push([fieldLabel(k, t), String(v)]);
		}
	}
	return facts.length ? [{ kind: 'facts', items: facts }, ...blocks] : blocks;
}

/** A report's data as blocks; a known type that can't read its data falls back to the generic view */
export function reportBlocks(type: string, data: Record<string, unknown>, t: T, auditHref: string): Block[] {
	const render = RENDERERS[type];
	if (!render) return genericBlocks(data, t);
	try {
		return render(data, t, auditHref);
	} catch {
		return genericBlocks(data, t);
	}
}

/** The list the CSV export flattens: the report's main table, as the server's scheduled mails pick it */
export function csvSection(data: Record<string, unknown>): string | undefined {
	return ['top_applications', 'targets', 'banned_devices', 'recent_alerts', 'devices'].find(
		(k) => Array.isArray(data[k]) && (data[k] as unknown[]).length
	);
}

/** The day of a range's end as it was typed ("2026-11-09", or the day part of a time) */
function formatDay(v: unknown): string {
	const text = String(v);
	return formatDate(text.slice(0, 10), { empty: text });
}

/** "Period: 1 Nov 2026 to 9 Nov 2026", "Period: all dates" */
export function periodText(filters: Record<string, unknown> | undefined, t: T): string {
	const from = filters?.from ? formatDay(filters.from) : '';
	const to = filters?.to ? formatDay(filters.to) : '';
	if (from && to) return t('reports.period_from_to', { from, to });
	if (from) return t('reports.period_since', { from });
	if (to) return t('reports.period_until', { to });
	return t('reports.period_all');
}

/**
 * The filters the API gets for the two date fields ("to" covers the whole
 * day), and the device field columns and grouping when there are any
 */
export function reportFilters(
	from: string,
	to: string,
	fields: readonly string[] = [],
	groupBy = ''
): { from?: string; to?: string; fields?: string[]; group_by?: string } {
	return {
		...(from ? { from } : {}),
		...(to ? { to: `${to}T23:59:59.999Z` } : {}),
		...(fields.length ? { fields: [...fields] } : {}),
		...(groupBy ? { group_by: groupBy } : {})
	};
}

/** The device fields to pick from: one entry per key, named by its first field (a kept Wazuh field in the reader's language) */
export function fieldOptions(
	fields: readonly { key: string; label: string; kept_by?: string }[]
): { value: string; label: string }[] {
	const seen = new Set<string>();
	const out: { value: string; label: string }[] = [];
	for (const f of fields) {
		if (seen.has(f.key)) continue;
		seen.add(f.key);
		out.push({ value: f.key, label: keptFieldLabel(f) || f.key });
	}
	return out;
}

/** The device fields of a report's filters: the keys of the columns and the grouping */
export function savedFieldChoice(filters: Record<string, unknown> | undefined): {
	fields: string[];
	groupBy: string;
} {
	const list = Array.isArray(filters?.fields)
		? filters.fields.filter((k): k is string => typeof k === 'string')
		: [];
	return { fields: list, groupBy: typeof filters?.group_by === 'string' ? filters.group_by : '' };
}

/* ── Schedules ── */

export const SCHEDULE_FREQUENCIES = ['daily', 'weekly', 'monthly'] as const;

/** What the Schedule form holds */
export interface ScheduleValues {
	enabled: boolean;
	frequency: string;
	/** 0 (Sunday) to 6 */
	weekday: number;
	/** 1 to 31 */
	day: number;
	/** "HH:MM" */
	time: string;
	users: string[];
	emails: string[];
	format: string;
	/** Device field columns and the field to group by, for a report that lists devices */
	fields: string[];
	groupBy: string;
}

interface StoredSchedule {
	enabled: boolean;
	frequency: string;
	weekday: number;
	day: number;
	time_of_day: string;
	recipients: readonly { user?: string | undefined; email?: string | undefined }[];
	format: string;
	fields?: readonly string[] | undefined;
	group_by?: string | undefined;
}

function knownFrequency(frequency: string): string {
	return pick(frequency, SCHEDULE_FREQUENCIES, 'monthly');
}

/**
 * The form of a stored schedule; without one, a new schedule: on, on the
 * 1st of every month at 08:00, with the device fields of the saved report
 */
export function scheduleValues(
	stored: StoredSchedule | null | undefined,
	fields: { fields: string[]; groupBy: string } = { fields: [], groupBy: '' }
): ScheduleValues {
	if (!stored) {
		return {
			enabled: true,
			frequency: 'monthly',
			weekday: 1,
			day: 1,
			time: '08:00',
			users: [],
			emails: [],
			format: 'csv',
			fields: [...fields.fields],
			groupBy: fields.groupBy
		};
	}
	return {
		enabled: stored.enabled,
		frequency: knownFrequency(stored.frequency),
		weekday: stored.weekday,
		day: stored.day,
		time: stored.time_of_day,
		users: stored.recipients.flatMap((r) => (r.user ? [r.user] : [])),
		emails: stored.recipients.flatMap((r) => (!r.user && r.email ? [r.email] : [])),
		format: stored.format || 'csv',
		fields: [...(stored.fields ?? [])],
		groupBy: stored.group_by ?? ''
	};
}

const SCHEDULE_ADDRESS = /^[^\s@<>,;:"()[\]\\]+@[^\s@<>,;:"()[\]\\]+\.[^\s@<>,;:"()[\]\\.]+$/;
const SCHEDULE_CLOCK = /^([01][0-9]|2[0-3]):[0-5][0-9]$/;

/** What is wrong with one address of a schedule ('' when nothing) */
export function scheduleAddressProblem(raw: string, t: T): string {
	const v = raw.trim();
	return !v || SCHEDULE_ADDRESS.test(v) ? '' : t('reports.schedule_email_invalid');
}

/** What keeps a schedule from being saved, by field */
export function scheduleErrors(v: ScheduleValues, t: T): { time?: string; recipients?: string } {
	const out: { time?: string; recipients?: string } = {};
	if (!SCHEDULE_CLOCK.test(v.time)) out.time = t('reports.schedule_time_invalid');
	if (v.emails.some((e) => scheduleAddressProblem(e, t))) {
		out.recipients = t('reports.schedule_email_invalid');
	} else if (!v.users.length && !v.emails.some((e) => e.trim())) {
		out.recipients = t('reports.schedule_recipients_required');
	}
	return out;
}

/** The body of a save: the day only of the frequency that has one, each recipient once */
export function scheduleBody(v: ScheduleValues) {
	const recipients: { user?: string; email?: string }[] = [
		...[...new Set(v.users)].map((user) => ({ user })),
		...[...new Set(v.emails.map((e) => e.trim()).filter(Boolean))].map((email) => ({ email }))
	];
	return {
		enabled: v.enabled,
		frequency: v.frequency,
		...(v.frequency === 'weekly' ? { weekday: v.weekday } : {}),
		...(v.frequency === 'monthly' ? { day: v.day } : {}),
		time_of_day: v.time,
		recipients,
		format: v.format,
		...(v.fields.length ? { fields: [...v.fields] } : {}),
		...(v.groupBy ? { group_by: v.groupBy } : {})
	};
}

/** The days of the week by their names in the reader's Formats, Monday first */
export function weekdayOptions(): { value: number; label: string }[] {
	return [1, 2, 3, 4, 5, 6, 0].map((value) => ({ value, label: formatWeekday(value) }));
}

/** The sentence about what each mail covers */
export function schedulePeriodText(frequency: string, t: T): string {
	return t(`reports.schedule_period_${knownFrequency(frequency)}`);
}

/** Why the server turned a schedule off, as a sentence ('' when it did not) */
export function scheduleStoppedText(stopped: string, owner: string, t: T): string {
	if (!['owner_missing', 'owner_disabled', 'owner_no_access'].includes(stopped)) return '';
	return t(`reports.schedule_stopped_${stopped}`, { user: owner });
}

/* ── Trends ── */

export interface SessionTrend {
	perDay: number[];
	total: number;
	peak: number;
	avgMinutes: number | null;
}

export function sessionTrend(
	sessions: readonly { start: number; end: number | null }[],
	days: readonly Date[]
): SessionTrend {
	const keys = days.map((d) => dayKey(d));
	const perDay = countPerDay(
		sessions.map((s) => s.start),
		days
	);
	let durTotal = 0;
	let durCount = 0;
	for (const s of sessions) {
		if (!keys.includes(dayKey(s.start))) continue;
		if (s.end && s.end > s.start) {
			durTotal += s.end - s.start;
			durCount++;
		}
	}
	const total = perDay.reduce((a, b) => a + b, 0);
	return {
		perDay,
		total,
		peak: perDay.indexOf(Math.max(...perDay)),
		avgMinutes: durCount ? Math.round(durTotal / durCount / 60000) : null
	};
}

export interface HelpTrend {
	opened: number[];
	resolved: number[];
	stillOpen: number;
}

/**
 * A help request counts as resolved on the day it was resolved: its last
 * change, as only a change of status changes it
 */
export function helpTrend(
	help: readonly { created: number; updated: number | null; status: string }[],
	days: readonly Date[]
): HelpTrend {
	const opened = countPerDay(
		help.map((r) => r.created),
		days
	);
	const done = help.filter((r) => /resolved|closed/i.test(r.status));
	const resolved = countPerDay(
		done.map((r) => r.updated),
		days
	);
	return { opened, resolved, stillOpen: help.length - done.length };
}

/** "Saved by {user} on {date}" split around the date, so the date can be a <time> */
export function savedByParts(user: string, t: T): [string, string] {
	const parts = t('reports.saved_by', { user, date: '\u0000' }).split('\u0000');
	return [parts[0] ?? '', parts[1] ?? ''];
}
