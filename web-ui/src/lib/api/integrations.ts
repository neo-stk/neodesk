/**
 * Outgoing integrations (console/routes/integrations): webhooks now, the
 * notification channels later, as "targets" of one kind each, their
 * delivery log, the test button and redelivery. Every route needs
 * server.config. Secrets and header values come back as MASK; sending
 * MASK back keeps the stored value.
 */

import * as v from 'valibot';
import { api, Ok, TimeMsOr0, wrapped } from './client.ts';
import { List, Str } from './lists.ts';

const enc = encodeURIComponent;

/** What the server answers in place of a stored secret; sent back, it keeps the value */
export const MASK = '********';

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

export const Target = v.looseObject({
	id: v.string(),
	kind: v.string(),
	name: Str,
	url: Str,
	events: List(v.string()),
	scope_type: Str,
	scope_id: Str,
	headers: StrMap,
	secret: Str,
	secrets: StrMap,
	settings: v.optional(
		v.pipe(
			v.nullable(v.record(v.string(), v.unknown())),
			v.transform((s): Record<string, unknown> => s ?? {})
		),
		{}
	),
	enabled: v.optional(v.boolean(), false),
	disabled_reason: Str,
	/** Why the server switched the target off: "failures", "gone" or "" */
	notice: Str,
	failures: Num,
	failing_since: TimeMsOr0,
	last_success_at: TimeMsOr0,
	last_failure_at: TimeMsOr0,
	created_by: Str,
	created_at: TimeMsOr0,
	updated_at: TimeMsOr0
});
export type Target = v.InferOutput<typeof Target>;

export const Delivery = v.looseObject({
	id: v.string(),
	target_id: Str,
	event_id: Str,
	event_type: Str,
	/** pending, succeeded, failed or cancelled */
	status: Str,
	attempts: Num,
	next_attempt_at: TimeMsOr0,
	last_status: Num,
	last_error: Str,
	response_excerpt: Str,
	duration_ms: Num,
	created_at: TimeMsOr0,
	updated_at: TimeMsOr0
});
export type Delivery = v.InferOutput<typeof Delivery>;

/** The fields of a new target or a change; what is left out stays as it is */
export interface TargetInput {
	kind?: string;
	name?: string;
	url?: string;
	events?: string[];
	scope_type?: string;
	scope_id?: string;
	headers?: Record<string, string>;
	secret?: string;
	settings?: Record<string, unknown>;
	secrets?: Record<string, string>;
	enabled?: boolean;
}

export async function listEventTypes(signal?: AbortSignal): Promise<string[]> {
	const out = await api(wrapped(v.looseObject({ events: v.array(v.string()) })), '/api/integrations/events', {
		signal
	});
	return out.events;
}

/** Every target, or those of the kinds given */
export async function listTargets(kinds: string[] = [], signal?: AbortSignal): Promise<Target[]> {
	const out = await api(wrapped(v.looseObject({ targets: List(Target) })), '/api/integrations/targets', {
		signal,
		query: kinds.length ? { kind: kinds.join(',') } : undefined
	});
	return out.targets;
}

/** The new target; a webhook's secret is in it this once */
export function createTarget(input: TargetInput): Promise<Target> {
	return api(wrapped(Target), '/api/integrations/targets', { method: 'POST', body: input });
}

export function updateTarget(id: string, input: TargetInput): Promise<Target> {
	return api(wrapped(Target), `/api/integrations/targets/${enc(id)}`, { method: 'PATCH', body: input });
}

export function deleteTarget(id: string) {
	return api(Ok, `/api/integrations/targets/${enc(id)}`, { method: 'DELETE' });
}

/** Sends webhook.test once and answers that delivery */
export function testTarget(id: string): Promise<Delivery> {
	return api(wrapped(Delivery), `/api/integrations/targets/${enc(id)}/test`, { method: 'POST' });
}

/** A new signing secret, shown this once */
export async function rotateSecret(id: string): Promise<string> {
	const out = await api(
		wrapped(v.looseObject({ secret: v.string() })),
		`/api/integrations/targets/${enc(id)}/secret`,
		{ method: 'POST' }
	);
	return out.secret;
}

export async function listDeliveries(id: string, limit = 50, signal?: AbortSignal): Promise<Delivery[]> {
	const out = await api(
		wrapped(v.looseObject({ deliveries: List(Delivery) })),
		`/api/integrations/targets/${enc(id)}/deliveries`,
		{ signal, query: { limit: String(limit) } }
	);
	return out.deliveries;
}

export interface DeliveryDetail {
	delivery: Delivery;
	event: unknown;
	/** The body as the receiver got it; older servers send only the event */
	payload: unknown;
}

export function getDelivery(id: string, signal?: AbortSignal): Promise<DeliveryDetail> {
	return api(
		wrapped(
			v.pipe(
				v.looseObject({
					delivery: Delivery,
					event: v.optional(v.unknown()),
					payload: v.optional(v.unknown())
				}),
				v.transform((o) => ({ delivery: o.delivery, event: o.event ?? null, payload: o.payload ?? null }))
			)
		),
		`/api/integrations/deliveries/${enc(id)}`,
		{ signal }
	);
}

export function redeliver(id: string): Promise<Delivery> {
	return api(wrapped(Delivery), `/api/integrations/deliveries/${enc(id)}/redeliver`, { method: 'POST' });
}
