/**
 * Settings › Integrations › Webhooks without a DOM: a webhook's state, the
 * event checkboxes in groups, the custom header rows, the sheet's values
 * and checks, the body it sends, and the delivery log's words.
 *
 * Header values come back from the server as MASK. A row that still holds
 * MASK keeps the stored value when it is sent; a row whose name changed
 * is a new header and needs a value of its own. On another server the
 * stored values don't count: every row needs its value again.
 */

import { formatMilliseconds, formatNumber } from '#lib/i18n/format.ts';
import { MASK, type Delivery, type Target, type TargetInput } from '#lib/api/integrations.ts';

export const KIND_WEBHOOK = 'webhook';
export const MAX_HEADERS = 20;
export const MAX_NAME = 80;

/* ── A webhook's state ── */

/** on, off (switched off by a person), or switched off by the server: failures or gone */
export type TargetState = 'on' | 'off' | 'failures' | 'gone';

export function targetState(t: Pick<Target, 'enabled' | 'notice' | 'disabled_reason'>): TargetState {
	if (t.enabled) return 'on';
	const why = t.notice || t.disabled_reason;
	if (why === 'failures' || why === 'gone') return why;
	return 'off';
}

export function stateTone(s: TargetState): 'good' | 'neutral' | 'danger' {
	if (s === 'on') return 'good';
	return s === 'off' ? 'neutral' : 'danger';
}

/** The targets the server switched off, for the notice at the top of the tab */
export function switchedOff<T extends Pick<Target, 'enabled' | 'notice' | 'disabled_reason'>>(
	targets: readonly T[]
): T[] {
	return targets.filter((t) => {
		const s = targetState(t);
		return s === 'failures' || s === 'gone';
	});
}

/** "hooks.example.com:8443" of an address; the address itself when it isn't one */
export function urlHost(url: string): string {
	try {
		const u = new URL(url);
		return u.host || url;
	} catch {
		return url;
	}
}

/* ── Events ── */

export interface EventGroup {
	/** The part before the dot: alert, device, ticket, ... */
	id: string;
	events: string[];
}

/** The events in groups by the part before the dot, in the server's order */
export function groupEvents(types: readonly string[]): EventGroup[] {
	const out: EventGroup[] = [];
	for (const type of types) {
		const id = type.includes('.') ? type.slice(0, type.indexOf('.')) : type;
		let g = out.find((x) => x.id === id);
		if (!g) {
			g = { id, events: [] };
			out.push(g);
		}
		g.events.push(type);
	}
	return out;
}

/** The key of an event's name: "device.id_changed" → "webhooks.event_device_id_changed" */
export function eventKey(type: string): string {
	return `webhooks.event_${type.replace(/[^a-z0-9]+/gi, '_')}`;
}

export function eventGroupKey(id: string): string {
	return `webhooks.group_${id.replace(/[^a-z0-9]+/gi, '_')}`;
}

/** Ticks or unticks every event of a group, keeping the server's order */
export function setGroup(
	selected: readonly string[],
	group: EventGroup,
	on: boolean,
	all: readonly string[]
): string[] {
	const set = new Set(selected);
	for (const e of group.events) {
		if (on) set.add(e);
		else set.delete(e);
	}
	const known = all.filter((e) => set.has(e));
	// An event the server doesn't list any more stays as it was stored
	return [...known, ...selected.filter((e) => !all.includes(e) && set.has(e))];
}

export function toggleEvent(
	selected: readonly string[],
	type: string,
	on: boolean,
	all: readonly string[]
): string[] {
	return setGroup(selected, { id: '', events: [type] }, on, all);
}

/** none, some or all of a group's events ticked */
export function groupState(selected: readonly string[], group: EventGroup): 'none' | 'some' | 'all' {
	const n = group.events.filter((e) => selected.includes(e)).length;
	if (n === 0) return 'none';
	return n === group.events.length ? 'all' : 'some';
}

/* ── Custom headers ── */

export interface HeaderRow {
	name: string;
	value: string;
	/** The name the server has a value for, when the row came from it */
	stored: string;
}

export function headerRows(headers: Readonly<Record<string, string>>): HeaderRow[] {
	return Object.keys(headers)
		.sort((a, b) => a.localeCompare(b))
		.map((name) => ({ name, value: MASK, stored: name }));
}

export type HeaderProblem =
	| 'header_name_missing'
	| 'header_name_invalid'
	| 'header_reserved'
	| 'header_duplicate'
	| 'header_value_missing'
	| 'header_value_invalid'
	| 'too_many';

/** RFC 9110 token characters */
const TOKEN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;
/** Headers the server sets itself or that HTTP owns (integrations/webhook.go reservedHeaders) */
const RESERVED = new Set([
	'host',
	'content-length',
	'content-type',
	'transfer-encoding',
	'connection',
	'te',
	'upgrade',
	'trailer',
	'expect',
	'proxy-authorization',
	'keep-alive',
	'user-agent'
]);

const isEmpty = (r: HeaderRow) => !r.name.trim() && !r.value;

/** A row whose name is not the stored one any more needs its own value */
export function keepsStored(r: HeaderRow): boolean {
	return r.value === MASK && !!r.stored && r.stored.toLowerCase() === r.name.trim().toLowerCase();
}

/** Whether an address leads to the server of the stored one: the same scheme, host and port */
export function sameServer(url: string, stored: string): boolean {
	try {
		return new URL(url.trim()).origin === new URL(stored).origin;
	} catch {
		return false;
	}
}

/**
 * The first row that can't be sent, with what is wrong. moved: the address
 * leads to another server than the stored one.
 */
export function headerProblem(
	rows: readonly HeaderRow[],
	moved = false
): { index: number; problem: HeaderProblem } | null {
	const used = rows.filter((r) => !isEmpty(r));
	const extra = used[MAX_HEADERS];
	if (extra) return { index: rows.indexOf(extra), problem: 'too_many' };
	const seen = new Set<string>();
	for (const [index, r] of rows.entries()) {
		if (isEmpty(r)) continue;
		const name = r.name.trim();
		if (!name) return { index, problem: 'header_name_missing' };
		if (!TOKEN.test(name)) return { index, problem: 'header_name_invalid' };
		const low = name.toLowerCase();
		if (RESERVED.has(low) || low.startsWith('x-neodesk-')) return { index, problem: 'header_reserved' };
		if (seen.has(low)) return { index, problem: 'header_duplicate' };
		seen.add(low);
		if (r.value === MASK && (moved || !keepsStored(r))) return { index, problem: 'header_value_missing' };
		if (!r.value) return { index, problem: 'header_value_missing' };
		if (/[\r\n\0]/.test(r.value)) return { index, problem: 'header_value_invalid' };
	}
	return null;
}

/** The headers as the server takes them: MASK keeps a stored value */
export function headersBody(rows: readonly HeaderRow[]): Record<string, string> {
	const out: Record<string, string> = {};
	for (const r of rows) {
		if (isEmpty(r)) continue;
		out[r.name.trim()] = r.value;
	}
	return out;
}

/* ── The sheet ── */

export type ScopeType = '' | 'organization' | 'device_group';

export interface WebhookValues {
	name: string;
	url: string;
	events: string[];
	scope_type: ScopeType;
	scope_id: string;
	headers: HeaderRow[];
	enabled: boolean;
	/** Send the names of transferred files and their folder (settings.include_file_names) */
	fileNames: boolean;
}

/** The setting that sends file names: off unless set, personal data */
export const FILE_NAMES = 'include_file_names';

export function webhookValues(t: Target | null): WebhookValues {
	if (!t)
		return {
			name: '',
			url: '',
			events: [],
			scope_type: '',
			scope_id: '',
			headers: [],
			enabled: true,
			fileNames: false
		};
	const scope = t.scope_type === 'organization' || t.scope_type === 'device_group' ? t.scope_type : '';
	return {
		name: t.name,
		url: t.url,
		events: [...t.events],
		scope_type: scope,
		scope_id: scope ? t.scope_id : '',
		headers: headerRows(t.headers),
		enabled: t.enabled,
		fileNames: t.settings[FILE_NAMES] === true
	};
}

export type WebhookField = 'name' | 'url' | 'events' | 'scope_id' | 'headers';
export type WebhookProblem =
	'name_missing' | 'name_long' | 'url_missing' | 'url_invalid' | 'events_missing' | 'scope_missing';

/** Whether a changed webhook's address leads to another server than the stored one, '' for a new webhook */
export function hasMoved(v: Pick<WebhookValues, 'url'>, storedUrl: string): boolean {
	return !!storedUrl && isHttpUrl(v.url.trim()) && !sameServer(v.url, storedUrl);
}

/** What is wrong before anything is sent, per field; storedUrl is the address the server has, '' for a new webhook */
export function webhookProblems(
	v: WebhookValues,
	storedUrl = ''
): Partial<Record<WebhookField, WebhookProblem | HeaderProblem>> {
	const out: Partial<Record<WebhookField, WebhookProblem | HeaderProblem>> = {};
	const name = v.name.trim();
	if (!name) out.name = 'name_missing';
	else if ([...name].length > MAX_NAME) out.name = 'name_long';
	const url = v.url.trim();
	if (!url) out.url = 'url_missing';
	else if (!isHttpUrl(url)) out.url = 'url_invalid';
	if (!v.events.length) out.events = 'events_missing';
	if (v.scope_type && !v.scope_id) out.scope_id = 'scope_missing';
	const h = headerProblem(v.headers, hasMoved(v, storedUrl));
	if (h) out.headers = h.problem;
	return out;
}

export function isHttpUrl(raw: string): boolean {
	try {
		const u = new URL(raw);
		return (u.protocol === 'http:' || u.protocol === 'https:') && !!u.hostname;
	} catch {
		return false;
	}
}

/** The body of POST (new) or PATCH (a change) */
export function webhookBody(v: WebhookValues, creating: boolean): TargetInput {
	const body: TargetInput = {
		name: v.name.trim(),
		url: v.url.trim(),
		events: [...v.events],
		scope_type: v.scope_type,
		scope_id: v.scope_type ? v.scope_id : '',
		headers: headersBody(v.headers),
		enabled: v.enabled
	};
	if (creating) body.kind = KIND_WEBHOOK;
	// the server replaces the settings: a change sends them whole
	if (v.fileNames || !creating) body.settings = v.fileNames ? { [FILE_NAMES]: true } : {};
	return body;
}

/** The field a refusal of the server is about: its code is invalid_<field> */
export function refusedField(code: string | null | undefined): WebhookField | null {
	const field = String(code ?? '').replace(/^invalid_/, '');
	if (!code || field === code) return null;
	if (field === 'scope_type') return 'scope_id';
	return (['name', 'url', 'events', 'scope_id', 'headers'] as const).find((f) => f === field) ?? null;
}

/* ── The delivery log ── */

export function deliveryTone(status: string): 'good' | 'waiting' | 'danger' | 'neutral' {
	switch (status) {
		case 'succeeded':
			return 'good';
		case 'pending':
			return 'waiting';
		case 'failed':
			return 'danger';
		default:
			return 'neutral';
	}
}

/** Redeliver is for what ended; a pending one is just sent sooner */
export function mayRedeliver(d: Pick<Delivery, 'status'>): boolean {
	return (
		d.status === 'failed' || d.status === 'succeeded' || d.status === 'cancelled' || d.status === 'pending'
	);
}

/** "340 ms", "1.2 sec": how long a delivery took, in the reader's format */
export function durationText(ms: number): string {
	if (ms < 1000) return formatMilliseconds(Math.max(0, ms));
	return formatNumber(ms / 1000, {
		style: 'unit',
		unit: 'second',
		unitDisplay: 'short',
		maximumFractionDigits: 1
	});
}

/** JSON for the code block: indented, or the text as it came */
export function prettyJson(value: unknown): string {
	if (typeof value === 'string') {
		try {
			return JSON.stringify(JSON.parse(value), null, 2);
		} catch {
			return value;
		}
	}
	return JSON.stringify(value ?? null, null, 2);
}

/** The page of the delivery log a webhook's "Deliveries" opens: the newest first, at most this many */
export const DELIVERY_LIMIT = 50;
