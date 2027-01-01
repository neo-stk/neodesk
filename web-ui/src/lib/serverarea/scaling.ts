/**
 * Relay servers (/scaling) without a DOM: what shows when, the capacity
 * numbers, the advice under them and the connection diagram's addresses.
 * Tests: tests/unit/server/scaling.test.ts.
 */

import { formatBitRate, formatNumber } from '#lib/i18n/format.ts';
import type { Capacity, Relay, Rule } from '#lib/api/scaling.ts';
import type { ConnectionMode } from '#lib/api/settings.ts';
import { tf } from '#lib/i18n/i18n.svelte.ts';
import { filterBy, splitCommas } from '#lib/util/lists.ts';
import { splitHostPort } from '#lib/util/address.ts';

/** ?tab= names the section to scroll to (old links used tabs) */
export const SECTIONS: Record<string, string> = {
	relays: 'panel-relays',
	rules: 'panel-rules',
	capacity: 'panel-capacity'
};

export function sectionFor(tab: string | null | undefined): string | null {
	return (tab && SECTIONS[tab]) || null;
}

export const MATCH_TYPES = ['subnet', 'group', 'tag', 'country', 'device_id'] as const;

/** Show only what applies: no search without relay servers, no rules table or "Add rule" until there is one to point to */
export function availability(
	relays: readonly unknown[] | null,
	rules: readonly unknown[] | null
): { search: boolean; addRule: boolean; foldRules: boolean; capacity: boolean } {
	const none = relays !== null && relays.length === 0;
	return {
		search: relays !== null && relays.length > 0,
		addRule: !none,
		foldRules: none && rules !== null && rules.length === 0,
		capacity: !none
	};
}

export function filterRelays<T extends Pick<Relay, 'name' | 'address' | 'location'>>(
	list: readonly T[],
	query: string
): T[] {
	return filterBy(list, query, (r) => `${r.name} ${r.address} ${r.location}`);
}

/** A rule's kind of match by name; one this console doesn't know as the server sends it */
export const matchLabel = (type: string): string => tf('scaling.match_' + type, type);

export function sortRules<T extends Pick<Rule, 'priority'>>(rules: readonly T[]): T[] {
	return [...rules].sort((a, b) => (a.priority || 0) - (b.priority || 0));
}

export function relayName(relays: readonly Pick<Relay, 'id' | 'name'>[], id: string): string {
	const r = relays.find((x) => x.id === id);
	return r ? r.name || r.id : id || '';
}

export interface Totals {
	devices: number;
	sessions: number;
	bandwidth: number;
}

export function totals(relays: readonly Relay[]): Totals {
	return {
		devices: relays.reduce((s, r) => s + (r.connected_devices || 0), 0),
		sessions: relays.reduce((s, r) => s + (r.active_sessions || 0), 0),
		bandwidth: Math.round(relays.reduce((s, r) => s + (r.bandwidth_bps || 0) / 1e6, 0) * 10) / 10
	};
}

/** The defaults the old page used when the capacity answer was missing */
export function limits(cap: Capacity | null): { devices: number; sessions: number; bandwidth: number } {
	return {
		devices: cap?.max_devices || 500,
		sessions: cap?.max_sessions || 50,
		bandwidth: (cap?.max_bandwidth_bps || 100e6) / 1e6
	};
}

export interface Tier {
	key: string;
	current: number;
	max: number;
	/** The tier's values as text: counts, or a rate given in Mbit/s */
	text: (v: number) => string;
}

export function capacityTiers(relays: readonly Relay[], cap: Capacity | null): Tier[] {
	const tot = totals(relays);
	const lim = limits(cap);
	return [
		{ key: 'scaling.cap_tier_devices', current: tot.devices, max: lim.devices, text: (v) => formatNumber(v) },
		{
			key: 'scaling.cap_tier_sessions',
			current: tot.sessions,
			max: lim.sessions,
			text: (v) => formatNumber(v)
		},
		{
			key: 'scaling.cap_tier_bandwidth',
			current: tot.bandwidth,
			max: lim.bandwidth,
			text: (v) => formatBitRate(v * 1_000_000)
		}
	];
}

/** Advice under the capacity, as keys */
export function recommendations(relays: readonly Relay[]): string[] {
	return relays.length ? [] : ['scaling.rec_no_relays'];
}

/** The sizing guide: rough numbers for common setups */
export const SIZING = [
	{ key: 'scaling.cap_single_sqlite', devices: 200, sessions: 30 },
	{ key: 'scaling.cap_single_pg', devices: 1000, sessions: 50 },
	{ key: 'scaling.cap_master_3', devices: 5000, sessions: 150 },
	{ key: 'scaling.cap_master_10', devices: 20000, sessions: 500 }
] as const;

type DiagramMode = 'direct-first' | 'relay-only';

/**
 * Whether clients go straight to each other first or always through the
 * relay: what the running ID server does, the saved setting when it says
 * nothing
 */
export const diagramModeOf = (mode: Pick<ConnectionMode, 'mode' | 'runtime'> | null): DiagramMode =>
	(mode?.runtime?.always_use_relay ?? mode?.mode === 'relay_only') ? 'relay-only' : 'direct-first';

/**
 * What the connection diagram draws: the ID server hands out RELAY_SERVERS
 * when it is set; otherwise clients use their own relay setting.
 */
export function diagramProps(
	cfg: { server_id: string; relay_server: string },
	mode: Pick<ConnectionMode, 'mode' | 'runtime'> | null
): {
	idServer: string;
	idPort: number;
	relay: string;
	relayPort: number;
	mode: DiagramMode;
} {
	const runtime = mode?.runtime ?? {};
	const relayRaw = splitCommas(runtime.relay_servers)[0] || cfg.relay_server;
	const id = splitHostPort(cfg.server_id, 21116);
	const relay = splitHostPort(relayRaw || cfg.server_id, 21117);
	return {
		idServer: id.host,
		idPort: id.port,
		relay: relay.host,
		relayPort: relay.port,
		mode: diagramModeOf(mode)
	};
}

/** The hint under a rule's value, by kind of match: key and English fallback */
export function matchHint(type: string): [string, string] {
	const hints: Record<string, [string, string]> = {
		subnet: ['scaling.rule_match_value_hint', 'For a subnet, for example 192.168.1.0/24.'],
		group: ['scaling.rule_match_hint_group', 'The name of a device group.'],
		tag: ['scaling.rule_match_hint_tag', 'One tag, as it is set on the devices.'],
		country: ['scaling.rule_match_hint_country', 'The country the devices connect from.'],
		device_id: ['scaling.rule_match_hint_device_id', 'One device ID.']
	};
	return hints[type] ?? ['scaling.rule_match_value_hint', 'For a subnet, for example 192.168.1.0/24.'];
}
