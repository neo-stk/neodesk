import type {
	DeviceState,
	InventoryKind,
	PagePosition,
	StateListTarget,
	StateStatus
} from '#lib/api/wazuh-state.ts';

/** The policy id of the NeoDesk client's configuration checks */
export const clientPolicyID = 'neodesk_client';

type PolicyResults = Pick<DeviceState, 'sca_policy_file' | 'sca_policy_results'>;

/**
 * Whether the device has NeoDesk's policy while Wazuh lists none or an
 * earlier version's results: they follow at the agent's next scan.
 */
export function clientPolicyWaiting(state: PolicyResults): boolean {
	return (
		!!state.sca_policy_file &&
		(state.sca_policy_results === 'earlier' || state.sca_policy_results === 'not_listed')
	);
}

/** Whether a listed policy's results are of an earlier version of NeoDesk's policy */
export function earlierClientPolicy(state: PolicyResults, policyID: string): boolean {
	return policyID === clientPolicyID && state.sca_policy_results === 'earlier';
}

export function stateView(status: StateStatus, admin: boolean) {
	switch (status) {
		case 'available':
			return 'data';
		case 'connection_required':
		case 'link_changed':
		case 'no_scan':
		case 'policy_missing':
		case 'not_linked':
			return status;
		default:
			return admin ? status : 'hidden';
	}
}

/**
 * The inventory counts a device shows, null where the Wazuh version doesn't
 * collect the kind. Only Windows has hotfixes, so their row appears for a
 * Windows agent or when Wazuh reports any.
 */
export function inventoryCounts(
	inventory: NonNullable<DeviceState['inventory']>,
	platform: string
): Array<[InventoryKind, number | null]> {
	const counts: Array<[InventoryKind, number | null]> = [
		['services', inventory.service_count],
		['users', inventory.user_count],
		['browser-extensions', inventory.browser_extension_count]
	];
	if (platform.toLowerCase() === 'windows' || inventory.hotfix_count > 0) {
		counts.unshift(['hotfixes', inventory.hotfix_count]);
	}
	return counts;
}

export const fieldChoices = {
	agents: ['wazuh_agent', 'wazuh_agent_version', 'wazuh_agent_outdated'],
	critical: ['wazuh_critical_vulnerabilities'],
	high: ['wazuh_high_vulnerabilities'],
	sca: ['wazuh_sca_score'],
	serial: ['wazuh_serial_number']
} as const;
export type FieldChoice = keyof typeof fieldChoices;
export const choices = Object.keys(fieldChoices) as FieldChoice[];

export interface FieldChange {
	add: string[];
	release: string[];
	/** Added fields that the server says everyone who can see the device reads */
	disclosed: string[];
}

/**
 * What saving a selection changes. visible names the fields that everyone
 * who can see the device reads once they are kept (the server's
 * visible_to_device_view); adding one of them needs the administrator's
 * informed choice.
 */
export function fieldChanges(
	kept: string[],
	selected: FieldChoice[],
	visible: readonly string[],
	preservePartialAgents = false
): FieldChange {
	const desired: string[] = selected.flatMap((choice) => [...fieldChoices[choice]]);
	if (preservePartialAgents) {
		desired.push(...fieldChoices.agents.filter((key) => kept.includes(key)));
	}
	const add = desired.filter((key) => !kept.includes(key));
	const release = kept.filter((key) => !desired.includes(key));
	return { add, release, disclosed: add.filter((key) => visible.includes(key)) };
}

/** Message keys of the kept fields, one per device field */
export const fieldLabelKeys: Record<string, string> = {
	wazuh_agent: 'wazuh_agents.agent',
	wazuh_agent_version: 'wazuh_state.field_agent_version',
	wazuh_agent_outdated: 'wazuh_agents.preset_outdated',
	wazuh_critical_vulnerabilities: 'wazuh_state.field_critical',
	wazuh_high_vulnerabilities: 'wazuh_state.field_high',
	wazuh_sca_score: 'wazuh_state.field_sca',
	wazuh_serial_number: 'wazuh_state.serial'
};

type Translate = (key: string, vars?: Record<string, string>) => string;

/**
 * The confirmation before a selection is saved, or null when it needs
 * none: adding a field everyone who can see the device reads names those
 * fields, releasing one says its values are cleared.
 */
export function fieldConfirmation(
	change: FieldChange,
	translate: Translate,
	list: (items: string[]) => string
) {
	const lines: string[] = [];
	if (change.disclosed.length) {
		const fields = list(change.disclosed.map((key) => translate(fieldLabelKeys[key] ?? key)));
		lines.push(translate('wazuh_state.visible_to_device_view', { fields }));
	}
	if (change.release.length) lines.push(translate('wazuh_state.release_fields'));
	if (!lines.length) return null;
	return {
		title: translate(change.disclosed.length ? 'wazuh_state.field_confirm' : 'wazuh_agents.release_title'),
		message: lines.join(' '),
		danger: change.release.length > 0
	};
}

/** The registration part of an agent's review version (row key:revision) */
function registration(agentVersion: string) {
	const cut = agentVersion.lastIndexOf(':');
	return cut < 0 ? agentVersion : agentVersion.slice(0, cut);
}

type LinkedAgent = { connection_id: string; agent_id: string; agent_version: string };

/**
 * Whether an open list still belongs to a linked agent. The revision moves
 * with every label read, so only the connection, the agent and its
 * registration count; the list route itself answers link_changed for the rest.
 */
export function stillLinked(agents: readonly LinkedAgent[], source: LinkedAgent) {
	return agents.some(
		(agent) =>
			agent.connection_id === source.connection_id &&
			agent.agent_id === source.agent_id &&
			registration(agent.agent_version) === registration(source.agent_version)
	);
}

export const listLimit = 25;
const listWindow = 10_000;

export function findingSearch(raw: string): string {
	const encoder = new TextEncoder();
	const text = raw.replace(/[\p{Cc}\p{Cf}]/gu, '').trim();
	const bytes = encoder.encode(text);
	return bytes.length <= 64
		? text
		: new TextDecoder('utf-8', { fatal: false }).decode(bytes.subarray(0, 64)).replace(/�$/, '').trimEnd();
}

export function listQuery(
	target: StateListTarget,
	connection: string,
	offset: number,
	filter: { severity?: string; search?: string; result?: string }
) {
	const base = { connection_id: connection, offset, limit: listLimit };
	if (target.kind === 'vulnerabilities') {
		return {
			...base,
			severity: filter.severity || undefined,
			search: findingSearch(filter.search ?? '') || undefined
		};
	}
	return target.kind === 'sca' ? { ...base, result: filter.result || undefined } : base;
}

export function listOffset(page: PagePosition, direction: -1 | 1) {
	if (direction === -1) return Math.max(0, page.offset - page.limit);
	return page.has_more ? Math.min(listWindow - page.limit, page.offset + page.limit) : page.offset;
}

export function referenceLinks(references: string[]) {
	return [...new Set(references)]
		.filter((address) => {
			if (!address.startsWith('https://') || /[\\\s]/.test(address)) return false;
			const url = URL.parse(address);
			return url?.protocol === 'https:' && url.hostname && !url.username && !url.password;
		})
		.slice(0, 4);
}

/**
 * Whether a finding has a score to show: Wazuh leaves it out for a finding
 * of unknown severity, which the server answers as 0
 */
export function hasScore(finding: { severity: string; score: number }): boolean {
	return finding.score > 0 || ['critical', 'high', 'medium', 'low'].includes(finding.severity);
}
