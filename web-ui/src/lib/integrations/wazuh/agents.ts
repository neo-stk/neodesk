import {
	agentStates,
	type AgentCoverage,
	type AgentFilters,
	type Connection,
	type DeviceCoverage,
	listConnections,
	type SuggestionOutcome,
	type SuggestionPair
} from '#lib/api/wazuh.ts';
import type { ImportedAlert } from '#lib/api/wazuh-alerts.ts';

export const agentPageSize = 50;

export function agentSyncOn(connection: Pick<Connection, 'enabled' | 'orphaned' | 'sync'>): boolean {
	return connection.enabled && !connection.orphaned && connection.sync.agents;
}

export async function activeAgentConnections(signal?: AbortSignal): Promise<Connection[]> {
	const { connections } = await listConnections(signal);
	return connections
		.filter(agentSyncOn)
		.sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id));
}

export function coverageConnection(
	connections: readonly Connection[],
	selected: unknown
): Connection | undefined {
	return typeof selected === 'string' && selected
		? connections.find((connection) => connection.id === selected)
		: connections[0];
}

export const coverageFilters = {
	linked: { linked: 'yes' },
	unlinked: { linked: 'no' },
	disconnected: { status: 'disconnected' },
	outdated: { outdated: 'yes' },
	never_connected: { status: 'never_connected' }
} as const satisfies Record<string, AgentFilters>;

export function agentFilters(params: Pick<URLSearchParams, 'get'>): AgentFilters {
	const linked = params.get('linked');
	const outdated = params.get('outdated');
	const gone = params.get('gone');
	const statuses = new Set(params.get('status')?.split(','));
	const search = new TextDecoder()
		.decode(new TextEncoder().encode(params.get('search')?.trim() ?? '').slice(0, 200))
		.replace(/\uFFFD$/, '');
	return {
		status: agentStates.filter((status) => statuses.has(status)).join(',') || undefined,
		linked: linked === 'yes' || linked === 'no' ? linked : undefined,
		outdated: outdated === 'yes' || outdated === 'no' ? outdated : undefined,
		gone: gone === 'yes' || gone === 'all' ? gone : undefined,
		search: search || undefined
	};
}

export function agentsHref(id = '', params: Record<string, string> = {}): string {
	const query = new URLSearchParams(params);
	if (id) query.set('connection', id);
	return `/settings/wazuh${query.size ? `?${query}` : ''}`;
}

export function coverageItems(c: AgentCoverage) {
	return {
		linked: c.device_count - c.devices_without_agent_count,
		without_agent: c.devices_without_agent_count,
		unlinked: c.agents_without_device_count,
		disconnected: c.disconnected_count,
		outdated: c.outdated_count,
		never_connected: c.never_connected_count
	};
}

export type CoverageItem = keyof ReturnType<typeof coverageItems>;

/** The counts the coverage widget shows of the devices an account may see */
export function deviceCounts(c: DeviceCoverage): Partial<Record<CoverageItem, number>> {
	return {
		linked: c.linked_count,
		without_agent: c.without_agent_count,
		disconnected: c.disconnected_count,
		outdated: c.outdated_count
	};
}

/**
 * A count sentence split at its number, so a widget can set the number
 * apart: lead is true when the sentence starts with the number ("3 agents
 * without a device"); a language that puts it later keeps the sentence in
 * one piece around it.
 */
export function countParts(text: string, number: string) {
	const at = number ? text.indexOf(number) : -1;
	if (at < 0) return { before: text, number: '', after: '', lead: false };
	return {
		before: text.slice(0, at),
		number,
		after: text.slice(at + number.length),
		lead: text.slice(0, at).trim() === ''
	};
}

export function coverageHref(id: string, item: CoverageItem): string {
	return agentsHref(id, item === 'without_agent' ? { view: 'devices' } : coverageFilters[item]);
}

export function pairKey(pair: SuggestionPair): string {
	return `${pair.agent_id}:${pair.device_id}`;
}

export function conflictingSuggestions(rows: readonly SuggestionPair[]): Set<string> {
	const agents = new Map<string, number>();
	const devices = new Map<string, number>();
	for (const row of rows) {
		agents.set(row.agent_id, (agents.get(row.agent_id) ?? 0) + 1);
		devices.set(row.device_id, (devices.get(row.device_id) ?? 0) + 1);
	}
	return new Set(
		rows
			.filter((row) => (agents.get(row.agent_id) ?? 0) > 1 || (devices.get(row.device_id) ?? 0) > 1)
			.map(pairKey)
	);
}

const evidence = [
	'device_report',
	'label',
	'neodesk_name',
	'host_name',
	'short_name',
	'address',
	'mac'
] as const;

export function suggestionReasons(reasons: readonly string[]): readonly string[] {
	const known = evidence.filter((reason) => reasons.includes(reason));
	return known.length ? known : ['unknown'];
}

/** Each submitted pair has its own outcome, even when another pair conflicted. */
export function applySuggestionOutcomes<T extends SuggestionPair>(
	rows: readonly T[],
	submitted: readonly SuggestionPair[],
	outcomes: readonly SuggestionOutcome[]
) {
	const result = new Map(outcomes.map((outcome) => [pairKey(outcome), outcome.outcome]));
	const finished = new Set<string>();
	const failures: Record<string, string> = {};
	for (const pair of submitted) {
		const key = pairKey(pair);
		const outcome = result.get(key);
		if (outcome === 'confirmed' || outcome === 'rejected') finished.add(key);
		else failures[key] = outcome ?? 'error';
	}
	return { rows: rows.filter((row) => !finished.has(pairKey(row))), failures, completed: finished.size };
}

/** A page of the Wazuh dashboard at address, '' for an address NeoDesk doesn't link to */
function dashboardPage(address: string, app: string, hash: string): string {
	try {
		const url = new URL(address);
		if (!['https:', 'http:'].includes(url.protocol) || url.username || url.password) return '';
		url.pathname = `${url.pathname.replace(/\/app\/[^/]+\/?$/, '').replace(/\/$/, '')}/app/${app}`;
		url.search = '';
		url.hash = hash;
		return url.href;
	} catch {
		return '';
	}
}

export function wazuhDashboardHref(address: string, agentID: string): string {
	return dashboardPage(
		address,
		'endpoints-summary',
		`/agents?tab=welcome&agent=${encodeURIComponent(agentID)}`
	);
}

/**
 * The dashboard's Discover with one alert: Wazuh's id of it on the manager
 * that raised it, in the two minutes around its time. The form is the one
 * contrib/wazuh/dashboards/alert-link.txt holds, which the dashboard check
 * opens on every Wazuh version NeoDesk supports.
 */
export function wazuhAlertHref(
	alert: Pick<ImportedAlert, 'dashboard_url' | 'alert_id' | 'manager' | 'occurred_at'>
): string {
	if (!alert.dashboard_url || !/^[0-9.]+$/.test(alert.alert_id) || !alert.occurred_at) return '';
	const at = (ms: number) => new Date(alert.occurred_at + ms).toISOString();
	const manager = /^[\w.-]+$/.test(alert.manager) ? ` and manager.name:"${alert.manager}"` : '';
	const parts = {
		_a: `(discover:(columns:!(_source),isDirty:!f,sort:!()),metadata:(indexPattern:'wazuh-alerts-*',view:discover))`,
		_g: `(filters:!(),refreshInterval:(pause:!t,value:0),time:(from:'${at(-60_000)}',to:'${at(60_000)}'))`,
		_q: `(filters:!(),query:(language:kuery,query:'id:"${alert.alert_id}"${manager}'))`
	};
	const query = Object.entries(parts).map(([name, value]) => `${name}=${encodeURIComponent(value)}`);
	return dashboardPage(alert.dashboard_url, 'data-explorer/discover', `?${query.join('&')}`);
}
