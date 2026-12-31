/**
 * Settings › Integrations › Notification channels without a DOM: the six
 * services and the fields each asks for, the quick picks of events, the
 * sheet's values and checks, and the body it sends.
 *
 * A channel is a target of the integrations API with the service as its
 * kind. What isn't secret (server, topic, priority, language, time zone)
 * goes in `settings`; webhook URLs, tokens and keys go in `secrets`. The
 * server answers stored secrets as MASK: a field that still holds MASK
 * keeps the stored value when it is sent, an empty one removes it.
 */

import { MASK, type Target, type TargetInput } from '#lib/api/integrations.ts';
import { MAX_NAME, type ScopeType } from './webhooks.ts';
import { isHttpUrl } from '#lib/util/address.ts';

export const CHANNEL_KINDS = ['slack', 'teams', 'discord', 'ntfy', 'gotify', 'pushover'] as const;
export type ChannelKind = (typeof CHANNEL_KINDS)[number];

export function isChannelKind(kind: string): kind is ChannelKind {
	return (CHANNEL_KINDS as readonly string[]).includes(kind);
}

/** The services' own names; they are not translated */
export const SERVICE_NAMES: Readonly<Record<ChannelKind, string>> = {
	slack: 'Slack',
	teams: 'Microsoft Teams',
	discord: 'Discord',
	ntfy: 'ntfy',
	gotify: 'Gotify',
	pushover: 'Pushover'
};

export function serviceName(kind: string): string {
	return isChannelKind(kind) ? SERVICE_NAMES[kind] : kind;
}

/* ── The fields of each service ── */

/** Every field a service can ask for; each is a setting or a secret, never both */
export type ChannelFieldKey =
	'webhook_url' | 'server' | 'topic' | 'priority' | 'token' | 'user_key' | 'app_token';

export interface ChannelField {
	key: ChannelFieldKey;
	where: 'settings' | 'secrets';
	/** url: an http(s) address; text: a short word; secret: kept masked; priority: a number from a list */
	type: 'url' | 'text' | 'secret' | 'priority';
	required: boolean;
	/** A secret that is an address: checked like one when it is typed */
	url?: boolean;
	/** The priority's range and the service's default */
	min?: number;
	max?: number;
	default?: number;
}

const WEBHOOK_URL: ChannelField = {
	key: 'webhook_url',
	where: 'secrets',
	type: 'secret',
	required: true,
	url: true
};

export const KIND_FIELDS: Readonly<Record<ChannelKind, readonly ChannelField[]>> = {
	slack: [WEBHOOK_URL],
	teams: [WEBHOOK_URL],
	discord: [WEBHOOK_URL],
	ntfy: [
		{ key: 'server', where: 'settings', type: 'url', required: false },
		{ key: 'topic', where: 'settings', type: 'text', required: true },
		{ key: 'priority', where: 'settings', type: 'priority', required: false, min: 1, max: 5, default: 3 },
		{ key: 'token', where: 'secrets', type: 'secret', required: false }
	],
	gotify: [
		{ key: 'server', where: 'settings', type: 'url', required: true },
		{ key: 'priority', where: 'settings', type: 'priority', required: false, min: 0, max: 10, default: 5 },
		{ key: 'token', where: 'secrets', type: 'secret', required: true }
	],
	pushover: [
		{ key: 'user_key', where: 'secrets', type: 'secret', required: true },
		{ key: 'app_token', where: 'secrets', type: 'secret', required: true },
		{ key: 'priority', where: 'settings', type: 'priority', required: false, min: -2, max: 1, default: 0 }
	]
};

const FIELD_KEYS: readonly ChannelFieldKey[] = [
	'webhook_url',
	'server',
	'topic',
	'priority',
	'token',
	'user_key',
	'app_token'
];

export function fieldsOf(kind: ChannelKind | ''): readonly ChannelField[] {
	return kind ? KIND_FIELDS[kind] : [];
}

/** The numbers a priority list offers, lowest first */
export function priorities(f: ChannelField): number[] {
	const out: number[] = [];
	for (let n = f.min ?? 0; n <= (f.max ?? 0); n++) out.push(n);
	return out;
}

/** ntfy's rule for a topic name */
const TOPIC = /^[-_A-Za-z0-9]{1,64}$/;

/* ── Events ── */

/** What a new channel gets: alerts, help requests and people waiting in chat */
export const DEFAULT_EVENTS: readonly string[] = ['alert.raised', 'help_request.opened', 'chat.waiting'];

export type QuickPickId = 'alerts' | 'help' | 'offline' | 'tickets';

/** The events a quick pick ticks, of those the server lists */
export function quickPickEvents(id: QuickPickId, all: readonly string[]): string[] {
	switch (id) {
		case 'alerts':
			return all.filter((e) => e === 'alert.raised' || e === 'alert.acknowledged');
		case 'help':
			return all.filter((e) => e === 'help_request.opened' || e === 'chat.waiting');
		case 'offline':
			return all.filter((e) => e === 'device.offline');
		case 'tickets':
			return all.filter((e) => e.startsWith('ticket.'));
	}
}

export const QUICK_PICKS: readonly QuickPickId[] = ['alerts', 'help', 'offline', 'tickets'];

/** A quick pick is on when every event of it is ticked (and it has any) */
export function quickPickOn(id: QuickPickId, selected: readonly string[], all: readonly string[]): boolean {
	const evs = quickPickEvents(id, all);
	return evs.length > 0 && evs.every((e) => selected.includes(e));
}

/**
 * One click on a quick pick: ticks all of its events, or unticks them
 * when all were ticked. The list stays in the server's order; events the
 * server doesn't list any more stay as they were.
 */
export function toggleQuickPick(
	id: QuickPickId,
	selected: readonly string[],
	all: readonly string[]
): string[] {
	const evs = quickPickEvents(id, all);
	const on = !quickPickOn(id, selected, all);
	const set = new Set(selected);
	for (const e of evs) {
		if (on) set.add(e);
		else set.delete(e);
	}
	return [...all.filter((e) => set.has(e)), ...selected.filter((e) => !all.includes(e) && set.has(e))];
}

/** "Alert raised, Help request opened and 1 more": the first two names and a count */
export function eventsShort(
	events: readonly string[],
	label: (type: string) => string,
	more: (n: number) => string
): string {
	const shown = events.slice(0, 2).map(label);
	const rest = events.length - shown.length;
	return rest > 0 ? `${shown.join(', ')} ${more(rest)}` : shown.join(', ');
}

/* ── The sheet ── */

export interface ChannelValues {
	kind: ChannelKind | '';
	name: string;
	events: string[];
	scope_type: ScopeType;
	scope_id: string;
	/** A console language code; '' is the server's default language */
	language: string;
	/** An IANA zone name; '' is the server's time zone */
	time_zone: string;
	enabled: boolean;
	webhook_url: string;
	server: string;
	topic: string;
	priority: string;
	token: string;
	user_key: string;
	app_token: string;
}

const str = (v: unknown): string => (v === null || v === undefined ? '' : String(v));

/** The default priority of a service, as the form holds it */
export function defaultPriority(kind: ChannelKind | ''): string {
	const f = fieldsOf(kind).find((x) => x.type === 'priority');
	return f?.default === undefined ? '' : String(f.default);
}

/** The form's values of a channel, or of a new one (events of the defaults the server lists) */
export function channelValues(t: Target | null, all: readonly string[] = DEFAULT_EVENTS): ChannelValues {
	if (!t) {
		return {
			kind: '',
			name: '',
			events: DEFAULT_EVENTS.filter((e) => all.includes(e)),
			scope_type: '',
			scope_id: '',
			language: '',
			time_zone: '',
			enabled: true,
			webhook_url: '',
			server: '',
			topic: '',
			priority: '',
			token: '',
			user_key: '',
			app_token: ''
		};
	}
	const kind = isChannelKind(t.kind) ? t.kind : '';
	const scope = t.scope_type === 'organization' || t.scope_type === 'device_group' ? t.scope_type : '';
	const s = t.settings;
	const out: ChannelValues = {
		kind,
		name: t.name,
		events: [...t.events],
		scope_type: scope,
		scope_id: scope ? t.scope_id : '',
		language: str(s.language),
		time_zone: str(s.time_zone),
		enabled: t.enabled,
		webhook_url: '',
		server: '',
		topic: '',
		priority: '',
		token: '',
		user_key: '',
		app_token: ''
	};
	for (const f of fieldsOf(kind)) {
		// A stored secret comes back as MASK; one the server doesn't name isn't stored
		out[f.key] = f.where === 'secrets' ? str(t.secrets[f.key]) : str(s[f.key]);
	}
	if (out.priority === '') out.priority = defaultPriority(kind);
	return out;
}

/** A new channel's service changed: the priority starts at the new service's default */
export function withKind(v: ChannelValues, kind: ChannelKind): ChannelValues {
	return { ...v, kind, priority: defaultPriority(kind) };
}

export type ChannelFormField =
	'kind' | 'name' | 'events' | 'scope_id' | 'language' | 'time_zone' | ChannelFieldKey;
export type ChannelProblem =
	| 'kind_missing'
	| 'name_missing'
	| 'name_long'
	| 'events_missing'
	| 'scope_missing'
	| 'value_missing'
	| 'url_invalid'
	| 'topic_invalid'
	| 'priority_invalid';

/** What is wrong before anything is sent, per field */
export function channelProblems(v: ChannelValues): Partial<Record<ChannelFormField, ChannelProblem>> {
	const out: Partial<Record<ChannelFormField, ChannelProblem>> = {};
	if (!v.kind) out.kind = 'kind_missing';
	const name = v.name.trim();
	if (!name) out.name = 'name_missing';
	else if ([...name].length > MAX_NAME) out.name = 'name_long';
	// No events is fine: such a channel gets what alert rules and workflow steps send to it by name
	if (v.scope_type && !v.scope_id) out.scope_id = 'scope_missing';
	for (const f of fieldsOf(v.kind)) {
		const raw = f.type === 'secret' ? v[f.key] : v[f.key].trim();
		if (!raw) {
			if (f.required) out[f.key] = 'value_missing';
			continue;
		}
		if (raw === MASK && f.where === 'secrets') continue;
		if ((f.type === 'url' || f.url) && !isHttpUrl(raw.trim())) out[f.key] = 'url_invalid';
		else if (f.key === 'topic' && !TOPIC.test(raw)) out[f.key] = 'topic_invalid';
		else if (f.type === 'priority') {
			const n = Number(raw);
			if (!Number.isInteger(n) || n < (f.min ?? 0) || n > (f.max ?? 0)) out[f.key] = 'priority_invalid';
		}
	}
	return out;
}

/**
 * The body of POST (new) or PATCH (a change). Only the fields of the
 * channel's service go out; a secret still holding MASK keeps the stored
 * value, an empty one removes it.
 */
export function channelBody(v: ChannelValues, creating: boolean): TargetInput {
	const settings: Record<string, unknown> = { language: v.language, time_zone: v.time_zone };
	const secrets: Record<string, string> = {};
	for (const f of fieldsOf(v.kind)) {
		if (f.where === 'secrets') {
			const raw = v[f.key];
			// A secret is sent as typed: no trimming of a token, but no stray spaces around a URL
			secrets[f.key] = raw === MASK ? MASK : f.url ? raw.trim() : raw;
		} else if (f.type === 'priority') {
			const raw = v[f.key].trim();
			settings[f.key] = raw === '' ? (f.default ?? 0) : Number(raw);
		} else {
			// '' is the service's default (ntfy's server)
			settings[f.key] = v[f.key].trim();
		}
	}
	const body: TargetInput = {
		name: v.name.trim(),
		events: [...v.events],
		scope_type: v.scope_type,
		scope_id: v.scope_type ? v.scope_id : '',
		settings,
		secrets,
		enabled: v.enabled
	};
	if (creating) {
		body.kind = v.kind;
		// A new channel has nothing stored a mask could keep
		for (const [k, val] of Object.entries(secrets)) if (val === MASK) secrets[k] = '';
	}
	return body;
}

/**
 * The form field a refusal of the server is about. Its code is
 * invalid_<field>, where field is name, events, scope_type, scope_id,
 * kind, settings.<key> or secrets.<key>.
 */
export function refusedChannelField(code: string | null | undefined): ChannelFormField | null {
	const raw = String(code ?? '');
	if (!raw.startsWith('invalid_')) return null;
	const field = raw.slice('invalid_'.length).replace(/^(settings|secrets)\./, '');
	if (field === 'scope_type') return 'scope_id';
	const known: readonly string[] = [
		'kind',
		'name',
		'events',
		'scope_id',
		'language',
		'time_zone',
		...FIELD_KEYS
	];
	return known.includes(field) ? (field as ChannelFormField) : null;
}
