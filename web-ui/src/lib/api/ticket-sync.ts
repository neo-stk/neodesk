/**
 * External ticket sync (console/routes/ticketsync): two-way sync between
 * NeoDesk tickets and external ticket systems such as Zammad. Every admin
 * route needs server.config; secrets come back as MASK.
 */

import * as v from 'valibot';
import { api, Ok, TimeMsOr0, wrapped } from './client.ts';
import { Delivery, MASK } from './integrations.ts';
import { Str } from './lists.ts';

export { MASK };

const enc = encodeURIComponent;
const base = '/api/integrations/ticket-sync';

const Num = v.optional(
	v.pipe(
		v.nullable(v.number()),
		v.transform((n) => n ?? 0)
	),
	0
);

const StrMap = v.optional(
	v.pipe(
		v.nullable(v.record(v.string(), v.string())),
		v.transform((m): Record<string, string> => m ?? {})
	),
	{}
);

const listOf = <S extends v.GenericSchema>(item: S) =>
	v.optional(
		v.pipe(
			v.nullable(v.array(item)),
			v.transform((x) => (x ?? []) as v.InferOutput<S>[])
		),
		[]
	);

export const Mapping = v.looseObject({
	status_to_remote: StrMap,
	status_from_remote: StrMap,
	priority_to_remote: StrMap,
	priority_from_remote: StrMap,
	assignee_map: StrMap,
	match_assignee_by_email: v.optional(v.boolean(), true),
	internal_notes: v.optional(v.string(), 'internal')
});
export type Mapping = v.InferOutput<typeof Mapping>;

export const ConnectorInfo = v.looseObject({
	kind: v.string(),
	label: Str,
	secret_keys: listOf(v.string()),
	default_settings: v.optional(
		v.pipe(
			v.nullable(v.record(v.string(), v.unknown())),
			v.transform((s): Record<string, unknown> => s ?? {})
		),
		{}
	),
	default_mapping: Mapping,
	supports_webhook: v.optional(v.boolean(), false)
});
export type ConnectorInfo = v.InferOutput<typeof ConnectorInfo>;

export const TicketSyncConnection = v.looseObject({
	id: v.string(),
	kind: v.string(),
	name: Str,
	url: Str,
	scope_type: Str,
	scope_id: Str,
	settings: v.optional(
		v.pipe(
			v.nullable(v.record(v.string(), v.unknown())),
			v.transform((s): Record<string, unknown> => s ?? {})
		),
		{}
	),
	mapping: Mapping,
	secrets: StrMap,
	webhook_url: Str,
	webhook_secret: Str,
	enabled: v.optional(v.boolean(), false),
	disabled_reason: Str,
	notice: Str,
	failures: Num,
	last_sync_at: TimeMsOr0,
	last_ok_at: TimeMsOr0,
	last_error: Str,
	last_poll_at: TimeMsOr0,
	created_by: Str,
	created_at: TimeMsOr0,
	updated_at: TimeMsOr0
});
export type TicketSyncConnection = v.InferOutput<typeof TicketSyncConnection>;

export const TestResult = v.looseObject({
	ok: v.optional(v.boolean(), false),
	error: Str,
	user: Str,
	groups: listOf(v.string()),
	group_found: v.optional(v.boolean(), false),
	warning: Str,
	duration_ms: Num
});
export type TestResult = v.InferOutput<typeof TestResult>;

export const DiscoveryOption = v.looseObject({
	id: Str,
	name: Str,
	email: Str
});
export type DiscoveryOption = v.InferOutput<typeof DiscoveryOption>;

export const Discovery = v.looseObject({
	groups: listOf(DiscoveryOption),
	states: listOf(DiscoveryOption),
	priorities: listOf(DiscoveryOption),
	agents: listOf(DiscoveryOption),
	warning: Str
});
export type Discovery = v.InferOutput<typeof Discovery>;

export const PollResult = v.looseObject({
	checked: Num,
	imported: Num,
	updated: Num,
	comments: Num,
	files: Num,
	skipped: Num,
	failed: Num
});
export type PollResult = v.InferOutput<typeof PollResult>;

export const RunResponse = v.looseObject({
	ok: v.optional(v.boolean(), false),
	error: Str,
	result: PollResult
});
export type RunResponse = v.InferOutput<typeof RunResponse>;

export const LogEntry = v.looseObject({
	id: v.string(),
	connection_id: Str,
	direction: Str,
	source: Str,
	action: Str,
	ticket_id: Num,
	remote_id: Str,
	outcome: Str,
	detail: Str,
	at: Str
});
export type LogEntry = v.InferOutput<typeof LogEntry>;

export const ExternalTicketLink = v.looseObject({
	connection_id: Str,
	connection_name: Str,
	kind: Str,
	remote_id: Str,
	remote_number: Str,
	remote_url: Str
});
export type ExternalTicketLink = v.InferOutput<typeof ExternalTicketLink>;

export interface TicketSyncInput {
	kind?: string;
	name?: string;
	url?: string;
	scope_type?: string;
	scope_id?: string;
	settings?: Record<string, unknown>;
	mapping?: Mapping;
	secrets?: Record<string, string>;
	enabled?: boolean;
}

/** Field key from server refusal codes like "invalid_secrets.api_token". */
export function refusedField(code: string | undefined): string | null {
	if (!code || !code.startsWith('invalid_')) return null;
	return code.slice('invalid_'.length) || null;
}

export async function listTicketSyncConnectors(signal?: AbortSignal): Promise<ConnectorInfo[]> {
	const out = await api(wrapped(v.looseObject({ connectors: listOf(ConnectorInfo) })), `${base}/connectors`, {
		signal
	});
	return out.connectors;
}

export async function listTicketSyncConnections(signal?: AbortSignal): Promise<TicketSyncConnection[]> {
	const out = await api(
		wrapped(v.looseObject({ connections: listOf(TicketSyncConnection) })),
		`${base}/connections`,
		{ signal }
	);
	return out.connections;
}

export function getTicketSyncConnection(id: string, signal?: AbortSignal): Promise<TicketSyncConnection> {
	return api(wrapped(TicketSyncConnection), `${base}/connections/${enc(id)}`, { signal });
}

export function createTicketSyncConnection(input: TicketSyncInput): Promise<TicketSyncConnection> {
	return api(wrapped(TicketSyncConnection), `${base}/connections`, { method: 'POST', body: input });
}

export function updateTicketSyncConnection(
	id: string,
	input: TicketSyncInput
): Promise<TicketSyncConnection> {
	return api(wrapped(TicketSyncConnection), `${base}/connections/${enc(id)}`, {
		method: 'PATCH',
		body: input
	});
}

export async function deleteTicketSyncConnection(id: string): Promise<void> {
	await api(Ok, `${base}/connections/${enc(id)}`, { method: 'DELETE' });
}

export function testTicketSyncConnection(id: string): Promise<TestResult> {
	return api(wrapped(TestResult), `${base}/connections/${enc(id)}/test`, { method: 'POST', body: {} });
}

export function discoverTicketSync(id: string): Promise<Discovery> {
	return api(wrapped(Discovery), `${base}/connections/${enc(id)}/discover`, { method: 'POST', body: {} });
}

export function runTicketSync(id: string): Promise<RunResponse> {
	return api(wrapped(RunResponse), `${base}/connections/${enc(id)}/run`, { method: 'POST', body: {} });
}

export async function rotateTicketSyncSecret(id: string): Promise<string> {
	const out = await api(
		wrapped(v.looseObject({ webhook_secret: v.string() })),
		`${base}/connections/${enc(id)}/webhook-secret`,
		{ method: 'POST', body: {} }
	);
	return out.webhook_secret;
}

export async function listTicketSyncDeliveries(id: string, limit = 100): Promise<Delivery[]> {
	const out = await api(
		wrapped(v.looseObject({ deliveries: listOf(Delivery) })),
		`${base}/connections/${enc(id)}/deliveries`,
		{ query: { limit } }
	);
	return out.deliveries;
}

export async function listTicketSyncLog(id: string, limit = 100): Promise<LogEntry[]> {
	const out = await api(
		wrapped(v.looseObject({ entries: listOf(LogEntry) })),
		`${base}/connections/${enc(id)}/log`,
		{ query: { limit } }
	);
	return out.entries;
}

export function pushTicketToSync(id: string, ticketId: number): Promise<ExternalTicketLink> {
	return api(wrapped(ExternalTicketLink), `${base}/connections/${enc(id)}/sync-ticket/${ticketId}`, {
		method: 'POST',
		body: {}
	});
}
