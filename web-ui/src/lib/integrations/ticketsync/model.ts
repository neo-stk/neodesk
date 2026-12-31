/**
 * Pure helpers for Settings › Integrations › Ticket sync: connection
 * state, safe external link checks, mapping defaults and form payloads.
 */

import { MASK, type Mapping, type TicketSyncConnection, type TicketSyncInput } from '#lib/api/ticket-sync.ts';
import type { ScopeType } from '../webhooks.ts';

export const KIND_ZAMMAD = 'zammad';
export const LOCAL_STATUSES = ['open', 'in_progress', 'resolved', 'closed'] as const;
export const LOCAL_PRIORITIES = ['low', 'medium', 'high', 'critical'] as const;
export const INTERNAL_MODES = ['internal', 'off'] as const;

export type ConnectionState = 'on' | 'off' | 'error' | 'failures' | 'gone';

export function connectionState(
	c: Pick<TicketSyncConnection, 'enabled' | 'notice' | 'disabled_reason' | 'last_error'>
): ConnectionState {
	if (!c.enabled) {
		const why = c.notice || c.disabled_reason;
		if (why === 'gone' || why === 'failures') return why;
		return 'off';
	}
	return c.last_error ? 'error' : 'on';
}

export function connectionTone(s: ConnectionState): 'good' | 'neutral' | 'danger' | 'warning' {
	if (s === 'on') return 'good';
	if (s === 'off') return 'neutral';
	if (s === 'error') return 'warning';
	return 'danger';
}

/** Allow only http(s) links for external ticket URLs. */
export function safeExternalUrl(raw: string): string | null {
	const trimmed = raw.trim();
	if (!/^https?:\/\//i.test(trimmed)) return null;
	try {
		const u = new URL(trimmed);
		return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : null;
	} catch {
		return null;
	}
}

export function defaultZammadMapping(): Mapping {
	return {
		status_to_remote: {
			open: 'open',
			in_progress: 'open',
			resolved: 'closed',
			closed: 'closed'
		},
		status_from_remote: {
			new: 'open',
			open: 'open',
			'pending reminder': 'in_progress',
			'pending close': 'resolved',
			closed: 'closed',
			merged: 'closed'
		},
		priority_to_remote: {
			low: '1 low',
			medium: '2 normal',
			high: '3 high',
			critical: '3 high'
		},
		priority_from_remote: {
			'1 low': 'low',
			'2 normal': 'medium',
			'3 high': 'high'
		},
		assignee_map: {},
		match_assignee_by_email: true,
		internal_notes: 'internal'
	};
}

export interface KeyValueRow {
	key: string;
	value: string;
}

export interface TicketSyncFormValues {
	name: string;
	url: string;
	api_token: string;
	tls_verify: boolean;
	enabled: boolean;
	scope_type: ScopeType;
	scope_id: string;
	group: string;
	default_customer: string;
	link_field: string;
	sync_attachments: boolean;
	import_new: boolean;
	poll_interval_seconds: string;
	match_assignee_by_email: boolean;
	internal_notes: string;
	status_to_remote: Record<string, string>;
	priority_to_remote: Record<string, string>;
	status_from_remote: KeyValueRow[];
	priority_from_remote: KeyValueRow[];
	assignee_rows: KeyValueRow[];
}

function recordToRows(rec: Record<string, string> | undefined): KeyValueRow[] {
	return Object.entries(rec ?? {}).map(([key, value]) => ({ key, value }));
}

function rowsToRecord(rows: readonly KeyValueRow[]): Record<string, string> {
	const out: Record<string, string> = {};
	for (const r of rows) {
		const k = r.key.trim();
		const v = r.value.trim();
		if (k && v) out[k] = v;
	}
	return out;
}

function strSetting(settings: Record<string, unknown>, key: string, fallback = ''): string {
	const v = settings[key];
	return typeof v === 'string' ? v : fallback;
}

function boolSetting(settings: Record<string, unknown>, key: string, fallback: boolean): boolean {
	const v = settings[key];
	return typeof v === 'boolean' ? v : fallback;
}

function numSetting(settings: Record<string, unknown>, key: string, fallback: number): number {
	const v = settings[key];
	return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

export function formValuesOf(c: TicketSyncConnection | null): TicketSyncFormValues {
	const m = c?.mapping ?? defaultZammadMapping();
	const s = c?.settings ?? {};
	return {
		name: c?.name ?? '',
		url: c?.url ?? '',
		api_token: c?.secrets?.api_token ? MASK : '',
		tls_verify: boolSetting(s, 'tls_verify', true),
		enabled: c?.enabled ?? true,
		scope_type: (c?.scope_type ?? '') as ScopeType,
		scope_id: c?.scope_id ?? '',
		group: strSetting(s, 'group', 'Users'),
		default_customer: strSetting(s, 'default_customer', ''),
		link_field: strSetting(s, 'link_field', ''),
		sync_attachments: boolSetting(s, 'sync_attachments', true),
		import_new: boolSetting(s, 'import_new', false),
		poll_interval_seconds: String(numSetting(s, 'poll_interval_seconds', 300)),
		match_assignee_by_email: m.match_assignee_by_email ?? true,
		internal_notes: m.internal_notes === 'off' ? 'off' : 'internal',
		status_to_remote: { ...m.status_to_remote },
		priority_to_remote: { ...m.priority_to_remote },
		status_from_remote: recordToRows(m.status_from_remote),
		priority_from_remote: recordToRows(m.priority_from_remote),
		assignee_rows: recordToRows(m.assignee_map)
	};
}

export function buildPayload(v: TicketSyncFormValues, creating: boolean): TicketSyncInput {
	const poll = Number(v.poll_interval_seconds.trim());
	const mapping: Mapping = {
		status_to_remote: Object.fromEntries(
			Object.entries(v.status_to_remote)
				.map(([k, val]) => [k, val.trim()])
				.filter(([, val]) => val !== '')
		),
		status_from_remote: rowsToRecord(v.status_from_remote),
		priority_to_remote: Object.fromEntries(
			Object.entries(v.priority_to_remote)
				.map(([k, val]) => [k, val.trim()])
				.filter(([, val]) => val !== '')
		),
		priority_from_remote: rowsToRecord(v.priority_from_remote),
		assignee_map: rowsToRecord(v.assignee_rows),
		match_assignee_by_email: v.match_assignee_by_email,
		internal_notes: v.internal_notes || 'internal'
	};
	const payload: TicketSyncInput = {
		name: v.name.trim(),
		url: v.url.trim(),
		scope_type: v.scope_type,
		scope_id: v.scope_type ? v.scope_id : '',
		settings: {
			group: v.group.trim(),
			default_customer: v.default_customer.trim(),
			link_field: v.link_field.trim(),
			sync_attachments: v.sync_attachments,
			// Only a connection for everything imports: an imported ticket has no device
			import_new: v.import_new && !v.scope_type,
			poll_interval_seconds: Number.isFinite(poll) ? Math.trunc(poll) : 300,
			tls_verify: v.tls_verify
		},
		mapping,
		secrets: { api_token: v.api_token },
		enabled: v.enabled
	};
	if (creating) payload.kind = KIND_ZAMMAD;
	return payload;
}

/** Whether an interval switches the polls off, so that only webhooks bring changes. */
export function pollsOff(interval: string): boolean {
	return interval.trim() !== '' && Number(interval) === 0;
}

/** Whether the address is one without encryption (http://). */
export function plainHttp(raw: string): boolean {
	return /^http:\/\//i.test(raw.trim());
}

export function urlOrigin(raw: string): string {
	try {
		const u = new URL(raw.trim());
		return u.origin.toLowerCase();
	} catch {
		return '';
	}
}

export function needsNewToken(v: TicketSyncFormValues, stored: TicketSyncConnection | null): boolean {
	if (!stored || !stored.secrets?.api_token) return false;
	if (v.api_token !== MASK) return false;
	const oldVerify = boolSetting(stored.settings, 'tls_verify', true);
	return urlOrigin(v.url) !== urlOrigin(stored.url) || (oldVerify && !v.tls_verify);
}
