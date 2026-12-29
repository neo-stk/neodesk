/**
 * Notification channels as recipients (console/routes/integrations, the
 * channels part): the channels by name for the pickers (server.config or
 * org.manage_devices), the channels of each alert rule, and the event
 * subscriptions of the channels (server.config), which the help request
 * and chat settings change one event type at a time. Answers are
 * { success, data }.
 */

import * as v from 'valibot';
import { api, request } from './client.ts';
import { Bool, listIn, Str } from './lists.ts';

const enc = encodeURIComponent;

/** The kinds GET targets lists as channels */
const KINDS = 'slack,teams,discord,ntfy,gotify,pushover';

const Data = <S extends v.GenericSchema>(inner: S) =>
	v.pipe(
		v.unknown(),
		v.transform((o) => (o && typeof o === 'object' && 'data' in o ? (o as { data: unknown }).data : o)),
		inner
	);

const Ids = v.pipe(
	v.optional(v.nullable(v.array(v.union([v.string(), v.number()]))), []),
	v.transform((ids) => (ids ?? []).map(String))
);

export const ChannelName = v.looseObject({
	id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	name: Str,
	kind: Str,
	enabled: Bool,
	/** The organization or device group the channel is limited to, '' for no limit */
	scope_name: v.optional(Str)
});
export type ChannelName = v.InferOutput<typeof ChannelName>;

export async function listChannels(signal?: AbortSignal): Promise<ChannelName[]> {
	return api(Data(listIn(ChannelName, 'channels')), '/api/integrations/channels', { signal });
}

const Outside = v.looseObject({ outside: Ids });

/** How many ids go into one request: the server takes 200, an address at most about 8,000 characters */
const ASK_AT_ONCE = 100;

/** Which of these ids name a channel the account can't pick; the others name none any more */
export async function channelsOutside(ids: readonly string[], signal?: AbortSignal): Promise<string[]> {
	const outside: string[] = [];
	for (let i = 0; i < ids.length; i += ASK_AT_ONCE) {
		const out = await api(Data(Outside), '/api/integrations/channels', {
			query: { picked: ids.slice(i, i + ASK_AT_ONCE).join(',') },
			signal
		});
		outside.push(...out.outside);
	}
	return outside;
}

const RuleMap = v.pipe(
	v.unknown(),
	v.transform((o): Record<string, string[]> => {
		const rules = o && typeof o === 'object' ? (o as { rules?: unknown }).rules : undefined;
		const out: Record<string, string[]> = {};
		if (rules && typeof rules === 'object' && !Array.isArray(rules))
			for (const [id, ids] of Object.entries(rules)) if (Array.isArray(ids)) out[id] = ids.map(String);
		return out;
	})
);

/** The channels of every rule that names any: rule id to channel ids */
export async function allRuleChannels(signal?: AbortSignal): Promise<Record<string, string[]>> {
	return api(Data(RuleMap), '/api/integrations/rule-channels', { signal });
}

const RuleChannels = v.looseObject({ channels: Ids });

export async function getRuleChannels(ruleId: string, signal?: AbortSignal): Promise<string[]> {
	const out = await api(Data(RuleChannels), `/api/integrations/rule-channels/${enc(ruleId)}`, { signal });
	return out.channels;
}

/** Replaces the rule's channels; answers them as stored */
export async function setRuleChannels(ruleId: string, channels: string[]): Promise<string[]> {
	const out = await api(Data(RuleChannels), `/api/integrations/rule-channels/${enc(ruleId)}`, {
		method: 'PUT',
		body: { channels }
	});
	return out.channels;
}

export const ChannelTarget = v.looseObject({
	id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	name: Str,
	kind: Str,
	enabled: Bool,
	events: Ids
});
export type ChannelTarget = v.InferOutput<typeof ChannelTarget>;

/** The channels with the events they subscribe to (server.config) */
export async function listChannelTargets(signal?: AbortSignal): Promise<ChannelTarget[]> {
	return api(Data(listIn(ChannelTarget, 'targets')), '/api/integrations/targets', {
		query: { kind: KINDS },
		signal
	});
}

/** What a channel subscribes to; an empty list is allowed */
export async function setChannelEvents(id: string, events: string[]): Promise<void> {
	await request(`/api/integrations/targets/${enc(id)}`, { method: 'PATCH', body: { events } });
}

/** Sends the patches one after the other; returns the ids that failed with the first error */
export async function patchChannelEvents(
	patches: readonly { id: string; events: string[] }[]
): Promise<{ failed: string[]; error: unknown }> {
	const failed: string[] = [];
	let error: unknown = null;
	for (const p of patches) {
		try {
			await setChannelEvents(p.id, p.events);
		} catch (err) {
			failed.push(p.id);
			error ??= err;
		}
	}
	return { failed, error };
}
