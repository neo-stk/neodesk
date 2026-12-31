/**
 * Network tools without a DOM: which tools and groups a role sees, input
 * checks, and how results are read (certificate days, password strength,
 * DNS records). The page and its tests use these.
 */

import type { DnsRecords } from '#lib/api/toolkit.ts';
import { percent } from '#lib/util/numbers.ts';

export type GroupId = 'network' | 'crypto' | 'encoding' | 'system';
export const GROUPS: readonly GroupId[] = ['network', 'crypto', 'encoding', 'system'];

export type ToolId =
	| 'ping'
	| 'tcp'
	| 'ssl'
	| 'http'
	| 'dns'
	| 'whois'
	| 'speed'
	| 'wol'
	| 'hash'
	| 'password'
	| 'jwt'
	| 'base64'
	| 'urlencode'
	| 'processes'
	| 'disk'
	| 'db'
	| 'docker'
	| 'logs';

export interface ToolDef {
	id: ToolId;
	group: GroupId;
	/** Permission the server checks for it; none: any signed-in user */
	requires?: string;
	/** It asks with POST, which the panel access guard counts as a write */
	posts?: true;
}

/** Every tool in the old order, with the permission its API needs */
export const TOOLS: readonly ToolDef[] = [
	{ id: 'ping', group: 'network', requires: 'device.connect', posts: true },
	{ id: 'tcp', group: 'network', requires: 'device.connect', posts: true },
	{ id: 'ssl', group: 'network', posts: true },
	{ id: 'http', group: 'network', requires: 'device.connect', posts: true },
	{ id: 'dns', group: 'network', requires: 'device.connect', posts: true },
	{ id: 'whois', group: 'network', posts: true },
	{ id: 'speed', group: 'network', requires: 'metrics.view' },
	{ id: 'wol', group: 'network', requires: 'device.connect', posts: true },
	{ id: 'hash', group: 'crypto', posts: true },
	{ id: 'password', group: 'crypto', posts: true },
	{ id: 'jwt', group: 'crypto', posts: true },
	{ id: 'base64', group: 'encoding', posts: true },
	{ id: 'urlencode', group: 'encoding', posts: true },
	{ id: 'processes', group: 'system', requires: 'server.config' },
	{ id: 'disk', group: 'system', requires: 'metrics.view' },
	{ id: 'db', group: 'system', requires: 'server.config' },
	{ id: 'docker', group: 'system', requires: 'server.config' },
	{ id: 'logs', group: 'system', requires: 'server.config' }
];

/** The tools the account may use; with writes refused (its section at read) none that post */
export function visibleTools(can: (permission: string) => boolean, writes = true): ToolDef[] {
	return TOOLS.filter((t) => (!t.requires || can(t.requires)) && (writes || !t.posts));
}

/** Groups that still have a tool, in order */
export function visibleGroups(tools: readonly ToolDef[]): GroupId[] {
	return GROUPS.filter((g) => tools.some((t) => t.group === g));
}

/** The group a URL hash asks for (#crypto), when it is shown; else the first */
export function groupFromHash(hash: string, groups: readonly GroupId[]): GroupId | null {
	const wanted = hash.replace(/^#/, '');
	return (groups as readonly string[]).includes(wanted) ? (wanted as GroupId) : (groups[0] ?? null);
}

/** The HTTP check takes a URL; a bare host gets https:// */
export function withScheme(url: string): string {
	const u = url.trim();
	return /^https?:\/\//i.test(u) ? u : `https://${u}`;
}

/** Certificate days left: expired or a week left is an error, a month a warning */
export function certTone(days: number): 'error' | 'warning' | 'ok' {
	if (days <= 7) return 'error';
	return days <= 30 ? 'warning' : 'ok';
}

/** Password strength from the entropy in bits */
export function strength(entropy: number): { key: 'very_strong' | 'strong' | 'weak'; tone: 'ok' | 'error' } {
	if (entropy >= 128) return { key: 'very_strong', tone: 'ok' };
	if (entropy >= 60) return { key: 'strong', tone: 'ok' };
	return { key: 'weak', tone: 'error' };
}

/** DNS records as rows: A, AAAA, NS, MX, TXT */
export function dnsRows(
	d: DnsRecords,
	mx: (host: string, priority: number) => string,
	mxNull: string
): { type: string; value: string }[] {
	const dns = d.dns ?? {};
	const rows: { type: string; value: string }[] = [];
	for (const v of dns.A ?? []) rows.push({ type: 'A', value: v });
	for (const v of dns.AAAA ?? []) rows.push({ type: 'AAAA', value: v });
	for (const v of dns.NS ?? []) rows.push({ type: 'NS', value: v });
	for (const m of dns.MX ?? [])
		rows.push({ type: 'MX', value: m.exchange ? mx(m.exchange, m.priority ?? 0) : mxNull });
	for (const v of dns.TXT ?? []) rows.push({ type: 'TXT', value: v });
	return rows;
}

/** Disk use in percent (0 when the size is unknown) */
export function diskPercent(used: unknown, total: unknown): number {
	return percent(Number(used) || 0, Number(total)) ?? 0;
}

/** A container is running when Docker says so or its status starts with "Up" */
export function containerRunning(c: { state?: string | null; status?: string | null }): boolean {
	return c.state === 'running' || /^up\b/i.test(c.status ?? '');
}

/** This page's address with the group as its hash (#crypto) */
export function urlWithGroup(href: string, group: GroupId): URL {
	const url = new URL(href);
	url.hash = group;
	return url;
}
