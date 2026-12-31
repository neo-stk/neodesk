/**
 * Notification channels as recipients, without a DOM: the service names,
 * the mail addresses of an alert rule (checked as the server checks them,
 * mail.PlainAddressList), channel ids kept as text (a workflow step stores
 * them joined with commas), the picker's list with channels that are gone,
 * and the event subscriptions the help request and chat settings change.
 */

import type { ChannelName, ChannelTarget } from '#lib/api/channels.ts';

/** The kinds of channels and their services' names; names of services are not translated */
export const SERVICE_NAMES: Readonly<Record<string, string>> = {
	slack: 'Slack',
	teams: 'Microsoft Teams',
	discord: 'Discord',
	ntfy: 'ntfy',
	gotify: 'Gotify',
	pushover: 'Pushover'
};

export const CHANNEL_KINDS = Object.keys(SERVICE_NAMES);

export function serviceName(kind: string): string {
	return SERVICE_NAMES[kind] ?? kind;
}

/* ── Mail addresses ── */

const ATEXT = /^[A-Za-z0-9!#$%&'*+\-/=?^_`{|}~]+$/;
const LABEL = /^[A-Za-z0-9-]+$/;

/**
 * One plain address local@domain, as mail.PlainAddressList takes it: a
 * dot-atom local part of at most 64 characters, a domain of ASCII labels
 * joined by dots whose last label has a letter and is no hex number, at
 * most 254 characters in all.
 */
export function isPlainAddress(s: string): boolean {
	const at = s.lastIndexOf('@');
	if (at < 1 || s.length > 254) return false;
	const local = s.slice(0, at);
	const domain = s.slice(at + 1);
	if (local.length > 64 || !local.split('.').every((p) => p !== '' && ATEXT.test(p))) return false;
	if (domain === '' || domain.length > 253) return false;
	const labels = domain.split('.');
	for (const l of labels) {
		if (l === '' || l.length > 63 || l.startsWith('-') || l.endsWith('-') || !LABEL.test(l)) return false;
	}
	const last = (labels[labels.length - 1] ?? '').toLowerCase();
	if (last.startsWith('0x') && /^[0-9a-f]*$/.test(last.slice(2))) return false;
	return /[a-z]/.test(last);
}

/** The entries of the field: split at commas and line breaks, spaces and tabs around each dropped, empty ones and repeats left out */
export function parseAddresses(text: string): string[] {
	const out: string[] = [];
	const seen = new Set<string>();
	for (const raw of text.split(/[,\r\n]/)) {
		const entry = raw.replace(/^[ \t]+|[ \t]+$/g, '');
		if (!entry || seen.has(entry.toLowerCase())) continue;
		seen.add(entry.toLowerCase());
		out.push(entry);
	}
	return out;
}

export type AddressCheck = { ok: true; value: string } | { ok: false; address: string };

/** The field's text as the rule's notify_emails ("a@x.de, b@y.de"), or the first entry that is no plain address */
export function checkAddresses(text: string): AddressCheck {
	const list = parseAddresses(text);
	const bad = list.find((a) => !isPlainAddress(a));
	return bad === undefined ? { ok: true, value: list.join(', ') } : { ok: false, address: bad };
}

/* ── Channel ids ── */

/** Ids as a step stores them: "a,b"; blanks and repeats left out */
export function joinIds(ids: readonly string[]): string {
	return splitIds(ids.join(',')).join(',');
}

export function splitIds(raw: string | null | undefined): string[] {
	const out: string[] = [];
	for (const part of (raw ?? '').split(',')) {
		const id = part.trim();
		if (id && !out.includes(id)) out.push(id);
	}
	return out;
}

/** Whether two picks name the same channels, in any order */
export function sameIds(a: readonly string[], b: readonly string[]): boolean {
	const x = new Set(a);
	const y = new Set(b);
	return x.size === y.size && [...x].every((id) => y.has(id));
}

export interface PickerEntry {
	id: string;
	/** The channel's name; '' for one that is gone */
	name: string;
	kind: string;
	enabled: boolean;
	/** The organization or device group it is limited to; '' for no limit */
	limitedTo: string;
	/** Picked, but no channel has this id any more */
	deleted: boolean;
	/** Picked, but limited to devices the account doesn't reach */
	outside: boolean;
}

/** The picked ids the list has no channel for */
export function unnamed(channels: readonly ChannelName[], picked: readonly string[]): string[] {
	return picked.filter((id) => !channels.some((c) => c.id === id));
}

/**
 * The channels to offer, by name, then the picked ids the list has no
 * channel for: `outside` names the ones that exist, the others are gone
 */
export function pickerEntries(
	channels: readonly ChannelName[],
	picked: readonly string[],
	outside: readonly string[] = []
): PickerEntry[] {
	return [
		...channels.map((c) => ({
			id: c.id,
			name: c.name,
			kind: c.kind,
			enabled: c.enabled,
			limitedTo: c.scope_name ?? '',
			deleted: false,
			outside: false
		})),
		...unnamed(channels, picked).map((id) => ({
			id,
			name: '',
			kind: '',
			enabled: false,
			limitedTo: '',
			deleted: !outside.includes(id),
			outside: outside.includes(id)
		}))
	];
}

/* ── Subscriptions (help requests, chat) ── */

/** The channels whose events contain `type` */
export function subscribed(targets: readonly ChannelTarget[], type: string): string[] {
	return targets.filter((t) => t.events.includes(type)).map((t) => t.id);
}

/**
 * The events to send for each channel whose tick for `type` changed: its
 * events with just that type added or taken out, the others as they are.
 */
export function eventPatches(
	targets: readonly ChannelTarget[],
	type: string,
	picked: readonly string[]
): { id: string; events: string[] }[] {
	const want = new Set(picked);
	const out: { id: string; events: string[] }[] = [];
	for (const t of targets) {
		const has = t.events.includes(type);
		if (has === want.has(t.id)) continue;
		out.push({ id: t.id, events: has ? t.events.filter((e) => e !== type) : [...t.events, type] });
	}
	return out;
}

/* ── The rules list ── */

/**
 * The recipients of a rule in short: "2 addresses, Ops (Slack)"; '' for
 * none. `words` gives the translated parts.
 */
export function recipientSummary(
	notifyEmails: string,
	channelIds: readonly string[],
	channels: readonly ChannelName[],
	words: { addresses: (count: number) => string; deleted: string; outside: string },
	outside: readonly string[] = []
): string {
	const parts: string[] = [];
	const count = parseAddresses(notifyEmails).length;
	if (count) parts.push(words.addresses(count));
	for (const id of channelIds) {
		const c = channels.find((x) => x.id === id);
		parts.push(
			c ? `${c.name} (${serviceName(c.kind)})` : outside.includes(id) ? words.outside : words.deleted
		);
	}
	return parts.join(', ');
}
